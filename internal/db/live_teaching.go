package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/jackc/pgx/v5"
)

func (s *LiveStore) ChangeTeaching(ctx context.Context, session identity.Session, key, classID string, request live.TeachingRequest) (live.Operation, error) {
	if ctx == nil || !canonicalID(key) || !canonicalID(classID) || request.ExpectedRevision == 0 || request.ExpectedRevision > 9007199254740991 || !scheduleText(request.Reason, 3, 500) {
		return live.Operation{}, live.ErrValidation
	}
	switch request.Action {
	case "start", "pause", "resume", "end":
	default:
		return live.Operation{}, live.ErrValidation
	}
	if err := ctx.Err(); err != nil {
		return live.Operation{}, err
	}
	learning, err := s.learningProof(ctx)
	if err != nil {
		return live.Operation{}, scheduleError(err)
	}
	p, err := s.proof(ctx, key, "")
	if err != nil {
		return live.Operation{}, scheduleError(err)
	}
	var authority live.Authority
	body, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (liveTeachingChange, error) {
		if err := s.checkProof(ctx, tx, p); err != nil {
			return liveTeachingChange{}, err
		}
		a, err := s.liveTeachingAccess(ctx, tx, session, classID, request.ExpectedRevision, learning)
		if err != nil {
			return liveTeachingChange{}, err
		}
		authority = a.Authority
		o, err := scanLive(tx.QueryRow(ctx, "SELECT "+liveColumns+" FROM app.live_operations WHERE id=$1", key))
		if err == nil {
			var in liveIntent
			var b liveTeachingChange
			if json.Unmarshal(o.Intent, &in) != nil || json.Unmarshal(in.Request, &b) != nil {
				return b, live.ErrRecovery
			}
			if b.Request != request || b.RequestOperationID != a.Class.RequestOperationID || b.Boundary.ID != key || b.Boundary.ClassID != classID || b.Boundary.ActorID != authority.AccountID || b.OccurrenceID != a.Class.ProviderOccurrenceID {
				return b, live.ErrConflict
			}
			_, original, e := scheduleOperation(ctx, tx, key, "teaching_change", "class", classID, b)
			if e != nil {
				return b, e
			}
			if original != authority {
				return b, identity.ErrForbidden
			}
			return b, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return liveTeachingChange{}, err
		}
		d, err := s.liveActivityDataAt(ctx, tx, key)
		if err != nil {
			return liveTeachingChange{}, err
		}
		activity, _, err := liveActivityProjection(a.Class, a.CheckedAt, d.Events, d.Teaching, d.Alerts)
		if err != nil {
			return liveTeachingChange{}, err
		}
		if _, valid := liveTeachingNext(activity.TeachingState, request.Action); !valid {
			return liveTeachingChange{}, live.ErrConflict
		}
		occurrence, err := liveOccurrenceBinding(d.Events, a.Class, a.Class.ProviderOccurrenceID)
		if err != nil {
			return liveTeachingChange{}, err
		}
		previous := ""
		for _, b := range d.Teaching {
			if b.OccurrenceID == a.Class.ProviderOccurrenceID && b.Boundary.ClassID == classID {
				if previous == "" || teachingAt(d.Teaching, previous).Before(b.Boundary.OccurredAt) {
					previous = b.Boundary.ID
				}
			}
		}
		return liveTeachingChange{Boundary: live.TeachingBoundary{ID: key, ClassID: classID, ClassRevision: occurrence.ClassRevision, ActorID: authority.AccountID, Action: request.Action, OccurredAt: a.CheckedAt, Reason: request.Reason}, OccurrenceID: a.Class.ProviderOccurrenceID, PreviousID: previous, RequestOperationID: a.Class.RequestOperationID, Request: request}, nil
	})
	if err != nil {
		return live.Operation{}, scheduleError(err)
	}
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		a, err := s.liveTeachingAccess(ctx, tx, session, classID, request.ExpectedRevision, learning)
		if err != nil {
			return live.Authority{}, err
		}
		if a.Class.ProviderOccurrenceID != body.OccurrenceID || a.Class.RequestOperationID != body.RequestOperationID {
			return live.Authority{}, live.ErrConflict
		}
		return a.Authority, nil
	}
	_, err = s.critical(ctx, liveCommand{ID: key, Kind: "teaching_change", ActorID: authority.AccountID, ResourceKind: "class", ResourceID: classID, Payload: body}, auth, nil, func(ctx context.Context, tx pgx.Tx) (any, error) {
		a, err := s.liveTeachingAccess(ctx, tx, session, classID, request.ExpectedRevision, learning)
		if err != nil {
			return nil, err
		}
		d, err := s.liveActivityDataAt(ctx, tx, key)
		if err != nil {
			return nil, err
		}
		d.Teaching = append(d.Teaching, body)
		if _, _, err = liveActivityProjection(a.Class, a.CheckedAt, d.Events, d.Teaching, d.Alerts); err != nil {
			return nil, live.ErrConflict
		}
		return body, nil
	})
	return scheduleDone(key, "teaching_change", "class", classID, err)
}

func teachingAt(boundaries []liveTeachingChange, id string) time.Time {
	for _, b := range boundaries {
		if b.Boundary.ID == id {
			return b.Boundary.OccurredAt
		}
	}
	return time.Time{}
}

func (s *LiveStore) liveTeachingAccess(ctx context.Context, tx pgx.Tx, session identity.Session, classID string, revision uint64, p learningProof) (liveAccessFacts, error) {
	a, err := s.liveAccessAt(ctx, tx, session, classID, revision, "start", p, true)
	if err != nil {
		return a, err
	}
	if a.Class.ProviderOccurrenceID == "" || a.Class.Class.ActualStartedAt == nil || a.Class.Class.ActualEndedAt != nil || a.CheckedAt.Before(a.Class.Class.StartsAt) {
		return a, live.ErrJoinUnavailable
	}
	return a, nil
}

func (s *LiveStore) CheckRecording(ctx context.Context, classID string) error {
	if ctx == nil || !canonicalID(classID) {
		return live.ErrValidation
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if s == nil || s.pool == nil {
		return live.ErrUnavailable
	}
	ids, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) ([]string, error) {
		rows, err := tx.Query(ctx, "SELECT id FROM app.live_operations WHERE kind='recording_alert' AND resource_kind='class' AND resource_id=$1 AND state<>'confirmed' ORDER BY id LIMIT 2", classID)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []string{}
		for rows.Next() {
			var id string
			if err = rows.Scan(&id); err != nil {
				return nil, err
			}
			out = append(out, id)
		}
		return out, rows.Err()
	})
	if err != nil {
		return scheduleError(err)
	}
	if len(ids) > 1 {
		return live.ErrRecovery
	}
	own := ""
	if len(ids) == 1 {
		own = ids[0]
	}
	p, err := s.proof(ctx, own, "")
	if err != nil {
		return scheduleError(err)
	}
	prepared, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (liveRecordingCandidate, error) {
		if err := s.checkProof(ctx, tx, p); err != nil {
			return liveRecordingCandidate{}, err
		}
		return s.liveRecordingCandidateAt(ctx, tx, classID, own)
	})
	if err != nil {
		return scheduleError(err)
	}
	if prepared.Alert == nil {
		if own != "" {
			return live.ErrRecovery
		}
		return nil
	}
	body := *prepared.Alert
	if own != "" && own != body.Incident.ID {
		return live.ErrRecovery
	}
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		fresh, err := s.liveRecordingCandidateAt(ctx, tx, classID, body.Incident.ID)
		if err != nil {
			return live.Authority{}, err
		}
		if fresh.Alert == nil || fresh.Alert.Incident.OccurredAt.Before(body.Incident.OccurredAt) {
			return live.Authority{}, live.ErrConflict
		}
		fresh.Alert.Incident.OccurredAt = body.Incident.OccurredAt
		if !bytes.Equal(scheduleJSON(fresh.Alert), scheduleJSON(body)) {
			return live.Authority{}, live.ErrConflict
		}
		return fresh.Authority, nil
	}
	_, err = s.critical(ctx, liveCommand{ID: body.Incident.ID, Kind: "recording_alert", ActorID: prepared.Authority.AccountID, ResourceKind: "class", ResourceID: classID, Payload: body}, auth, nil, func(context.Context, pgx.Tx) (any, error) { return body, nil })
	return scheduleError(err)
}

type liveRecordingCandidate struct {
	Alert     *liveRecordingAlert
	Authority live.Authority
}

func (s *LiveStore) liveRecordingCandidateAt(ctx context.Context, tx pgx.Tx, classID, own string) (liveRecordingCandidate, error) {
	a, err := s.scheduleClass(ctx, tx, classID, false)
	if err != nil {
		return liveRecordingCandidate{}, err
	}
	r, err := scheduleRequestAt(ctx, tx, a.RequestOperationID)
	if err != nil {
		return liveRecordingCandidate{}, err
	}
	if err = scheduleLockMutation(ctx, tx, r.Mutation); err != nil {
		return liveRecordingCandidate{}, err
	}
	a, err = s.scheduleClass(ctx, tx, classID, true)
	if err != nil {
		return liveRecordingCandidate{}, err
	}
	if a.RequestOperationID != r.Operation.ID {
		return liveRecordingCandidate{}, live.ErrConflict
	}
	out := liveRecordingCandidate{Authority: r.Mutation.Work.Authority}
	if a.Class.State != scheduling.Scheduled || a.Class.OperationStatus != "confirmed" {
		return out, nil
	}
	d, err := s.liveActivityDataAt(ctx, tx, own)
	if err != nil {
		return out, err
	}
	now, err := scheduleClock(ctx, tx)
	if err != nil {
		return out, err
	}
	activity, _, err := liveActivityProjection(a, now, d.Events, d.Teaching, d.Alerts)
	if err != nil {
		return out, err
	}
	state, err := liveSessionProjection(d.Events, a, now)
	if err != nil {
		return out, err
	}
	if activity.TeachingState != "teaching" || state.StartedAt == nil || state.EndedAt != nil {
		return out, nil
	}
	occurrence, err := liveOccurrenceBinding(d.Events, a, state.OccurrenceID)
	if err != nil {
		return out, err
	}
	original, err := s.liveEventSchedule(ctx, tx, occurrence)
	if err != nil {
		return out, err
	}
	out.Authority = original.Mutation.Work.Authority
	var active live.TeachingBoundary
	for _, b := range d.Teaching {
		if b.Boundary.ClassID == classID && b.OccurrenceID == state.OccurrenceID && (b.Request.Action == "start" || b.Request.Action == "resume") && (active.ID == "" || b.Boundary.OccurredAt.After(active.OccurredAt)) {
			active = b.Boundary
		}
	}
	if active.ID == "" {
		return out, live.ErrRecovery
	}
	events := []liveAppliedEvent{}
	for _, e := range d.Events {
		if e.ClassID == classID {
			events = append(events, e)
		}
	}
	code, evidence, at := liveRecordingGap(active, liveRecordingProjection(events, state.OccurrenceID, now), now)
	if code == "" {
		return out, nil
	}
	alert := liveRecordingAlert{Incident: live.Incident{ClassID: classID, ClassRevision: occurrence.ClassRevision, Code: code, Status: "open", OccurredAt: now}, OccurrenceID: state.OccurrenceID, BoundaryID: active.ID, EvidenceID: evidence, EvidenceAt: at}
	chain, alert, err := liveRecordingChainAt(ctx, tx, alert)
	if err != nil {
		return out, err
	}
	if alert.Incident.OccurredAt.After(now) || alert.Incident.OccurredAt.Before(active.OccurredAt) {
		return out, live.ErrRecovery
	}
	for _, o := range chain.Operations {
		authority, err := operationAuthority(o)
		if err != nil || authority != out.Authority {
			return out, live.ErrRecovery
		}
	}
	out.Alert = &alert
	return out, nil
}

func liveRecordingChainAt(ctx context.Context, tx pgx.Tx, alert liveRecordingAlert) (liveEvidenceChain, liveRecordingAlert, error) {
	chain, err := liveEvidenceChainAt(ctx, tx, liveRecordingAlertKey(alert), "recording_alert", "class", alert.Incident.ClassID)
	if err != nil {
		return chain, alert, err
	}
	for i, o := range chain.Operations {
		var intent liveIntent
		var saved liveRecordingAlert
		if json.Unmarshal(o.Intent, &intent) != nil || json.Unmarshal(intent.Request, &saved) != nil || !bytes.Equal(intent.Request, scheduleJSON(saved)) {
			return chain, alert, live.ErrRecovery
		}
		if i == 0 {
			alert.Incident.OccurredAt = saved.Incident.OccurredAt
		}
		alert.Incident.ID = o.ID
		if !bytes.Equal(scheduleJSON(alert), scheduleJSON(saved)) {
			return chain, alert, live.ErrRecovery
		}
	}
	alert.Incident.ID = chain.ID
	return chain, alert, nil
}
