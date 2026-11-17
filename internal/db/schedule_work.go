package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/jackc/pgx/v5"
	"strings"
	"time"
)

type scheduleDispatch struct {
	RequestID string
	Work      scheduling.Work
}
type scheduleResult struct {
	RequestID string
	Result    scheduling.Result
}

func scheduleDispatchID(id string) string { return scheduleKey("dispatch", id, id) }

func scheduleDispatchAborted(ctx context.Context, tx pgx.Tx, r scheduleRequest) (bool, error) {
	w := r.Mutation.Work
	if w.Reconciliation {
		return false, nil
	}
	body := scheduleDispatch{RequestID: w.OperationID, Work: w}
	id := scheduleDispatchID(w.OperationID)
	o, a, err := scheduleOperation(ctx, tx, id, "schedule_dispatch", "class", w.ClassID, body)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil || a != w.Authority {
		return false, live.ErrRecovery
	}
	if o.State != "confirmed" {
		return false, live.ErrRecovery
	}
	if !bytes.Equal(o.Result, scheduleJSON(liveResult{Error: "operation_aborted"})) {
		return false, nil
	}
	var permission bool
	err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.schedule_dispatches WHERE mutation_id=$1 OR request_id=$2 OR operation_id=$3)", w.MutationOperationID, w.OperationID, id).Scan(&permission)
	if err != nil || permission {
		return false, live.ErrRecovery
	}
	return true, nil
}

func scheduleResultHead(ctx context.Context, tx pgx.Tx, r scheduleRequest) (liveOperation, *scheduleResult, error) {
	var id string
	err := tx.QueryRow(ctx, "SELECT operation_id FROM app.schedule_result_heads WHERE request_id=$1", r.Mutation.Work.OperationID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return liveOperation{}, nil, nil
	}
	if err != nil {
		return liveOperation{}, nil, err
	}
	o, a, err := scheduleOperation(ctx, tx, id, "schedule_result", "class", r.Mutation.Work.ClassID, nil)
	if err != nil {
		return o, nil, err
	}
	var in liveIntent
	var body scheduleResult
	if json.Unmarshal(o.Intent, &in) != nil || json.Unmarshal(in.Request, &body) != nil || !bytes.Equal(in.Request, scheduleJSON(body)) || body.RequestID != r.Mutation.Work.OperationID || a != r.Mutation.Work.Authority || id != scheduleKey("result", body.RequestID, body) {
		return o, nil, live.ErrRecovery
	}
	return o, &body, nil
}
func scheduleDispatched(ctx context.Context, tx pgx.Tx, r scheduleRequest, own string) (bool, error) {
	w := r.Mutation.Work
	var id, request string
	var raw []byte
	err := tx.QueryRow(ctx, "SELECT operation_id,request_id,body FROM app.schedule_dispatches WHERE mutation_id=$1", w.MutationOperationID).Scan(&id, &request, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		if w.Reconciliation {
			return false, live.ErrRecovery
		}
		return false, nil
	}
	if err != nil {
		return false, err
	}
	generation, err := scheduleRequestAt(ctx, tx, request)
	if err != nil {
		return false, err
	}
	g := generation.Mutation.Work
	body := scheduleDispatch{RequestID: g.OperationID, Work: g}
	if g.MutationOperationID != w.MutationOperationID || g.ClassID != w.ClassID || g.Reconciliation || g.Dispatched ||
		(g.OperationID != g.MutationOperationID) != g.DispatchRecovery || !w.Reconciliation && request != w.OperationID ||
		generation.Operation.State != "confirmed" || scheduleApplied(generation.Operation, generation.Mutation) != nil ||
		request != body.RequestID || !bytes.Equal(raw, scheduleJSON(body)) || id != scheduleDispatchID(request) {
		return false, live.ErrRecovery
	}
	op, a, err := scheduleOperation(ctx, tx, id, "schedule_dispatch", "class", w.ClassID, body)
	if err != nil || a != g.Authority {
		return false, live.ErrRecovery
	}
	if !(id == own && op.State == "prepared") && scheduleApplied(op, body) != nil {
		return false, live.ErrRecovery
	}
	if op.State != "confirmed" && id != own {
		return false, live.ErrRecovery
	}
	return true, nil
}
func (s *LiveStore) currentScheduleWork(ctx context.Context, tx pgx.Tx, id, own string, terminal bool) (scheduleRequest, scheduling.Work, error) {
	r, err := scheduleRequestAt(ctx, tx, id)
	if err != nil {
		return r, scheduling.Work{}, err
	}
	w := r.Mutation.Work
	if r.Operation.State != "confirmed" || scheduleApplied(r.Operation, r.Mutation) != nil {
		return r, w, live.ErrRecovery
	}
	if err = scheduleLockMutation(ctx, tx, r.Mutation); err != nil {
		return r, w, err
	}
	head, err := classHead(ctx, tx, w.ClassID)
	if err != nil {
		return r, w, err
	}
	if head.Mutation.Work.OperationID != id {
		return r, w, live.ErrConflict
	}
	var request string
	var revision uint64
	if err = tx.QueryRow(ctx, "SELECT request_id,revision FROM app.classes WHERE id=$1 FOR UPDATE", w.ClassID).Scan(&request, &revision); err != nil {
		return r, w, err
	}
	if request != id || revision != w.ClassRevision {
		return r, w, live.ErrConflict
	}
	if _, err = s.scheduleClassAt(ctx, tx, w.ClassID, false, own); err != nil {
		return r, w, err
	}
	claims, err := scheduleReservationRows(ctx, tx, "SELECT "+scheduleReservationColumns+" FROM app.schedule_reservations WHERE request_id=$1 ORDER BY resource_kind,resource_id LIMIT 2001", id)
	if err != nil {
		return r, w, err
	}
	if len(claims) != len(scheduleClaims(r.Mutation)) {
		return r, w, live.ErrRecovery
	}
	for _, row := range claims {
		if _, _, err = scheduleReservationValid(ctx, tx, row, own); err != nil {
			return r, w, err
		}
	}
	if err = s.scheduleEligibility(ctx, tx, r.Mutation); err != nil {
		return r, w, err
	}
	result, body, err := scheduleResultHead(ctx, tx, r)
	if err != nil {
		return r, w, err
	}
	if body != nil && result.ID != own {
		if result.State != "confirmed" {
			return r, w, live.ErrRecovery
		}
		if !terminal || scheduleRejected(result) {
			return r, w, live.ErrConflict
		}
	}
	w.Dispatched, err = scheduleDispatched(ctx, tx, r, own)
	return r, w, err
}
func (s *LiveStore) PendingScheduleWork(ctx context.Context, limit int) ([]scheduling.Work, error) {
	out := []scheduling.Work{}
	if ctx == nil || limit < 1 || limit > 100 {
		return out, live.ErrValidation
	}
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return out, scheduleError(err)
	}
	out, err = withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) ([]scheduling.Work, error) {
		out := []scheduling.Work{}
		if err := s.checkProof(ctx, tx, p); err != nil {
			return out, err
		}
		rows, err := tx.Query(ctx, `SELECT c.request_id FROM app.classes c JOIN app.class_heads h ON h.class_id=c.id AND h.operation_id=c.request_id
   WHERE NOT EXISTS(SELECT 1 FROM app.schedule_result_heads r WHERE r.request_id=c.request_id) ORDER BY c.request_id LIMIT $1`, limit)
		if err != nil {
			return out, err
		}
		ids := []string{}
		for rows.Next() {
			var id string
			if err = rows.Scan(&id); err != nil {
				rows.Close()
				return out, err
			}
			ids = append(ids, id)
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return out, err
		}
		anchors, keys := []string{}, []string{}
		for _, id := range ids {
			r, err := scheduleRequestAt(ctx, tx, id)
			if err != nil {
				return out, err
			}
			a, k, err := scheduleLockPlan(ctx, tx, r.Mutation)
			if err != nil {
				return out, err
			}
			anchors, keys = append(anchors, a...), append(keys, k...)
		}
		if err = lockAnchors(ctx, tx, false, anchors...); err != nil {
			return out, err
		}
		if err = scheduleLocks(ctx, tx, keys...); err != nil {
			return out, err
		}
		for _, id := range ids {
			_, w, err := s.currentScheduleWork(ctx, tx, id, "", false)
			if err != nil {
				return out, err
			}
			out = append(out, w)
		}
		return out, nil
	})
	if err != nil {
		return []scheduling.Work{}, scheduleError(err)
	}
	return out, nil
}
func (s *LiveStore) LoadScheduleWork(ctx context.Context, id string) (scheduling.Work, error) {
	if ctx == nil || !canonicalID(id) {
		return scheduling.Work{}, live.ErrValidation
	}
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return scheduling.Work{}, scheduleError(err)
	}
	out, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (scheduling.Work, error) {
		if err := s.checkProof(ctx, tx, p); err != nil {
			return scheduling.Work{}, err
		}
		_, w, err := s.currentScheduleWork(ctx, tx, id, "", false)
		return w, err
	})
	if err != nil {
		return scheduling.Work{}, scheduleError(err)
	}
	return out, nil
}
func (s *LiveStore) ClaimScheduleDispatch(ctx context.Context, id string) (scheduling.Work, bool, error) {
	if ctx == nil || !canonicalID(id) {
		return scheduling.Work{}, false, live.ErrValidation
	}
	opID := scheduleDispatchID(id)
	p, err := s.proof(ctx, opID, "")
	if err != nil {
		return scheduling.Work{}, false, scheduleError(err)
	}
	r, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (scheduleRequest, error) {
		if err := s.checkProof(ctx, tx, p); err != nil {
			return scheduleRequest{}, err
		}
		r, _, err := s.currentScheduleWork(ctx, tx, id, opID, false)
		return r, err
	})
	if err != nil {
		return scheduling.Work{}, false, scheduleError(err)
	}
	if r.Mutation.Work.Reconciliation {
		w := r.Mutation.Work
		w.Dispatched = true
		return w, false, nil
	}
	body := scheduleDispatch{RequestID: id, Work: r.Mutation.Work}
	newlyApplied := false
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		_, _, err := s.currentScheduleWork(ctx, tx, id, opID, false)
		return r.Mutation.Work.Authority, err
	}
	_, err = s.critical(ctx, liveCommand{ID: opID, Kind: "schedule_dispatch", ActorID: r.Mutation.Work.Authority.AccountID, ResourceKind: "class", ResourceID: r.Mutation.Work.ClassID, Payload: body}, auth, nil, func(ctx context.Context, tx pgx.Tx) (any, error) {
		now, err := scheduleClock(ctx, tx)
		if err != nil {
			return nil, err
		}
		start, _, _ := scheduling.Occupancy(r.Mutation.Work.Proposal)
		if r.Mutation.Work.Kind != "cancel" && !start.After(now) {
			return nil, live.ErrConflict
		}
		_, err = tx.Exec(ctx, "INSERT INTO app.schedule_dispatches(mutation_id,request_id,operation_id,body) VALUES($1,$2,$3,$4)", r.Mutation.Work.MutationOperationID, id, opID, scheduleJSON(body))
		if err == nil {
			newlyApplied = true
		}
		return body, err
	})
	if err != nil {
		return scheduling.Work{}, false, scheduleError(err)
	}
	w := r.Mutation.Work
	w.Dispatched = true
	return w, newlyApplied, nil
}
func (s *LiveStore) RecordScheduleResult(ctx context.Context, id string, result scheduling.Result) error {
	if ctx == nil || !canonicalID(id) || len(scheduleJSON(result)) > 32768 {
		return live.ErrValidation
	}
	result.Meeting.Password = ""
	body := scheduleResult{RequestID: id, Result: result}
	opID := scheduleKey("result", id, body)
	p, err := s.proof(ctx, opID, "")
	if err != nil {
		return scheduleError(err)
	}
	r, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (scheduleRequest, error) {
		if err := s.checkProof(ctx, tx, p); err != nil {
			return scheduleRequest{}, err
		}
		r, w, err := s.currentScheduleWork(ctx, tx, id, opID, true)
		if err == nil && !w.Dispatched {
			err = live.ErrConflict
		}
		return r, err
	})
	if err != nil {
		return scheduleError(err)
	}
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		_, w, err := s.currentScheduleWork(ctx, tx, id, opID, true)
		if err == nil && !w.Dispatched {
			err = live.ErrConflict
		}
		return r.Mutation.Work.Authority, err
	}
	reserve := func(ctx context.Context, tx pgx.Tx) error {
		old, previous, err := scheduleResultHead(ctx, tx, r)
		if err != nil {
			return err
		}
		if previous != nil {
			_ = old
			return live.ErrConflict
		}
		_, err = tx.Exec(ctx, "INSERT INTO app.schedule_result_heads(request_id,operation_id) VALUES($1,$2)", id, opID)
		return err
	}
	_, err = s.critical(ctx, liveCommand{ID: opID, Kind: "schedule_result", ActorID: r.Mutation.Work.Authority.AccountID, ResourceKind: "class", ResourceID: r.Mutation.Work.ClassID, Payload: body}, auth, reserve, func(ctx context.Context, tx pgx.Tx) (any, error) {
		now, err := scheduleClock(ctx, tx)
		if err != nil {
			return nil, err
		}
		if err = validateScheduleResult(r.Mutation.Work, result, now); err != nil {
			return nil, err
		}
		if result.Outcome == "scheduled" {
			rows, err := scheduleReservationRows(ctx, tx, "SELECT "+scheduleReservationColumns+" FROM app.schedule_reservations WHERE class_id=$1 AND request_id<>$2 AND released_by IS NULL ORDER BY request_id,resource_kind,resource_id LIMIT 2001", r.Mutation.Work.ClassID, id)
			if err != nil {
				return nil, err
			}
			next := scheduleClaims(r.Mutation)
			for _, row := range rows {
				old, _, err := scheduleReservationValid(ctx, tx, row, "")
				if err != nil {
					return nil, err
				}
				if !scheduleCanRetire(now, old, next) {
					return nil, live.ErrConflict
				}
			}
		}
		head, _, err := scheduleResultHead(ctx, tx, r)
		if err != nil {
			return nil, err
		}
		if head.ID != opID {
			return nil, live.ErrRecovery
		}
		if _, err = tx.Exec(ctx, "INSERT INTO app.schedule_results(operation_id,request_id,body) VALUES($1,$2,$3)", opID, id, scheduleJSON(body)); err != nil {
			return nil, err
		}
		state, meeting := result.Outcome, r.Mutation.Work.ProviderMeetingID
		if state == "scheduled" {
			meeting = result.Meeting.ID
		}
		if state == "unknown" {
			state = "reconciliation_pending"
		}
		if _, err = tx.Exec(ctx, "UPDATE app.classes SET state=$2,provider_meeting_id=$3,result_id=$4,ever_held=ever_held OR $2 IN('held','reconciliation_pending') WHERE id=$1", r.Mutation.Work.ClassID, state, meeting, opID); err != nil {
			return nil, err
		}
		if result.Outcome == "canceled" {
			_, err = tx.Exec(ctx, "UPDATE app.schedule_reservations SET released_by=$2 WHERE class_id=$1 AND released_by IS NULL", r.Mutation.Work.ClassID, opID)
		}
		if result.Outcome == "scheduled" {
			_, err = tx.Exec(ctx, "UPDATE app.schedule_reservations SET released_by=$3 WHERE class_id=$1 AND request_id<>$2 AND released_by IS NULL", r.Mutation.Work.ClassID, id, opID)
			if err == nil && r.Mutation.ReplacesID != "" {
				_, err = tx.Exec(ctx, "UPDATE app.classes SET state='replaced',result_id=COALESCE(result_id,$3) WHERE id=$1 AND replacement_id=$2", r.Mutation.ReplacesID, r.Mutation.Work.ClassID, opID)
			}
		}
		return body, err
	})
	return scheduleError(err)
}

func validateScheduleResult(w scheduling.Work, r scheduling.Result, now time.Time) error {
	if !scheduleFresh(r.ObservedAt, now) {
		return live.ErrValidation
	}
	zero := live.MeetingSnapshot{}
	switch r.Outcome {
	case "unknown", "held":
		codes := map[string]bool{"provider_uncertain": true, "provider_unavailable": true, "incomplete_search": true, "multiple_matches": true, "readback_mismatch": true}
		if r.Outcome == "held" {
			codes = map[string]bool{"provider_active": true, "cancellation_requires_resolution": true, "recording_unavailable": true, "capacity_unavailable": true}
		}
		if !codes[r.ReasonCode] || !bytes.Equal(scheduleJSON(r.Meeting), scheduleJSON(zero)) {
			return live.ErrValidation
		}
		return nil
	case "canceled":
		want := live.MeetingSnapshot{ID: w.ProviderMeetingID, OwnerID: w.ProviderOwnerID, Status: "absent", ObservedAt: r.ObservedAt}
		if w.Kind != "cancel" || w.ProviderMeetingID == "" || r.ReasonCode != "provider_absent" || !bytes.Equal(scheduleJSON(r.Meeting), scheduleJSON(want)) {
			return live.ErrValidation
		}
		start, _, _ := scheduling.Occupancy(w.Proposal)
		if !now.Before(start) {
			return live.ErrConflict
		}
		return nil
	case "scheduled":
		m := r.Meeting
		settings := m.Settings
		isFalse := func(v *bool) bool { return v != nil && !*v }
		_, offset := m.StartsAt.Zone()
		if w.Kind == "cancel" || r.ReasonCode != "" || !scheduleText(m.ID, 1, 256) || len(m.UUID) > 256 || m.OwnerID != w.ProviderOwnerID || m.Type != 2 || m.Topic != w.Proposal.Title || m.Correlation != w.CorrelationID || m.Status != "" && m.Status != "waiting" || m.Timezone != "UTC" || offset != 0 || !m.StartsAt.Equal(w.Proposal.StartsAt) || m.DurationMinutes != int(w.Proposal.EndsAt.Sub(w.Proposal.StartsAt)/time.Minute) || !m.ObservedAt.Equal(r.ObservedAt) || w.ProviderMeetingID != "" && m.ID != w.ProviderMeetingID || !isFalse(settings.UsePMI) || !isFalse(settings.JoinBeforeHost) || settings.ApprovalType == nil || *settings.ApprovalType != 1 || settings.AutoRecording == nil || *settings.AutoRecording != "cloud" || !isFalse(settings.RegistrantNotifications) || !isFalse(settings.RegistrantConfirmation) || !isFalse(settings.AlternativeHostNotifications) {
			return live.ErrValidation
		}
		expected := map[string]string{}
		for _, person := range []struct{ id, email string }{{w.ProviderInstructorID, w.ProviderInstructorEmail}, {w.ProviderSubstituteID, w.ProviderSubstituteEmail}} {
			if person.id != "" && person.id != w.ProviderOwnerID {
				expected[person.id] = person.email
			}
		}
		if len(settings.AlternativeHosts) != len(expected) {
			return live.ErrValidation
		}
		seen := map[string]bool{}
		for _, value := range settings.AlternativeHosts {
			matched := ""
			for id, email := range expected {
				if value == id || strings.EqualFold(value, email) {
					if matched != "" && matched != id {
						return live.ErrValidation
					}
					matched = id
				}
			}
			if matched == "" || seen[matched] {
				return live.ErrValidation
			}
			seen[matched] = true
		}
		return nil
	default:
		return live.ErrValidation
	}
}

func scheduleCanRetire(now time.Time, old scheduleClaim, next []scheduleClaim) bool {
	if old.Start.After(now) {
		return true
	}
	for _, claim := range next {
		if claim.Kind == old.Kind && claim.ID == old.ID && !claim.Start.After(old.Start) && !claim.End.Before(old.End) {
			return true
		}
	}
	return false
}
