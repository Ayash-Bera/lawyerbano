package db

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type scheduleMutation struct {
	Change                             scheduling.Change
	Work                               scheduling.Work
	CourseID, BatchID, PreviousRequest string
	PreviousHead, ReplacesID           string
	Source                             *scheduling.ClassAccess
	Owner, Instructor, Substitute      live.Authority
}
type scheduleRequest struct {
	Mutation  scheduleMutation
	Operation liveOperation
}
type scheduleClaim struct {
	Kind, ID   string
	Start, End time.Time
}

type scheduleReservationRow struct {
	RequestID, ClassID, Kind, ID string
	Start, End                   time.Time
	Release                      *string
}

func scheduleReservationBounds(c scheduleClaim) (time.Time, time.Time) {
	start, end := c.Start.Truncate(time.Microsecond), c.End.Truncate(time.Microsecond)
	if end.Before(c.End) {
		end = end.Add(time.Microsecond)
	}
	return start, end
}

func scheduleReservationValid(ctx context.Context, tx pgx.Tx, row scheduleReservationRow, own string) (scheduleClaim, bool, error) {
	r, err := scheduleRequestAt(ctx, tx, row.RequestID)
	if err != nil {
		return scheduleClaim{}, false, err
	}
	var claim scheduleClaim
	found := false
	for _, c := range scheduleClaims(r.Mutation) {
		if c.Kind == row.Kind && c.ID == row.ID {
			claim, found = c, true
			break
		}
	}
	start, end := scheduleReservationBounds(claim)
	if !found || row.ClassID != r.Mutation.Work.ClassID || !row.Start.Equal(start) || !row.End.Equal(end) {
		return claim, false, live.ErrRecovery
	}
	if row.Release == nil {
		return claim, false, nil
	}
	if scheduleRejected(r.Operation) {
		var dispatched bool
		if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.schedule_dispatches WHERE mutation_id=$1)", r.Mutation.Work.MutationOperationID).Scan(&dispatched); err != nil {
			return claim, false, err
		}
		next, err := scheduleRequestAt(ctx, tx, *row.Release)
		if err != nil || dispatched {
			return claim, false, live.ErrRecovery
		}
		for _, c := range scheduleClaims(next.Mutation) {
			for _, old := range scheduleClaims(r.Mutation) {
				if c.Kind == old.Kind && c.ID == old.ID && scheduling.Overlaps(c.Start, c.End, old.Start, old.End) {
					return claim, true, nil
				}
			}
		}
		return claim, false, live.ErrRecovery
	}
	var request string
	var raw []byte
	if err = tx.QueryRow(ctx, "SELECT request_id,body FROM app.schedule_results WHERE operation_id=$1", *row.Release).Scan(&request, &raw); err != nil {
		return claim, false, live.ErrRecovery
	}
	next, err := scheduleRequestAt(ctx, tx, request)
	if err != nil {
		return claim, false, err
	}
	op, body, err := scheduleResultHead(ctx, tx, next)
	if err != nil || body == nil || op.ID != *row.Release || next.Mutation.Work.ClassID != row.ClassID || !bytes.Equal(raw, scheduleJSON(body)) || validateScheduleResult(next.Mutation.Work, body.Result, body.Result.ObservedAt) != nil {
		return claim, false, live.ErrRecovery
	}
	if !(op.ID == own && op.State == "prepared") && (op.State != "confirmed" || scheduleApplied(op, body) != nil) {
		return claim, false, live.ErrRecovery
	}
	if body.Result.Outcome == "canceled" && next.Mutation.Work.ClassRevision >= r.Mutation.Work.ClassRevision ||
		body.Result.Outcome == "scheduled" && next.Mutation.Work.ClassRevision > r.Mutation.Work.ClassRevision && scheduleCanRetire(body.Result.ObservedAt, claim, scheduleClaims(next.Mutation)) {
		return claim, true, nil
	}
	return claim, false, live.ErrRecovery
}

func scheduleReservationRows(ctx context.Context, tx pgx.Tx, query string, args ...any) ([]scheduleReservationRow, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []scheduleReservationRow{}
	for rows.Next() {
		var r scheduleReservationRow
		if err = rows.Scan(&r.RequestID, &r.ClassID, &r.Kind, &r.ID, &r.Start, &r.End, &r.Release); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if len(out) > 2000 {
		return nil, live.ErrRecovery
	}
	return out, rows.Err()
}

const scheduleReservationColumns = "request_id,class_id,resource_kind,resource_id,starts_at,ends_at,released_by"

func scheduleLockPlan(ctx context.Context, tx pgx.Tx, m scheduleMutation) ([]string, []string, error) {
	anchors := []string{m.Work.Authority.AccountID, m.Owner.AccountID, m.Instructor.AccountID, m.Substitute.AccountID}
	keys := []string{"class:" + m.Work.ClassID}
	for _, id := range []string{m.Change.ClassID, m.ReplacesID} {
		if id != "" {
			keys = append(keys, "class:"+id)
		}
	}
	for _, c := range scheduleClaims(m) {
		keys = append(keys, c.Kind+":"+c.ID)
	}
	rows, err := scheduleReservationRows(ctx, tx, "SELECT "+scheduleReservationColumns+" FROM app.schedule_reservations WHERE (class_id=$1 OR class_id=NULLIF($2,'')::uuid OR class_id=NULLIF($3,'')::uuid) AND released_by IS NULL ORDER BY request_id,resource_kind,resource_id LIMIT 2001", m.Work.ClassID, m.Change.ClassID, m.ReplacesID)
	if err != nil {
		return nil, nil, err
	}
	for _, row := range rows {
		c, _, err := scheduleReservationValid(ctx, tx, row, "")
		if err != nil {
			return nil, nil, err
		}
		keys = append(keys, c.Kind+":"+c.ID)
		if c.Kind == "person" {
			anchors = append(anchors, c.ID)
		}
	}
	return anchors, keys, nil
}

func scheduleLockMutation(ctx context.Context, tx pgx.Tx, m scheduleMutation) error {
	anchors, keys, err := scheduleLockPlan(ctx, tx, m)
	if err != nil {
		return err
	}
	if err = lockAnchors(ctx, tx, false, anchors...); err != nil {
		return err
	}
	return scheduleLocks(ctx, tx, keys...)
}

func scheduleRequestAt(ctx context.Context, tx pgx.Tx, id string) (scheduleRequest, error) {
	var r scheduleRequest
	var classID string
	var revision uint64
	var raw []byte
	if err := tx.QueryRow(ctx, "SELECT class_id,revision,body FROM app.schedule_requests WHERE operation_id=$1", id).Scan(&classID, &revision, &raw); err != nil {
		return r, err
	}
	m := &r.Mutation
	if json.Unmarshal(raw, m) != nil || !bytes.Equal(raw, scheduleJSON(m)) || m.Work.OperationID != id || m.Work.ClassID != classID || m.Work.ClassRevision != revision || m.Change.OperationID != id || scheduling.ValidateChange(m.Change) != nil || !canonicalID(m.CourseID) || !canonicalID(m.BatchID) {
		return r, live.ErrRecovery
	}
	var a live.Authority
	var err error
	r.Operation, a, err = scheduleOperation(ctx, tx, id, "schedule_change", "class", classID, m)
	if err == nil && a != m.Work.Authority {
		err = live.ErrRecovery
	}
	return r, err
}
func classHead(ctx context.Context, tx pgx.Tx, id string) (scheduleRequest, error) {
	var requestID string
	if err := tx.QueryRow(ctx, "SELECT operation_id FROM app.class_heads WHERE class_id=$1", id).Scan(&requestID); err != nil {
		return scheduleRequest{}, err
	}
	r, err := scheduleRequestAt(ctx, tx, requestID)
	if err == nil && r.Mutation.Work.ClassID != id && (r.Mutation.Source == nil || r.Mutation.Source.Class.ID != id) {
		err = live.ErrRecovery
	}
	return r, err
}
func scheduleCatalogue(ctx context.Context, tx pgx.Tx, batchID string) (string, error) {
	var courseID string
	var valid bool
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT b.course_id,bo.state='confirmed' AND co.state='confirmed' AND origin.state='confirmed',origin.intent_body
 FROM app.batches b JOIN app.courses c ON c.id=b.course_id
 JOIN app.security_operations bo ON bo.id=b.change_operation_id
 JOIN app.security_operations co ON co.id=c.change_operation_id
 JOIN app.security_operations origin ON origin.id=b.id AND origin.kind='catalogue_batch_create' WHERE b.id=$1`, batchID).Scan(&courseID, &valid, &raw)
	if err != nil {
		return "", err
	}
	var in struct {
		Request catalog.Change `json:"request"`
	}
	if !valid || json.Unmarshal(raw, &in) != nil || in.Request.Kind != "batch_create" || in.Request.OperationID != batchID || in.Request.CourseID != courseID {
		return "", live.ErrRecovery
	}
	return courseID, nil
}
func scheduleAssignment(ctx context.Context, tx pgx.Tx, course, batch, account string, start, end time.Time) error {
	rows, err := tx.Query(ctx, `SELECT i.id,i.grantor_id,i.batch_id,i.starts_at,i.expires_at,o.actor_id,o.intent_body,o.result_body
 FROM app.instructor_assignments i JOIN app.security_operations o ON o.id=i.operation_id AND o.state='confirmed' AND o.kind='catalogue_assignment_create'
 WHERE i.course_id=$1 AND (i.batch_id IS NULL OR i.batch_id=$2) AND i.account_id=$3 AND i.revoked_at IS NULL
 AND i.starts_at<=$4 AND (i.expires_at IS NULL OR i.expires_at>=$5) ORDER BY i.id LIMIT 101`, course, batch, account, start, end)
	if err != nil {
		return err
	}
	defer rows.Close()
	count := 0
	covered := false
	for rows.Next() {
		count++
		if count > 100 {
			return live.ErrRecovery
		}
		var id, grantor, actor string
		var batchID *string
		var from time.Time
		var until *time.Time
		var intent, result []byte
		if err = rows.Scan(&id, &grantor, &batchID, &from, &until, &actor, &intent, &result); err != nil {
			return err
		}
		var in struct {
			Request catalog.Change `json:"request"`
		}
		var receipt operationResult
		if json.Unmarshal(intent, &in) != nil || json.Unmarshal(result, &receipt) != nil {
			return live.ErrRecovery
		}
		c := in.Request
		scopeKind, scopeID := "course", course
		if batchID != nil {
			scopeKind, scopeID = "batch", *batchID
		}
		timesEqual := c.Assignment.ExpiresAt == nil && until == nil || c.Assignment.ExpiresAt != nil && until != nil && c.Assignment.ExpiresAt.Equal(*until)
		if c.OperationID != id || c.Kind != "assignment_create" || c.CourseID != course || c.Assignment.AccountID != account || c.Assignment.Scope.Kind != scopeKind || c.Assignment.Scope.ID != scopeID || !c.Assignment.StartsAt.Equal(from) || !timesEqual || grantor != actor || receipt.Error != "" || receipt.ResourceID != id || receipt.ResourceType != "assignment" {
			return live.ErrRecovery
		}
		covered = true
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if !covered {
		return identity.ErrForbidden
	}
	return nil
}
func (s *LiveStore) schedulePersonHost(ctx context.Context, tx pgx.Tx, account string) (hostState, error) {
	var id string
	if err := tx.QueryRow(ctx, "SELECT id FROM app.host_accounts WHERE account_id=$1", account).Scan(&id); err != nil {
		return hostState{}, err
	}
	state, err := s.hostAt(ctx, tx, id, true)
	if err != nil {
		return state, err
	}
	now, err := scheduleClock(ctx, tx)
	if err != nil {
		return state, err
	}
	if !state.Current || !state.Account.Enabled || state.Request.Operation.State != "confirmed" || state.Facts == nil || !state.Facts.Active || !state.Facts.Licensed || !scheduleFresh(state.Facts.ObservedAt, now) {
		return state, live.ErrUnavailable
	}
	if _, err = s.backgroundActor(ctx, tx, state.Request.Mutation.Binding, "instructor"); err != nil {
		return state, err
	}
	return state, nil
}
func scheduleClaims(m scheduleMutation) []scheduleClaim {
	start, end, _ := scheduling.Occupancy(m.Work.Proposal)
	claims := []scheduleClaim{{"host", m.Work.Proposal.HostAccountID, start, end}, {"person", m.Owner.AccountID, start, end}}
	if m.Instructor.AccountID != m.Owner.AccountID {
		claims = append(claims, scheduleClaim{"person", m.Instructor.AccountID, start, end})
	}
	if m.Substitute.AccountID != "" && m.Substitute.AccountID != m.Owner.AccountID && m.Substitute.AccountID != m.Instructor.AccountID {
		from, until := start, end
		if !m.Work.EffectiveFrom.IsZero() {
			from, until = m.Work.EffectiveFrom, m.Work.EffectiveUntil
		}
		claims = append(claims, scheduleClaim{"person", m.Substitute.AccountID, from, until})
	}
	return claims
}
func (s *LiveStore) scheduleEligibility(ctx context.Context, tx pgx.Tx, m scheduleMutation) error {
	if err := lockAnchors(ctx, tx, false, m.Work.Authority.AccountID, m.Owner.AccountID, m.Instructor.AccountID, m.Substitute.AccountID); err != nil {
		return err
	}
	if _, err := s.backgroundActor(ctx, tx, m.Work.Authority, "super_admin"); err != nil {
		return err
	}
	course, err := scheduleCatalogue(ctx, tx, m.BatchID)
	if err != nil {
		return err
	}
	if course != m.CourseID {
		return live.ErrRecovery
	}
	owner, err := s.hostAt(ctx, tx, m.Work.Proposal.HostAccountID, true)
	if err != nil {
		return err
	}
	if owner.Account.Status != "ready" || owner.Request.Mutation.Binding != m.Owner || owner.Facts == nil || owner.Facts.UserID != m.Work.ProviderOwnerID || owner.Facts.AccountID != m.Work.ProviderAccountID {
		return live.ErrUnavailable
	}
	primary, err := s.schedulePersonHost(ctx, tx, m.Instructor.AccountID)
	if err != nil {
		return err
	}
	if primary.Request.Mutation.Binding != m.Instructor || primary.Facts.UserID != m.Work.ProviderInstructorID || primary.Facts.Email != m.Work.ProviderInstructorEmail || primary.Facts.AccountID != m.Work.ProviderAccountID {
		return live.ErrConflict
	}
	start, end, err := scheduling.Occupancy(m.Work.Proposal)
	if err != nil {
		return err
	}
	if err = scheduleAssignment(ctx, tx, m.CourseID, m.BatchID, m.Instructor.AccountID, start, end); err != nil {
		return err
	}
	if m.Substitute.AccountID != "" {
		sub, err := s.schedulePersonHost(ctx, tx, m.Substitute.AccountID)
		if err != nil {
			return err
		}
		if sub.Request.Mutation.Binding != m.Substitute || sub.Facts.UserID != m.Work.ProviderSubstituteID || sub.Facts.Email != m.Work.ProviderSubstituteEmail || sub.Facts.AccountID != m.Work.ProviderAccountID {
			return live.ErrConflict
		}
		from, until := start, end
		if !m.Work.EffectiveFrom.IsZero() {
			from, until = m.Work.EffectiveFrom, m.Work.EffectiveUntil
		}
		if err = scheduleAssignment(ctx, tx, m.CourseID, m.BatchID, m.Substitute.AccountID, from, until); err != nil {
			return err
		}
	}
	staff := len(scheduleClaims(m)) - 1
	if owner.Account.Capacity == nil || *owner.Account.Capacity < staff {
		return live.ErrUnavailable
	}
	return nil
}
func (s *LiveStore) freezeSchedule(ctx context.Context, tx pgx.Tx, session identity.Session, c scheduling.Change) (scheduleMutation, error) {
	m := scheduleMutation{Change: c, BatchID: c.BatchID}
	proposal := c.Proposal
	var previous scheduling.Work
	var prior scheduleRequest
	if c.Kind != "create" {
		old, err := s.scheduleClass(ctx, tx, c.ClassID, false)
		if err != nil {
			return m, err
		}
		if old.Class.Revision != c.ExpectedRevision || (c.BatchID != "" && c.BatchID != old.Class.BatchID) || old.Class.ReplacementID != nil {
			return m, live.ErrConflict
		}
		head, err := classHead(ctx, tx, c.ClassID)
		if err != nil {
			return m, err
		}
		if head.Operation.State != "confirmed" || (head.Mutation.Work.OperationID != old.RequestOperationID && !scheduleRejected(head.Operation)) {
			return m, live.ErrRecovery
		}
		prior, err = scheduleRequestAt(ctx, tx, old.RequestOperationID)
		if err != nil {
			return m, err
		}
		m.PreviousRequest, m.PreviousHead = old.RequestOperationID, head.Mutation.Work.OperationID
		m.CourseID, m.BatchID = old.Class.CourseID, old.Class.BatchID
		if old.Class.ReplacesID != nil {
			m.ReplacesID = *old.Class.ReplacesID
		}
		previous = prior.Mutation.Work
		var state string
		var held bool
		if err = tx.QueryRow(ctx, "SELECT state,ever_held FROM app.classes WHERE id=$1", c.ClassID).Scan(&state, &held); err != nil {
			return m, err
		}
		resultOp, result, err := scheduleResultHead(ctx, tx, prior)
		if err != nil {
			return m, err
		}
		if result != nil && resultOp.State != "confirmed" {
			return m, live.ErrRecovery
		}
		switch c.Kind {
		case "reconcile":
			if state == "canceled" || state == "replaced" {
				return m, live.ErrConflict
			}
			dispatched, err := scheduleDispatched(ctx, tx, prior, "")
			if err != nil {
				return m, err
			}
			if !dispatched {
				aborted, err := scheduleDispatchAborted(ctx, tx, prior)
				if err != nil {
					return m, err
				}
				if !aborted {
					return m, live.ErrConflict
				}
			}
			m.Owner, m.Instructor, m.Substitute = prior.Mutation.Owner, prior.Mutation.Instructor, prior.Mutation.Substitute
			if err = lockAnchors(ctx, tx, false, session.Account.ID, m.Owner.AccountID, m.Instructor.AccountID, m.Substitute.AccountID); err != nil {
				return m, err
			}
			_, authority, err := s.browserActor(ctx, tx, session, "super_admin")
			if err != nil {
				return m, err
			}
			m.Work = previous
			m.Work.OperationID, m.Work.ClassRevision = c.OperationID, c.ExpectedRevision+1
			m.Work.Authority = authority
			m.Work.Reconciliation, m.Work.Dispatched = dispatched, dispatched
			m.Work.DispatchRecovery = !dispatched
			m.Work.ProviderMeetingID = old.ProviderMeetingID
			return m, s.scheduleEligibility(ctx, tx, m)
		case "replace":
			if state != "canceled" || held || result == nil || scheduleRejected(resultOp) || result.Result.Outcome != "canceled" {
				return m, live.ErrConflict
			}
			old.Class.ServerNow = time.Time{}
			old.Class.AllowedActions = scheduling.Actions{}
			m.Source, m.ReplacesID = &old, c.ClassID
		case "reschedule", "cancel", "substitute":
			if state != "scheduled" || result == nil || scheduleRejected(resultOp) || result.Result.Outcome != "scheduled" {
				return m, live.ErrConflict
			}
			if c.Kind == "cancel" || c.Kind == "substitute" {
				proposal = previous.Proposal
			}
			if c.Kind == "substitute" {
				proposal.SubstituteID = c.Proposal.SubstituteID
				start, end, _ := scheduling.Occupancy(proposal)
				if c.EffectiveFrom.Before(start) || c.EffectiveUntil.After(end) || (proposal.SubstituteID != nil && *proposal.SubstituteID == proposal.InstructorID) {
					return m, live.ErrValidation
				}
			}
			if proposal.HostAccountID != previous.Proposal.HostAccountID {
				return m, live.ErrConflict
			}
		default:
			return m, live.ErrValidation
		}
	}
	var ownerAccount string
	if err := tx.QueryRow(ctx, "SELECT account_id FROM app.host_accounts WHERE id=$1", proposal.HostAccountID).Scan(&ownerAccount); err != nil {
		return m, err
	}
	subID := ""
	if proposal.SubstituteID != nil {
		subID = *proposal.SubstituteID
	}
	if err := lockAnchors(ctx, tx, false, session.Account.ID, ownerAccount, proposal.InstructorID, subID); err != nil {
		return m, err
	}
	_, authority, err := s.browserActor(ctx, tx, session, "super_admin")
	if err != nil {
		return m, err
	}
	m.CourseID, err = scheduleCatalogue(ctx, tx, m.BatchID)
	if err != nil {
		return m, err
	}
	owner, err := s.hostAt(ctx, tx, proposal.HostAccountID, true)
	if err != nil {
		return m, err
	}
	primary, err := s.schedulePersonHost(ctx, tx, proposal.InstructorID)
	if err != nil {
		return m, err
	}
	if owner.Facts == nil {
		return m, live.ErrUnavailable
	}
	m.Owner, m.Instructor = owner.Request.Mutation.Binding, primary.Request.Mutation.Binding
	m.Work = scheduling.Work{OperationID: c.OperationID, MutationOperationID: c.OperationID, ClassID: c.OperationID, ClassRevision: 1, Kind: c.Kind, Authority: authority, Proposal: proposal, ProviderOwnerID: owner.Facts.UserID, ProviderInstructorID: primary.Facts.UserID, ProviderInstructorEmail: primary.Facts.Email, ProviderAccountID: owner.Facts.AccountID}
	if c.Kind != "create" && c.Kind != "replace" {
		m.Work.ClassID, m.Work.ClassRevision = c.ClassID, c.ExpectedRevision+1
		m.Work.ProviderMeetingID = previous.ProviderMeetingID
		if m.Work.ProviderOwnerID != previous.ProviderOwnerID || m.Owner != prior.Mutation.Owner {
			return m, live.ErrConflict
		}
		var meeting string
		if err = tx.QueryRow(ctx, "SELECT provider_meeting_id FROM app.classes WHERE id=$1", c.ClassID).Scan(&meeting); err != nil {
			return m, err
		}
		m.Work.ProviderMeetingID = meeting
	}
	if subID != "" {
		sub, err := s.schedulePersonHost(ctx, tx, subID)
		if err != nil {
			return m, err
		}
		m.Substitute = sub.Request.Mutation.Binding
		m.Work.ProviderSubstituteID, m.Work.ProviderSubstituteEmail = sub.Facts.UserID, sub.Facts.Email
	}
	if c.Kind == "substitute" {
		m.Work.EffectiveFrom, m.Work.EffectiveUntil = c.EffectiveFrom, c.EffectiveUntil
	}
	if c.Kind == "cancel" {
		m.Work.EffectiveFrom, m.Work.EffectiveUntil = previous.EffectiveFrom, previous.EffectiveUntil
		m.Work.CorrelationID = previous.CorrelationID
	} else {
		m.Work.CorrelationID = c.OperationID + "." + hex.EncodeToString(hashBytes(scheduleJSON(m.Work)))
	}
	return m, s.scheduleEligibility(ctx, tx, m)
}

func (s *LiveStore) schedulePrecondition(ctx context.Context, tx pgx.Tx, m scheduleMutation, reserved bool) error {
	w, c := m.Work, m.Change
	if c.Kind == "create" {
		var exists bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.classes WHERE id=$1)", w.ClassID).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return live.ErrConflict
		}
	} else {
		var revision uint64
		var requestID string
		if err := tx.QueryRow(ctx, "SELECT revision,request_id FROM app.classes WHERE id=$1", c.ClassID).Scan(&revision, &requestID); err != nil {
			return err
		}
		if revision != c.ExpectedRevision || requestID != m.PreviousRequest {
			return live.ErrConflict
		}
		head, err := classHead(ctx, tx, c.ClassID)
		if err != nil {
			return err
		}
		expected := m.PreviousHead
		if reserved {
			expected = w.OperationID
		}
		if head.Mutation.Work.OperationID != expected {
			return live.ErrConflict
		}
	}
	if c.Kind == "cancel" || c.Kind == "reconcile" {
		if w.DispatchRecovery {
			prior, err := scheduleRequestAt(ctx, tx, m.PreviousRequest)
			if err != nil {
				return err
			}
			aborted, err := scheduleDispatchAborted(ctx, tx, prior)
			if err != nil {
				return err
			}
			if !aborted {
				return live.ErrConflict
			}
		}
		return nil
	}
	now, err := scheduleClock(ctx, tx)
	if err != nil {
		return err
	}
	start, _, _ := scheduling.Occupancy(w.Proposal)
	if !start.After(now) {
		return live.ErrConflict
	}
	if c.Kind == "reschedule" || c.Kind == "substitute" {
		prior, err := scheduleRequestAt(ctx, tx, m.PreviousRequest)
		if err != nil {
			return err
		}
		start, _, _ = scheduling.Occupancy(prior.Mutation.Work.Proposal)
		if !start.After(now) {
			return live.ErrConflict
		}
	}
	return nil
}
func (s *LiveStore) reserveSchedule(ctx context.Context, tx pgx.Tx, m scheduleMutation) error {
	w := m.Work
	if err := s.schedulePrecondition(ctx, tx, m, false); err != nil {
		return err
	}
	released := map[string]bool{}
	for _, claim := range scheduleClaims(m) {
		start, end := scheduleReservationBounds(claim)
		rows, err := scheduleReservationRows(ctx, tx, "SELECT "+scheduleReservationColumns+" FROM app.schedule_reservations WHERE resource_kind=$1 AND resource_id=$2 AND starts_at<$3 AND ends_at>$4 AND class_id<>$5 ORDER BY request_id LIMIT 2001", claim.Kind, claim.ID, end, start, w.ClassID)
		if err != nil {
			return err
		}
		for _, row := range rows {
			old, done, err := scheduleReservationValid(ctx, tx, row, "")
			if err != nil {
				return err
			}
			if done || !scheduling.Overlaps(old.Start, old.End, claim.Start, claim.End) || released[row.RequestID] {
				continue
			}
			prior, err := scheduleRequestAt(ctx, tx, row.RequestID)
			if err != nil {
				return err
			}
			if !scheduleRejected(prior.Operation) {
				return live.ErrConflict
			}
			var dispatched bool
			if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.schedule_dispatches WHERE mutation_id=$1)", prior.Mutation.Work.MutationOperationID).Scan(&dispatched); err != nil {
				return err
			}
			if dispatched {
				return live.ErrConflict
			}
			released[row.RequestID] = true
		}
	}
	if _, err := tx.Exec(ctx, "INSERT INTO app.schedule_requests(operation_id,class_id,revision,body) VALUES($1,$2,$3,$4)", w.OperationID, w.ClassID, w.ClassRevision, scheduleJSON(m)); err != nil {
		return err
	}
	for id := range released {
		if _, err := tx.Exec(ctx, "UPDATE app.schedule_reservations SET released_by=$2 WHERE request_id=$1 AND released_by IS NULL", id, w.OperationID); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, "INSERT INTO app.class_heads(class_id,operation_id) VALUES($1,$2) ON CONFLICT(class_id) DO UPDATE SET operation_id=excluded.operation_id", w.ClassID, w.OperationID); err != nil {
		return err
	}
	if m.Source != nil {
		if _, err := tx.Exec(ctx, "UPDATE app.class_heads SET operation_id=$2 WHERE class_id=$1", m.Source.Class.ID, w.OperationID); err != nil {
			return err
		}
	}
	for _, claim := range scheduleClaims(m) {
		start, end := scheduleReservationBounds(claim)
		if _, err := tx.Exec(ctx, "INSERT INTO app.schedule_reservations(request_id,class_id,resource_kind,resource_id,starts_at,ends_at) VALUES($1,$2,$3,$4,$5,$6)", w.OperationID, w.ClassID, claim.Kind, claim.ID, start, end); err != nil {
			return err
		}
	}
	return nil
}
func (s *LiveStore) ScheduleChange(ctx context.Context, session identity.Session, change scheduling.Change) (live.Operation, error) {
	if ctx == nil || scheduling.ValidateChange(change) != nil || change.ExpectedRevision >= math.MaxInt64 || !canonicalID(session.Account.ID) {
		return live.Operation{}, live.ErrValidation
	}
	p, err := s.proof(ctx, change.OperationID, "")
	if err != nil {
		return live.Operation{}, scheduleError(err)
	}
	m, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (scheduleMutation, error) {
		if err := s.checkProof(ctx, tx, p); err != nil {
			return scheduleMutation{}, err
		}
		prior, err := scheduleRequestAt(ctx, tx, change.OperationID)
		if err == nil {
			if !bytes.Equal(scheduleJSON(prior.Mutation.Change), scheduleJSON(change)) || prior.Mutation.Work.Authority.AccountID != session.Account.ID {
				return scheduleMutation{}, live.ErrConflict
			}
			return prior.Mutation, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return scheduleMutation{}, err
		}
		return s.freezeSchedule(ctx, tx, session, change)
	})
	if err != nil {
		return live.Operation{}, scheduleError(err)
	}
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		if err := scheduleLockMutation(ctx, tx, m); err != nil {
			return live.Authority{}, err
		}
		_, a, err := s.browserActor(ctx, tx, session, "super_admin")
		if err != nil {
			return a, err
		}
		return a, s.scheduleEligibility(ctx, tx, m)
	}
	_, err = s.critical(ctx, liveCommand{ID: change.OperationID, Kind: "schedule_change", ActorID: session.Account.ID, ResourceKind: "class", ResourceID: m.Work.ClassID, Payload: m}, auth, func(ctx context.Context, tx pgx.Tx) error { return s.reserveSchedule(ctx, tx, m) }, func(ctx context.Context, tx pgx.Tx) (any, error) {
		head, err := classHead(ctx, tx, m.Work.ClassID)
		if err != nil {
			return nil, err
		}
		if head.Mutation.Work.OperationID != change.OperationID {
			return nil, live.ErrConflict
		}
		if err = s.schedulePrecondition(ctx, tx, m, true); err != nil {
			return nil, err
		}
		if _, err = tx.Exec(ctx, "INSERT INTO app.class_revisions(class_id,revision,request_id,body) VALUES($1,$2,$3,$4)", m.Work.ClassID, m.Work.ClassRevision, m.Work.OperationID, scheduleJSON(m)); err != nil {
			return nil, err
		}
		state := "provisioning"
		if m.Work.Reconciliation {
			state = "reconciliation_pending"
		}
		if change.Kind == "create" || change.Kind == "replace" {
			var replaces *string
			if m.ReplacesID != "" {
				replaces = &m.ReplacesID
			}
			_, err = tx.Exec(ctx, "INSERT INTO app.classes(id,course_id,batch_id,revision,request_id,state,replaces_id) VALUES($1,$2,$3,$4,$5,$6,$7)", m.Work.ClassID, m.CourseID, m.BatchID, m.Work.ClassRevision, m.Work.OperationID, state, replaces)
		} else {
			_, err = tx.Exec(ctx, "UPDATE app.classes SET revision=$2,request_id=$3,state=$4,result_id=NULL WHERE id=$1", m.Work.ClassID, m.Work.ClassRevision, m.Work.OperationID, state)
		}
		if err != nil {
			return nil, err
		}
		if m.Source != nil {
			old := m.Source.Class
			if _, err = tx.Exec(ctx, "INSERT INTO app.class_revisions(class_id,revision,request_id,body) VALUES($1,$2,$3,$4)", old.ID, old.Revision+1, m.Work.OperationID, scheduleJSON(m)); err != nil {
				return nil, err
			}
			_, err = tx.Exec(ctx, "UPDATE app.classes SET revision=$2,request_id=$3,replacement_id=$4,result_id=NULL WHERE id=$1", old.ID, old.Revision+1, m.Work.OperationID, m.Work.ClassID)
		}
		return m, err
	})
	return scheduleDone(change.OperationID, "schedule_change", "class", m.Work.ClassID, err)
}

func (s *LiveStore) scheduleClass(ctx context.Context, tx pgx.Tx, id string, lock bool) (scheduling.ClassAccess, error) {
	return s.scheduleClassAt(ctx, tx, id, lock, "")
}
func (s *LiveStore) scheduleClassAt(ctx context.Context, tx pgx.Tx, id string, lock bool, own string) (scheduling.ClassAccess, error) {
	var out scheduling.ClassAccess
	var requestID, course, batch, state, meeting string
	var revision uint64
	var resultID, replaces, replacement *string
	suffix := ""
	if lock {
		suffix = " FOR UPDATE"
	}
	if err := tx.QueryRow(ctx, "SELECT course_id,batch_id,revision,request_id,state,provider_meeting_id,result_id,replaces_id,replacement_id FROM app.classes WHERE id=$1"+suffix, id).Scan(&course, &batch, &revision, &requestID, &state, &meeting, &resultID, &replaces, &replacement); err != nil {
		return out, err
	}
	r, err := scheduleRequestAt(ctx, tx, requestID)
	if err != nil {
		return out, err
	}
	m := r.Mutation
	w := m.Work
	var body []byte
	var versionRequest string
	if err = tx.QueryRow(ctx, "SELECT request_id,body FROM app.class_revisions WHERE class_id=$1 AND revision=$2", id, revision).Scan(&versionRequest, &body); err != nil {
		return out, err
	}
	if versionRequest != requestID || !bytes.Equal(body, scheduleJSON(m)) || m.CourseID != course || m.BatchID != batch || scheduleApplied(r.Operation, m) != nil {
		return out, live.ErrRecovery
	}
	var latest uint64
	if err = tx.QueryRow(ctx, "SELECT max(revision) FROM app.class_revisions WHERE class_id=$1", id).Scan(&latest); err != nil {
		return out, err
	}
	if latest != revision {
		return out, live.ErrRecovery
	}
	var held, evidenceHeld bool
	if err = tx.QueryRow(ctx, "SELECT ever_held,EXISTS(SELECT 1 FROM app.schedule_results sr JOIN app.schedule_requests rq ON rq.operation_id=sr.request_id WHERE rq.class_id=$1 AND convert_from(sr.body,'UTF8')::jsonb->'Result'->>'Outcome' IN('unknown','held')) FROM app.classes WHERE id=$1", id).Scan(&held, &evidenceHeld); err != nil {
		return out, err
	}
	if held != evidenceHeld {
		return out, live.ErrRecovery
	}
	if w.ClassID != id {
		if m.Source == nil || m.Source.Class.ID != id || revision != m.Source.Class.Revision+1 || replacement == nil || *replacement != w.ClassID || meeting != m.Source.ProviderMeetingID {
			return out, live.ErrRecovery
		}
		out = *m.Source
		out.Class.Revision, out.RequestOperationID = revision, requestID
		out.Class.ReplacementID, out.Class.LastOperationID = replacement, &requestID
		out.Class.State, out.Class.OperationStatus = scheduling.Canceled, "confirmed"
		if resultID != nil {
			var resultRequest string
			var raw []byte
			if err = tx.QueryRow(ctx, "SELECT request_id,body FROM app.schedule_results WHERE operation_id=$1", *resultID).Scan(&resultRequest, &raw); err != nil {
				return out, err
			}
			rr, err := scheduleRequestAt(ctx, tx, resultRequest)
			if err != nil {
				return out, err
			}
			op, result, err := scheduleResultHead(ctx, tx, rr)
			if err != nil || result == nil || op.ID != *resultID || rr.Mutation.Work.ClassID != w.ClassID || rr.Mutation.ReplacesID != id || result.Result.Outcome != "scheduled" || !bytes.Equal(raw, scheduleJSON(result)) || scheduleApplied(op, result) != nil {
				return out, live.ErrRecovery
			}
			out.Class.State = scheduling.Replaced
			out.Class.LastOperationID = resultID
			if op.State != "confirmed" {
				out.Class.OperationStatus = "pending"
			}
		}
		if state != string(out.Class.State) {
			return out, live.ErrRecovery
		}
		head, err := classHead(ctx, tx, id)
		if err != nil {
			return out, err
		}
		if head.Mutation.Work.OperationID != requestID {
			return out, live.ErrRecovery
		}
		out.Class.ServerNow, err = scheduleClock(ctx, tx)
		return out, err
	}
	if w.ClassRevision != revision || (replaces == nil && m.ReplacesID != "") || (replaces != nil && *replaces != m.ReplacesID) || replacement != nil {
		return out, live.ErrRecovery
	}
	head, err := classHead(ctx, tx, id)
	if err != nil {
		return out, err
	}
	lastOperation, operationStatus := requestID, "confirmed"
	resultOp, resultBody, err := scheduleResultHead(ctx, tx, r)
	if err != nil {
		return out, err
	}
	expectedState, expectedMeeting := "provisioning", w.ProviderMeetingID
	if w.Reconciliation {
		expectedState = "reconciliation_pending"
	}
	projectHeld := false
	if resultBody != nil {
		lastOperation = resultOp.ID
		if resultOp.State != "confirmed" {
			operationStatus = "pending"
			projectHeld = true
		}
		if resultID == nil {
			if resultOp.State == "confirmed" && !scheduleRejected(resultOp) {
				return out, live.ErrRecovery
			}
			projectHeld = true
		} else {
			var resultRequest string
			var raw []byte
			if err = tx.QueryRow(ctx, "SELECT request_id,body FROM app.schedule_results WHERE operation_id=$1", *resultID).Scan(&resultRequest, &raw); err != nil {
				return out, err
			}
			if *resultID != resultOp.ID || resultRequest != requestID || !bytes.Equal(raw, scheduleJSON(resultBody)) || !(resultOp.ID == own && resultOp.State == "prepared") && scheduleApplied(resultOp, resultBody) != nil || validateScheduleResult(w, resultBody.Result, resultBody.Result.ObservedAt) != nil {
				return out, live.ErrRecovery
			}
			expectedState = resultBody.Result.Outcome
			if expectedState == "unknown" {
				expectedState = "reconciliation_pending"
			}
			if expectedState == "scheduled" {
				expectedMeeting = resultBody.Result.Meeting.ID
			}
		}
	} else if resultID != nil {
		return out, live.ErrRecovery
	}
	if state != expectedState || meeting != expectedMeeting {
		return out, live.ErrRecovery
	}
	now, err := scheduleClock(ctx, tx)
	if err != nil {
		return out, err
	}
	out.Class = scheduling.Class{ID: id, CourseID: course, BatchID: batch, Title: w.Proposal.Title, Revision: revision, State: scheduling.State(state), StartsAt: w.Proposal.StartsAt, EndsAt: w.Proposal.EndsAt, Timezone: "Asia/Kolkata", ServerNow: now, JoinWindowStartsAt: w.Proposal.StartsAt.Add(-live.StudentEarlyEntry), HostAccountID: w.Proposal.HostAccountID, InstructorID: w.Proposal.InstructorID, SubstituteID: w.Proposal.SubstituteID, ReplacesID: replaces, ReplacementID: replacement, TeachingState: "not_started", RecordingStatus: "unknown", Blockers: []string{}, LastOperationID: &requestID, OperationStatus: "confirmed", Capacity: scheduling.Capacity{StaffConnections: len(scheduleClaims(m)) - 1, Status: "unknown"}}
	out.Class.LastOperationID = &lastOperation
	out.Class.OperationStatus = operationStatus
	if projectHeld {
		out.Class.State = scheduling.Held
		out.Class.Blockers = append(out.Class.Blockers, "recovery_required")
	}
	if r.Operation.State != "confirmed" || head.Mutation.Work.OperationID != requestID {
		out.Class.State = scheduling.Held
		out.Class.OperationStatus = "pending"
		out.Class.Blockers = append(out.Class.Blockers, "recovery_required")
	}
	out.RequestOperationID = requestID
	out.ProviderMeetingID = meeting
	out.ProviderOwnerID = w.ProviderOwnerID
	out.ProviderInstructorID = w.ProviderInstructorID
	out.ProviderSubstituteID = w.ProviderSubstituteID
	out.ProviderInstructorEmail = w.ProviderInstructorEmail
	out.ProviderSubstituteEmail = w.ProviderSubstituteEmail
	out.SubstituteFrom = w.EffectiveFrom
	out.SubstituteUntil = w.EffectiveUntil
	return out, nil
}
func (s *LiveStore) StaffClass(ctx context.Context, session identity.Session, id string) (scheduling.Class, error) {
	if ctx == nil || !canonicalID(id) {
		return scheduling.Class{}, live.ErrValidation
	}
	var out scheduling.Class
	err := s.scheduleRead(ctx, session, func(ctx context.Context, tx pgx.Tx, verified bool) error {
		access, err := s.scheduleClass(ctx, tx, id, false)
		if err != nil {
			return err
		}
		out = access.Class
		return s.scheduleClassProjection(ctx, tx, session, &out, verified)
	})
	if err != nil {
		return scheduling.Class{}, scheduleError(err)
	}
	return out, nil
}
func (s *LiveStore) StaffClasses(ctx context.Context, session identity.Session, filter scheduling.ClassFilter) (scheduling.ClassPage, error) {
	out := scheduling.ClassPage{Classes: []scheduling.Class{}}
	if ctx == nil || filter.Limit < 1 || filter.Limit > 100 || filter.BatchID != "" && !canonicalID(filter.BatchID) || filter.Cursor != "" && !canonicalID(filter.Cursor) || filter.From.IsZero() != filter.To.IsZero() || !filter.From.IsZero() && !filter.To.After(filter.From) {
		return out, live.ErrValidation
	}
	err := s.scheduleRead(ctx, session, func(ctx context.Context, tx pgx.Tx, verified bool) error {
		rows, err := tx.Query(ctx, `SELECT id FROM app.classes WHERE ($1='' OR batch_id=NULLIF($1,'')::uuid) AND ($2='' OR id>NULLIF($2,'')::uuid) ORDER BY id LIMIT 501`, filter.BatchID, filter.Cursor)
		if err != nil {
			return err
		}
		ids := []string{}
		for rows.Next() {
			var id string
			if err = rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return err
		}
		if len(ids) > 500 {
			return live.ErrRecovery
		}
		for _, id := range ids {
			access, err := s.scheduleClass(ctx, tx, id, false)
			if err != nil {
				return err
			}
			c := access.Class
			if !filter.From.IsZero() && (!c.StartsAt.Before(filter.To) || !c.EndsAt.After(filter.From)) {
				continue
			}
			if len(out.Classes) == filter.Limit {
				next := out.Classes[len(out.Classes)-1].ID
				out.NextCursor = &next
				break
			}
			if err = s.scheduleClassProjection(ctx, tx, session, &c, verified); err != nil {
				return err
			}
			out.Classes = append(out.Classes, c)
		}
		return nil
	})
	if err != nil {
		return scheduling.ClassPage{Classes: []scheduling.Class{}}, scheduleError(err)
	}
	return out, nil
}
func (s *LiveStore) scheduleClassProjection(ctx context.Context, tx pgx.Tx, session identity.Session, c *scheduling.Class, verified bool) error {
	host, err := s.hostAt(ctx, tx, c.HostAccountID, verified)
	if err != nil {
		return err
	}
	c.Capacity.Purchased = host.Account.Capacity
	if !verified {
		c.State = scheduling.Held
		c.OperationStatus = "pending"
		c.Blockers = append(c.Blockers, "recovery_required")
	}
	if host.Account.Status != "ready" {
		c.Blockers = append(c.Blockers, "host_unavailable")
	}
	actor, err := currentAccount(ctx, tx, session.Account.ID)
	if err != nil {
		return err
	}
	if !verified || actor.Role != "super_admin" || c.OperationStatus != "confirmed" || host.Account.Status != "ready" || c.ReplacementID != nil {
		return nil
	}
	now, err := scheduleClock(ctx, tx)
	if err != nil {
		return err
	}
	change := scheduling.Change{OperationID: uuid.NewString(), ClassID: c.ID, ExpectedRevision: c.Revision, Reason: "Current action availability"}
	switch c.State {
	case scheduling.Scheduled:
		change.Kind = "cancel"
		if _, err = s.freezeSchedule(ctx, tx, session, change); err == nil {
			c.AllowedActions.Cancel = true
			if c.StartsAt.Add(-scheduling.PrepareWindow).After(now) {
				c.AllowedActions.Reschedule = true
				c.AllowedActions.Substitute = true
			}
		}
	case scheduling.Provisioning, scheduling.Held, scheduling.ReconciliationPending:
		change.Kind = "reconcile"
		if _, err = s.freezeSchedule(ctx, tx, session, change); err == nil {
			c.AllowedActions.Reconcile = true
		}
	case scheduling.Canceled:
		var held bool
		if err = tx.QueryRow(ctx, "SELECT ever_held FROM app.classes WHERE id=$1", c.ID).Scan(&held); err != nil {
			return err
		}
		c.AllowedActions.Replace = !held
	}
	return nil
}
