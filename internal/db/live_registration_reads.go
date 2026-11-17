package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/jackc/pgx/v5"
)

type registrationRequest struct {
	Change                                                  RegistrationChange
	Work                                                    live.RegistrationWork
	BindingID, TargetID, PreviousID, PermitID, OccurrenceID string
}
type registrationState struct {
	Request   registrationRequest
	Operation liveOperation
}
type registrationObservation struct {
	RequestID string
	Result    live.RegistrationResult
}
type registrationPermission struct {
	RequestID string
	Work      live.RegistrationWork
}

func registrationBinding(w live.RegistrationWork, target string) string {
	return accessKey("registration-binding", w.ClassID, []any{w.ClassRevision, w.ProviderAccountID, w.MeetingID, target})
}
func registrationDispatchID(id string) string {
	return accessKey("registration-dispatch", id, id)
}
func registrationDispatchAborted(ctx context.Context, tx pgx.Tx, r registrationRequest) (bool, error) {
	if r.Work.Reconciliation {
		return false, nil
	}
	body := registrationPermission{RequestID: r.Work.OperationID, Work: r.Work}
	o, authority, err := scheduleOperation(ctx, tx, registrationDispatchID(r.Work.OperationID), "registration_dispatch", "registration", r.Work.OperationID, body)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil || authority != r.Work.Authority || o.State != "confirmed" {
		return false, live.ErrRecovery
	}
	return scheduleRejected(o), nil
}
func registrationAt(ctx context.Context, tx pgx.Tx, id string) (registrationState, error) {
	var v registrationState
	var raw []byte
	var binding, class, target, session string
	var revision uint64
	err := tx.QueryRow(ctx, "SELECT binding_id,class_id,revision,target_id,session_id,body FROM app.live_registration_requests WHERE operation_id=$1", id).Scan(&binding, &class, &revision, &target, &session, &raw)
	if err != nil {
		return v, err
	}
	if json.Unmarshal(raw, &v.Request) != nil || !bytes.Equal(raw, scheduleJSON(v.Request)) {
		return v, live.ErrRecovery
	}
	r, w := v.Request, v.Request.Work
	if w.OperationID != id || r.BindingID != binding || w.ClassID != class || w.ClassRevision != revision || r.TargetID != target || w.SessionID != session || binding != registrationBinding(w, target) || !canonicalID(w.MutationOperationID) || !canonicalID(w.AccountID) || w.Authority.AccountID != w.AccountID || w.Dispatched != w.Reconciliation || (w.Action != "create" && w.Action != "approve" && w.Action != "cancel") || w.FirstName != "Learner" || w.LastName != "" || !accessText(w.Email, 1, 254) || w.Email != strings.ToLower(w.Email) || (r.PreviousID != "" && !canonicalID(r.PreviousID)) || (r.PermitID != "" && !canonicalID(r.PermitID)) {
		return v, live.ErrRecovery
	}
	var a live.Authority
	v.Operation, a, err = scheduleOperation(ctx, tx, id, "registration_request", "registration", id, r)
	if err == nil && a != w.Authority {
		err = live.ErrRecovery
	}
	if err == nil && v.Operation.State == "confirmed" && !scheduleRejected(v.Operation) {
		err = scheduleApplied(v.Operation, r)
	}
	return v, err
}
func registrationHead(ctx context.Context, tx pgx.Tx, binding string) (registrationState, error) {
	var id string
	err := tx.QueryRow(ctx, "SELECT request_id FROM app.live_registration_heads WHERE binding_id=$1", binding).Scan(&id)
	if err != nil {
		return registrationState{}, err
	}
	v, err := registrationAt(ctx, tx, id)
	if err == nil && v.Request.BindingID != binding {
		err = live.ErrRecovery
	}
	return v, err
}
func registrationHistory(ctx context.Context, tx pgx.Tx, r registrationRequest, own string) error {
	seen := map[string]bool{}
	for id := r.Work.OperationID; id != ""; {
		if seen[id] || len(seen) >= 100 {
			return live.ErrRecovery
		}
		seen[id] = true
		v, err := registrationAt(ctx, tx, id)
		if err != nil {
			return err
		}
		if v.Request.BindingID != r.BindingID || v.Request.TargetID != r.TargetID {
			return live.ErrRecovery
		}
		if id != own && v.Operation.State != "confirmed" {
			return live.ErrRecovery
		}
		if !scheduleRejected(v.Operation) && !(id == own && v.Operation.State == "prepared") && scheduleApplied(v.Operation, v.Request) != nil {
			return live.ErrRecovery
		}
		if _, err = registrationDispatchAt(ctx, tx, v.Request, own); err != nil {
			return err
		}
		if _, _, err = registrationResultAt(ctx, tx, v.Request, own); err != nil {
			return err
		}
		id = v.Request.PreviousID
	}
	var count int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM app.live_registration_requests WHERE binding_id=$1", r.BindingID).Scan(&count); err != nil {
		return err
	}
	if count != len(seen) {
		return live.ErrRecovery
	}
	return nil
}
func registrationDispatchAt(ctx context.Context, tx pgx.Tx, r registrationRequest, own string) (bool, error) {
	var id, request string
	var raw []byte
	err := tx.QueryRow(ctx, "SELECT operation_id,request_id,body FROM app.live_registration_dispatches WHERE mutation_id=$1", r.Work.MutationOperationID).Scan(&id, &request, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var permission registrationPermission
	if json.Unmarshal(raw, &permission) != nil || !bytes.Equal(raw, scheduleJSON(permission)) || permission.RequestID != request {
		return false, live.ErrRecovery
	}
	source, err := registrationAt(ctx, tx, request)
	if err != nil {
		return false, err
	}
	w := source.Request.Work
	if w.MutationOperationID != r.Work.MutationOperationID || source.Request.BindingID != r.BindingID || !reflect.DeepEqual(permission.Work, w) || w.Reconciliation || w.Dispatched || source.Operation.State != "confirmed" || scheduleApplied(source.Operation, source.Request) != nil || id != registrationDispatchID(request) {
		return false, live.ErrRecovery
	}
	o, a, err := scheduleOperation(ctx, tx, id, "registration_dispatch", "registration", request, permission)
	if err != nil || a != w.Authority {
		return false, live.ErrRecovery
	}
	if id == own && o.State == "prepared" {
		return true, nil
	}
	if o.State != "confirmed" && id != own || scheduleApplied(o, permission) != nil {
		return false, live.ErrRecovery
	}
	return true, nil
}
func registrationResultAt(ctx context.Context, tx pgx.Tx, r registrationRequest, own string) (registrationObservation, bool, error) {
	var out registrationObservation
	var id string
	err := tx.QueryRow(ctx, "SELECT operation_id FROM app.live_registration_result_heads WHERE request_id=$1", r.Work.OperationID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, false, nil
	}
	if err != nil {
		return out, false, err
	}
	o, a, err := scheduleOperation(ctx, tx, id, "registration_result", "registration", r.Work.OperationID, nil)
	if err != nil || a != r.Work.Authority {
		return out, false, live.ErrRecovery
	}
	var in liveIntent
	if json.Unmarshal(o.Intent, &in) != nil || json.Unmarshal(in.Request, &out) != nil || out.RequestID != r.Work.OperationID || !bytes.Equal(in.Request, scheduleJSON(out)) || id != accessKey("registration-result", out.RequestID, out) {
		return out, false, live.ErrRecovery
	}
	var raw []byte
	var request string
	err = tx.QueryRow(ctx, "SELECT request_id,body FROM app.live_registration_results WHERE operation_id=$1", id).Scan(&request, &raw)
	if errors.Is(err, pgx.ErrNoRows) && (id == own && o.State == "prepared" || scheduleRejected(o)) {
		return out, false, nil
	}
	if err != nil || request != out.RequestID || !bytes.Equal(raw, scheduleJSON(out)) {
		return out, false, live.ErrRecovery
	}
	if !(id == own && o.State == "prepared") && (o.State != "confirmed" && id != own || scheduleApplied(o, out) != nil) {
		return out, false, live.ErrRecovery
	}
	now, err := scheduleClock(ctx, tx)
	if err == nil {
		err = validateRegistrationResult(r.Work, out.Result, now)
	}
	if err != nil {
		return out, false, live.ErrRecovery
	}
	return out, true, nil
}
func registrationSession(ctx context.Context, tx pgx.Tx, id string) (identity.Session, error) {
	s, p, err := scanSession(tx.QueryRow(ctx, sessionSelect+" WHERE s.id=$1", id))
	if err == nil && p {
		err = identity.ErrRecoveryUnavailable
	}
	return s, err
}

func registrationResultAborted(ctx context.Context, tx pgx.Tx, r registrationRequest) (bool, error) {
	_, found, err := registrationResultAt(ctx, tx, r, "")
	if err != nil || found {
		return false, err
	}
	var id string
	err = tx.QueryRow(ctx, "SELECT operation_id FROM app.live_registration_result_heads WHERE request_id=$1", r.Work.OperationID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	o, authority, err := scheduleOperation(ctx, tx, id, "registration_result", "registration", r.Work.OperationID, nil)
	if err != nil || authority != r.Work.Authority || o.State != "confirmed" {
		return false, live.ErrRecovery
	}
	return scheduleRejected(o), nil
}

func (s *LiveStore) registrationStaffAt(ctx context.Context, tx pgx.Tx, session identity.Session, r registrationRequest, p learningProof) (liveAccessFacts, error) {
	var out liveAccessFacts
	epoch, stamp, err := s.payments.lock(ctx, tx)
	if err != nil {
		return out, err
	}
	if epoch != p.Finance.Epoch || stamp != p.Finance.Revision || p.Security.Epoch != epoch {
		return out, live.ErrRecovery
	}
	if err = exportSecurityCurrent(ctx, tx, p.Security); err != nil {
		return out, err
	}
	if err = learningFinanceCurrent(ctx, tx, p.Finance); err != nil {
		return out, err
	}
	a, err := s.scheduleClass(ctx, tx, r.Work.ClassID, false)
	if err != nil {
		return out, err
	}
	plan, err := scheduleRequestAt(ctx, tx, a.RequestOperationID)
	if err != nil {
		return out, err
	}
	anchors, keys, err := scheduleLockPlan(ctx, tx, plan.Mutation)
	if err != nil {
		return out, err
	}
	if err = lockAnchors(ctx, tx, false, append(anchors, session.Account.ID, r.TargetID)...); err != nil {
		return out, err
	}
	if err = scheduleLocks(ctx, tx, append(keys, "registration:"+r.BindingID)...); err != nil {
		return out, err
	}
	a, err = s.scheduleClass(ctx, tx, r.Work.ClassID, true)
	if err != nil {
		return out, err
	}
	if a.Class.Revision != r.Work.ClassRevision || a.RequestOperationID != plan.Operation.ID {
		return out, live.ErrConflict
	}
	if a.Class.State != scheduling.Scheduled || a.Class.OperationStatus != "confirmed" || a.ProviderMeetingID != r.Work.MeetingID {
		return out, live.ErrJoinUnavailable
	}
	actor, authority, err := s.browserActor(ctx, tx, session, "super_admin")
	if err != nil {
		return out, err
	}
	owner, err := s.hostAt(ctx, tx, a.Class.HostAccountID, true)
	if err != nil {
		return out, err
	}
	if owner.Account.Status != "ready" || owner.Facts == nil || owner.Request.Mutation.Binding != plan.Mutation.Owner || owner.Facts.UserID != a.ProviderOwnerID || owner.Facts.AccountID != s.options.ProviderAccountID {
		return out, live.ErrJoinUnavailable
	}
	if _, err = s.backgroundActor(ctx, tx, plan.Mutation.Owner); err != nil {
		return out, err
	}
	now, err := scheduleClock(ctx, tx)
	if err != nil {
		return out, err
	}
	_, fresh, err := s.browserActor(ctx, tx, session, "super_admin")
	if err != nil {
		return out, err
	}
	if fresh != authority {
		return out, identity.ErrForbidden
	}
	return liveAccessFacts{Class: a, Work: plan.Mutation.Work, Actor: actor, Authority: authority, Email: strings.ToLower(actor.Email), CheckedAt: now}, nil
}
func (s *LiveStore) registrationAuthority(ctx context.Context, tx pgx.Tx, r registrationRequest, session identity.Session, p learningProof) (liveAccessFacts, error) {
	var f liveAccessFacts
	var err error
	if r.Work.AccountID != session.Account.ID || r.Work.SessionID != session.ID {
		return f, live.ErrNotFound
	}
	if r.Work.Action == "cancel" {
		f, err = s.registrationStaffAt(ctx, tx, session, r, p)
	} else {
		if r.TargetID != session.Account.ID {
			return f, identity.ErrForbidden
		}
		f, err = s.liveAccessAt(ctx, tx, session, r.Work.ClassID, r.Work.ClassRevision, "join", p, false)
	}
	if err != nil {
		return liveAccessFacts{}, err
	}
	spec, emails, err := accessMeeting(f.Work)
	if err != nil {
		return liveAccessFacts{}, err
	}
	if f.Authority != r.Work.Authority || f.Class.ProviderMeetingID != r.Work.MeetingID || f.Work.ProviderAccountID != r.Work.ProviderAccountID || !reflect.DeepEqual(spec, r.Work.ExpectedMeeting) || !reflect.DeepEqual(emails, r.Work.AlternativeHostEmails) || r.Work.Action != "cancel" && f.Email != r.Work.Email || r.OccurrenceID != "" && f.Class.ProviderOccurrenceID != "" && r.OccurrenceID != f.Class.ProviderOccurrenceID {
		return liveAccessFacts{}, identity.ErrForbidden
	}
	return f, nil
}
func (s *LiveStore) registrationCurrent(ctx context.Context, tx pgx.Tx, id, own string, p learningProof) (registrationRequest, live.RegistrationWork, error) {
	v, err := registrationAt(ctx, tx, id)
	if err != nil {
		return registrationRequest{}, live.RegistrationWork{}, err
	}
	r := v.Request
	session, err := registrationSession(ctx, tx, r.Work.SessionID)
	if err != nil {
		return r, live.RegistrationWork{}, err
	}
	if _, err = s.registrationAuthority(ctx, tx, r, session, p); err != nil {
		return r, live.RegistrationWork{}, err
	}
	head, err := registrationHead(ctx, tx, r.BindingID)
	if err != nil {
		return r, live.RegistrationWork{}, err
	}
	if head.Request.Work.OperationID != id {
		return r, live.RegistrationWork{}, live.ErrConflict
	}
	if err = registrationHistory(ctx, tx, r, own); err != nil {
		return r, live.RegistrationWork{}, err
	}
	if scheduleRejected(v.Operation) {
		return r, live.RegistrationWork{}, live.ErrConflict
	}
	dispatched, err := registrationDispatchAt(ctx, tx, r, own)
	if err != nil {
		return r, live.RegistrationWork{}, err
	}
	if _, _, err = registrationResultAt(ctx, tx, r, own); err != nil {
		return r, live.RegistrationWork{}, err
	}
	w := r.Work
	w.Dispatched = w.Dispatched || dispatched
	return r, w, nil
}
func (s *LiveStore) permitRegistrationAt(ctx context.Context, tx pgx.Tx, f liveAccessFacts, target string) (string, error) {
	w := live.RegistrationWork{ClassID: f.Class.Class.ID, ClassRevision: f.Class.Class.Revision, ProviderAccountID: f.Work.ProviderAccountID, MeetingID: f.Class.ProviderMeetingID}
	h, err := registrationHead(ctx, tx, registrationBinding(w, target))
	if errors.Is(err, pgx.ErrNoRows) {
		return "", live.ErrRegistrationPending
	}
	if err != nil {
		return "", err
	}
	r := h.Request
	if err = registrationHistory(ctx, tx, r, ""); err != nil {
		return "", err
	}
	if r.OccurrenceID != "" && f.Class.ProviderOccurrenceID != "" && r.OccurrenceID != f.Class.ProviderOccurrenceID {
		return "", live.ErrRegistrationPending
	}
	result, found, err := registrationResultAt(ctx, tx, r, "")
	if err != nil {
		return "", err
	}
	if !found || result.Result.Outcome != "approved" {
		return "", live.ErrRegistrationPending
	}
	account, err := s.liveRegistrantBindingAt(ctx, tx, w.ClassID, w.ClassRevision, w.MeetingID, result.Result.RegistrantID)
	if err != nil {
		return "", err
	}
	if account != target {
		return "", live.ErrRecovery
	}
	return result.Result.RegistrantID, nil
}
func (s *LiveStore) liveRegistrantBindingAt(ctx context.Context, tx pgx.Tx, classID string, revision uint64, meetingID, registrantID string) (string, error) {
	var binding, target, resultID string
	err := tx.QueryRow(ctx, "SELECT binding_id,target_id,result_id FROM app.live_registration_bindings WHERE class_id=$1 AND revision=$2 AND provider_account_id=$3 AND meeting_id=$4 AND registrant_id=$5", classID, revision, s.options.ProviderAccountID, meetingID, registrantID).Scan(&binding, &target, &resultID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var firstRequest string
	if err = tx.QueryRow(ctx, "SELECT request_id FROM app.live_registration_results WHERE operation_id=$1", resultID).Scan(&firstRequest); err != nil {
		return "", live.ErrRecovery
	}
	first, err := registrationAt(ctx, tx, firstRequest)
	if err != nil {
		return "", err
	}
	if first.Request.BindingID != binding || first.Request.TargetID != target {
		return "", live.ErrRecovery
	}
	firstResult, found, err := registrationResultAt(ctx, tx, first.Request, "")
	if err != nil {
		return "", err
	}
	if !found || firstResult.Result.RegistrantID != registrantID {
		return "", live.ErrRecovery
	}
	h, err := registrationHead(ctx, tx, binding)
	if err != nil {
		return "", err
	}
	if err = registrationHistory(ctx, tx, h.Request, ""); err != nil {
		return "", err
	}
	result, found, err := registrationResultAt(ctx, tx, h.Request, "")
	if err != nil {
		return "", err
	}
	if !found || result.Result.Outcome != "approved" || result.Result.RegistrantID != registrantID {
		return "", nil
	}
	if h.Request.Work.ClassID != classID || h.Request.Work.ClassRevision != revision || h.Request.Work.ProviderAccountID != s.options.ProviderAccountID || h.Request.Work.MeetingID != meetingID || h.Request.TargetID != target {
		return "", live.ErrRecovery
	}
	return target, nil
}
