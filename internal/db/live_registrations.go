package db

import (
	"context"
	"errors"
	"reflect"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/jackc/pgx/v5"
)

type RegistrationChange struct {
	ExpectedRevision  uint64
	Action            string
	OriginalRequestID string
}

func (s *LiveStore) ChangeRegistration(ctx context.Context, session identity.Session, key, class string, in RegistrationChange) (live.Operation, error) {
	return s.changeRegistration(ctx, session, key, class, in, "")
}
func (s *LiveStore) registrationCandidate(ctx context.Context, tx pgx.Tx, session identity.Session, key, class string, in RegistrationChange, permit string, l learningProof) (registrationRequest, error) {
	var r registrationRequest
	previous := registrationState{}
	if in.OriginalRequestID != "" {
		var err error
		previous, err = registrationAt(ctx, tx, in.OriginalRequestID)
		if err != nil {
			return r, err
		}
		if previous.Request.Work.ClassID != class || previous.Request.Work.ClassRevision != in.ExpectedRevision {
			return r, live.ErrConflict
		}
	}
	var f liveAccessFacts
	var err error
	staffCancellation := in.Action == "cancel" || in.Action == "reconcile" && previous.Request.Work.Action == "cancel"
	if staffCancellation {
		candidate := previous.Request
		candidate.Work.AccountID = session.Account.ID
		candidate.Work.SessionID = session.ID
		f, err = s.registrationStaffAt(ctx, tx, session, candidate, l)
	} else {
		f, err = s.liveAccessAt(ctx, tx, session, class, in.ExpectedRevision, "join", l, false)
	}
	if err != nil {
		return r, err
	}
	spec, emails, err := accessMeeting(f.Work)
	if err != nil {
		return r, err
	}
	w := live.RegistrationWork{OperationID: key, MutationOperationID: key, ClassID: class, ClassRevision: in.ExpectedRevision, AccountID: session.Account.ID, SessionID: session.ID, Authority: f.Authority, ProviderAccountID: f.Work.ProviderAccountID, MeetingID: f.Class.ProviderMeetingID, Email: f.Email, FirstName: "Learner", Action: in.Action, ExpectedMeeting: spec, AlternativeHostEmails: emails}
	r = registrationRequest{Change: in, Work: w, TargetID: session.Account.ID, PermitID: permit, OccurrenceID: f.Class.ProviderOccurrenceID}
	if in.OriginalRequestID != "" {
		r.TargetID = previous.Request.TargetID
	}
	r.BindingID = registrationBinding(w, r.TargetID)
	head, e := registrationHead(ctx, tx, r.BindingID)
	if in.OriginalRequestID == "" {
		if e == nil {
			return r, live.ErrConflict
		}
		if !errors.Is(e, pgx.ErrNoRows) {
			return r, e
		}
		return r, nil
	}
	if e != nil {
		return r, e
	}
	if head.Operation.ID != in.OriginalRequestID || previous.Request.BindingID != r.BindingID {
		return r, live.ErrConflict
	}
	if err = registrationHistory(ctx, tx, previous.Request, ""); err != nil {
		return r, err
	}
	r.PreviousID = previous.Operation.ID
	if previous.Request.Work.MeetingID != w.MeetingID || previous.Request.Work.ProviderAccountID != w.ProviderAccountID || !reflect.DeepEqual(previous.Request.Work.ExpectedMeeting, w.ExpectedMeeting) || !reflect.DeepEqual(previous.Request.Work.AlternativeHostEmails, w.AlternativeHostEmails) {
		return r, live.ErrConflict
	}
	if !staffCancellation && previous.Request.TargetID != session.Account.ID {
		return r, identity.ErrForbidden
	}
	dispatched, err := registrationDispatchAt(ctx, tx, previous.Request, "")
	if err != nil {
		return r, err
	}
	observation, found, err := registrationResultAt(ctx, tx, previous.Request, "")
	if err != nil {
		return r, err
	}
	if scheduleRejected(previous.Operation) {
		if dispatched || found || in.Action != previous.Request.Work.Action {
			return r, live.ErrConflict
		}
		r.Work.MutationOperationID = previous.Request.Work.MutationOperationID
		r.Work.RegistrantID = previous.Request.Work.RegistrantID
	} else if !dispatched && !found && in.Action == previous.Request.Work.Action {
		aborted, err := registrationDispatchAborted(ctx, tx, previous.Request)
		if err != nil {
			return r, err
		}
		if !aborted {
			return r, live.ErrConflict
		}
		r.Work.MutationOperationID = previous.Request.Work.MutationOperationID
		r.Work.RegistrantID = previous.Request.Work.RegistrantID
	} else {
		switch in.Action {
		case "approve":
			if !found || observation.Result.Outcome != "pending" {
				return r, live.ErrConflict
			}
			r.Work.RegistrantID = observation.Result.RegistrantID
		case "cancel":
			if !found || (observation.Result.Outcome != "pending" && observation.Result.Outcome != "approved") {
				return r, live.ErrConflict
			}
			r.Work.RegistrantID = observation.Result.RegistrantID
		case "reconcile":
			r.Work.Action = previous.Request.Work.Action
			r.Work.RegistrantID = previous.Request.Work.RegistrantID
			if found && observation.Result.RegistrantID != "" {
				r.Work.RegistrantID = observation.Result.RegistrantID
			}
			r.Work.MutationOperationID = previous.Request.Work.MutationOperationID
			r.Work.Dispatched, r.Work.Reconciliation = true, true
		default:
			return r, live.ErrConflict
		}
	}
	r.Work.Email = previous.Request.Work.Email
	r.Work.FirstName, r.Work.LastName = previous.Request.Work.FirstName, previous.Request.Work.LastName
	return r, nil
}
func (s *LiveStore) changeRegistration(ctx context.Context, session identity.Session, key, class string, in RegistrationChange, permit string) (live.Operation, error) {
	if !accessInput(ctx, session, key) || !canonicalID(class) || in.ExpectedRevision == 0 || in.ExpectedRevision > 9007199254740991 || (in.Action != "create" && in.Action != "approve" && in.Action != "cancel" && in.Action != "reconcile") || (in.OriginalRequestID != "" && !canonicalID(in.OriginalRequestID)) || in.Action != "create" && in.OriginalRequestID == "" {
		return live.Operation{}, live.ErrValidation
	}
	l, err := s.learningProof(ctx)
	if err != nil {
		return live.Operation{}, scheduleError(err)
	}
	p, err := s.proof(ctx, key, "")
	if err != nil {
		return live.Operation{}, scheduleError(err)
	}
	r, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (registrationRequest, error) {
		if e := s.checkProof(ctx, tx, p); e != nil {
			return registrationRequest{}, e
		}
		old, e := registrationAt(ctx, tx, key)
		if e == nil {
			if old.Request.Change != in || old.Request.PermitID != permit || old.Request.Work.ClassID != class {
				return registrationRequest{}, live.ErrConflict
			}
			_, e = s.registrationAuthority(ctx, tx, old.Request, session, l)
			return old.Request, e
		}
		if !errors.Is(e, pgx.ErrNoRows) {
			return registrationRequest{}, e
		}
		return s.registrationCandidate(ctx, tx, session, key, class, in, permit, l)
	})
	if err != nil {
		return live.Operation{}, scheduleError(err)
	}
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		_, e := s.registrationAuthority(ctx, tx, r, session, l)
		if e != nil {
			return live.Authority{}, e
		}
		if permit != "" {
			v, e := permitAt(ctx, tx, permit)
			if e != nil {
				return live.Authority{}, e
			}
			if e = permitOwned(v, session); e != nil {
				return live.Authority{}, e
			}
			if v.Operation.State != "confirmed" || scheduleApplied(v.Operation, v.Allocation) != nil || v.Allocation.Work.Purpose != "join" || v.Allocation.Work.ClassID != class || v.Allocation.Work.ClassRevision != in.ExpectedRevision || v.Allocation.Work.Authority != r.Work.Authority {
				return live.Authority{}, live.ErrRecovery
			}
		}
		head, e := registrationHead(ctx, tx, r.BindingID)
		if errors.Is(e, pgx.ErrNoRows) && r.PreviousID == "" {
			return r.Work.Authority, nil
		}
		if e != nil {
			return live.Authority{}, e
		}
		if head.Operation.ID != key && head.Operation.ID != r.PreviousID {
			return live.Authority{}, live.ErrConflict
		}
		if head.Operation.ID == key && !reflect.DeepEqual(head.Request, r) {
			return live.Authority{}, live.ErrRecovery
		}
		if e = registrationHistory(ctx, tx, head.Request, key); e != nil {
			return live.Authority{}, e
		}
		return r.Work.Authority, nil
	}
	reserve := func(ctx context.Context, tx pgx.Tx) error {
		_, e := tx.Exec(ctx, "INSERT INTO app.live_registration_requests(operation_id,binding_id,class_id,revision,target_id,session_id,body) VALUES($1,$2,$3,$4,$5,$6,$7)", key, r.BindingID, class, in.ExpectedRevision, r.TargetID, session.ID, scheduleJSON(r))
		if e != nil {
			return e
		}
		if r.PreviousID == "" {
			_, e = tx.Exec(ctx, "INSERT INTO app.live_registration_heads(binding_id,request_id) VALUES($1,$2)", r.BindingID, key)
		} else {
			var tag interface{ RowsAffected() int64 }
			tag, e = tx.Exec(ctx, "UPDATE app.live_registration_heads SET request_id=$2 WHERE binding_id=$1 AND request_id=$3", r.BindingID, key, r.PreviousID)
			if e == nil && tag.RowsAffected() != 1 {
				e = live.ErrConflict
			}
		}
		if e == nil && permit != "" {
			_, e = tx.Exec(ctx, "INSERT INTO app.live_registration_permits(permit_id,request_id) VALUES($1,$2)", permit, key)
		}
		return e
	}
	_, err = s.critical(ctx, liveCommand{ID: key, Kind: "registration_request", ActorID: session.Account.ID, ResourceKind: "registration", ResourceID: key, Payload: r}, auth, reserve, func(ctx context.Context, tx pgx.Tx) (any, error) {
		v, e := registrationAt(ctx, tx, key)
		if e != nil {
			return nil, e
		}
		if !reflect.DeepEqual(v.Request, r) {
			return nil, live.ErrRecovery
		}
		return r, nil
	})
	return scheduleDone(key, "registration_request", "registration", key, err)
}
func (s *LiveStore) PrepareRegistration(ctx context.Context, permit string) (string, error) {
	if ctx == nil || !canonicalID(permit) {
		return "", live.ErrValidation
	}
	l, err := s.learningProof(ctx)
	if err != nil {
		return "", scheduleError(err)
	}
	// Discover only the associated pending request, then independently verify that exact operation.
	var own string
	err = s.pool.QueryRow(ctx, "SELECT r.operation_id FROM app.live_registration_permits p JOIN app.live_registration_requests r ON r.operation_id=p.request_id JOIN app.live_operations o ON o.id=r.operation_id WHERE p.permit_id=$1 AND o.state<>'confirmed'", permit).Scan(&own)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", scheduleError(err)
	}
	p, err := s.proof(ctx, own, "")
	if err != nil {
		return "", scheduleError(err)
	}
	type next struct {
		session   identity.Session
		class, id string
		change    RegistrationChange
		ready     bool
	}
	n, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (next, error) {
		var n next
		if e := s.checkProof(ctx, tx, p); e != nil {
			return n, e
		}
		v, e := permitAt(ctx, tx, permit)
		if e != nil {
			return n, e
		}
		n.session, e = registrationSession(ctx, tx, v.Allocation.Work.SessionID)
		if e != nil {
			return n, e
		}
		f, e := s.permitAccess(ctx, tx, v, n.session, l, false)
		if e != nil {
			return n, e
		}
		if v.Operation.State != "confirmed" || scheduleApplied(v.Operation, v.Allocation) != nil || v.Allocation.Work.Purpose != "join" {
			return n, live.ErrConflict
		}
		n.class = v.Allocation.Work.ClassID
		n.change.ExpectedRevision = v.Allocation.Work.ClassRevision
		binding := registrationBinding(live.RegistrationWork{ClassID: n.class, ClassRevision: n.change.ExpectedRevision, ProviderAccountID: f.Work.ProviderAccountID, MeetingID: f.Class.ProviderMeetingID}, n.session.Account.ID)
		h, e := registrationHead(ctx, tx, binding)
		if errors.Is(e, pgx.ErrNoRows) {
			n.change.Action = "create"
			n.id = accessKey("prepare-create", permit, binding)
			return n, nil
		}
		if e != nil {
			return n, e
		}
		if e = registrationHistory(ctx, tx, h.Request, own); e != nil {
			return n, e
		}
		if h.Operation.State != "confirmed" {
			if h.Request.PermitID != permit {
				return n, live.ErrRecovery
			}
			n.id = h.Operation.ID
			n.change = h.Request.Change
			return n, nil
		}
		result, found, e := registrationResultAt(ctx, tx, h.Request, "")
		if e != nil {
			return n, e
		}
		if found && result.Result.Outcome == "approved" {
			_, e = s.permitRegistrationAt(ctx, tx, f, n.session.Account.ID)
			n.ready = e == nil
			return n, e
		}
		if found && result.Result.Outcome == "pending" {
			n.change.Action = "approve"
		} else if scheduleRejected(h.Operation) {
			if h.Request.PermitID == permit {
				return n, live.ErrUnavailable
			}
			n.change.Action = h.Request.Work.Action
		} else if !found {
			resultAborted, e := registrationResultAborted(ctx, tx, h.Request)
			if e != nil {
				return n, e
			}
			aborted, e := registrationDispatchAborted(ctx, tx, h.Request)
			if e != nil {
				return n, e
			}
			if resultAborted {
				if h.Request.PermitID == permit {
					return n, live.ErrUnavailable
				}
				n.change.Action = "reconcile"
			} else if aborted {
				if h.Request.PermitID == permit {
					return n, live.ErrUnavailable
				}
				n.change.Action = h.Request.Work.Action
			} else if h.Request.Work.SessionID == n.session.ID {
				n.id = h.Operation.ID
				n.ready = true
				return n, nil
			} else {
				n.change.Action = "reconcile"
			}
		} else {
			if h.Request.PermitID == permit {
				return n, live.ErrUnavailable
			}
			n.change.Action = "reconcile"
		}
		n.change.OriginalRequestID = h.Operation.ID
		n.id = accessKey("prepare-"+n.change.Action, permit, h.Operation.ID)
		return n, nil
	})
	if err != nil {
		return "", scheduleError(err)
	}
	if n.ready {
		return n.id, nil
	}
	_, err = s.changeRegistration(ctx, n.session, n.id, n.class, n.change, permit)
	if err != nil {
		return "", err
	}
	return n.id, nil
}
