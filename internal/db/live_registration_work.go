package db

import (
	"context"
	"errors"
	"reflect"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/jackc/pgx/v5"
)

func validateRegistrationResult(w live.RegistrationWork, r live.RegistrationResult, now time.Time) error {
	if r.ObservedAt.IsZero() || r.ObservedAt.Year() < 1970 || r.ObservedAt.Year() > 9999 || r.ObservedAt.After(now) {
		return live.ErrValidation
	}
	if r.Outcome == "unknown" || r.Outcome == "held" {
		if r.RegistrantID != "" || r.Email != "" || r.Status != "" {
			return live.ErrValidation
		}
		if r.Outcome == "unknown" {
			switch r.ReasonCode {
			case "provider_uncertain", "provider_unavailable", "incomplete_search", "multiple_matches", "readback_mismatch":
				return nil
			}
		} else {
			switch r.ReasonCode {
			case "binding_conflict", "registration_limit":
				return nil
			}
		}
		return live.ErrValidation
	}
	if r.ReasonCode != "" || len(r.RegistrantID) > 256 || !accessText(r.RegistrantID, 1, 256) || r.Email != w.Email || w.RegistrantID != "" && r.RegistrantID != w.RegistrantID {
		return live.ErrValidation
	}
	switch r.Outcome {
	case "pending":
		if w.Action == "create" && r.Status == "pending" {
			return nil
		}
	case "approved":
		if (w.Action == "create" || w.Action == "approve") && r.Status == "approved" {
			return nil
		}
	case "canceled":
		if (w.Action == "create" || w.Action == "cancel") && r.Status == "denied" || w.Action == "cancel" && r.Status == "absent" {
			return nil
		}
	}
	return live.ErrValidation
}

func (s *LiveStore) LoadRegistrationWork(ctx context.Context, id string) (live.RegistrationWork, error) {
	if ctx == nil || !canonicalID(id) {
		return live.RegistrationWork{}, live.ErrValidation
	}
	l, err := s.learningProof(ctx)
	if err != nil {
		return live.RegistrationWork{}, scheduleError(err)
	}
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return live.RegistrationWork{}, scheduleError(err)
	}
	w, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (live.RegistrationWork, error) {
		if e := s.checkProof(ctx, tx, p); e != nil {
			return live.RegistrationWork{}, e
		}
		r, w, e := s.registrationCurrent(ctx, tx, id, "", l)
		if e != nil {
			return live.RegistrationWork{}, e
		}
		_, found, e := registrationResultAt(ctx, tx, r, "")
		if e == nil && found {
			e = live.ErrConflict
		}
		return w, e
	})
	if err != nil {
		return live.RegistrationWork{}, scheduleError(err)
	}
	return w, nil
}
func (s *LiveStore) ClaimRegistrationDispatch(ctx context.Context, id string) (live.RegistrationWork, bool, error) {
	if ctx == nil || !canonicalID(id) {
		return live.RegistrationWork{}, false, live.ErrValidation
	}
	l, err := s.learningProof(ctx)
	if err != nil {
		return live.RegistrationWork{}, false, scheduleError(err)
	}
	var mutation string
	err = s.pool.QueryRow(ctx, "SELECT convert_from(body,'UTF8')::jsonb->'Work'->>'MutationOperationID' FROM app.live_registration_requests WHERE operation_id=$1", id).Scan(&mutation)
	if err != nil {
		return live.RegistrationWork{}, false, scheduleError(err)
	}
	if !canonicalID(mutation) {
		return live.RegistrationWork{}, false, live.ErrRecovery
	}
	opID := registrationDispatchID(id)
	p, err := s.proof(ctx, opID, "")
	if err != nil {
		return live.RegistrationWork{}, false, scheduleError(err)
	}
	w, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (live.RegistrationWork, error) {
		if e := s.checkProof(ctx, tx, p); e != nil {
			return live.RegistrationWork{}, e
		}
		r, w, e := s.registrationCurrent(ctx, tx, id, opID, l)
		if e != nil {
			return live.RegistrationWork{}, e
		}
		if w.MutationOperationID != mutation {
			return w, live.ErrRecovery
		}
		_, found, e := registrationResultAt(ctx, tx, r, "")
		if e == nil && found {
			e = live.ErrConflict
		}
		return w, e
	})
	if err != nil {
		return live.RegistrationWork{}, false, scheduleError(err)
	}
	if w.Dispatched || w.Reconciliation {
		// An applied permission is evidence of possible dispatch, never another winner.
		var state string
		e := s.pool.QueryRow(ctx, "SELECT state FROM app.live_operations WHERE id=$1", opID).Scan(&state)
		if e == nil && state != "confirmed" {
			w.Dispatched = false
		} else if e == nil || errors.Is(e, pgx.ErrNoRows) && w.Reconciliation {
			fresh, err := s.LoadRegistrationWork(ctx, id)
			return fresh, false, err
		} else {
			return live.RegistrationWork{}, false, scheduleError(e)
		}
	}
	body := registrationPermission{RequestID: id, Work: w}
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		r, current, e := s.registrationCurrent(ctx, tx, id, opID, l)
		if e != nil {
			return live.Authority{}, e
		}
		current.Dispatched = w.Dispatched
		if !reflect.DeepEqual(current, w) {
			return live.Authority{}, live.ErrConflict
		}
		_, found, e := registrationResultAt(ctx, tx, r, "")
		if e == nil && found {
			e = live.ErrConflict
		}
		return w.Authority, e
	}
	won := false
	_, err = s.critical(ctx, liveCommand{ID: opID, Kind: "registration_dispatch", ActorID: w.AccountID, ResourceKind: "registration", ResourceID: id, Payload: body}, auth, nil, func(ctx context.Context, tx pgx.Tx) (any, error) {
		_, e := tx.Exec(ctx, "INSERT INTO app.live_registration_dispatches(mutation_id,request_id,operation_id,body) VALUES($1,$2,$3,$4)", mutation, id, opID, scheduleJSON(body))
		won = e == nil
		return body, e
	})
	if err != nil {
		return live.RegistrationWork{}, false, scheduleError(err)
	}
	fresh, err := s.LoadRegistrationWork(ctx, id)
	if err != nil {
		return live.RegistrationWork{}, false, err
	}
	return fresh, won, nil
}
func (s *LiveStore) RecordRegistrationResult(ctx context.Context, id string, result live.RegistrationResult) error {
	if ctx == nil || !canonicalID(id) {
		return live.ErrValidation
	}
	body := registrationObservation{RequestID: id, Result: result}
	opID := accessKey("registration-result", id, body)
	l, err := s.learningProof(ctx)
	if err != nil {
		return scheduleError(err)
	}
	p, err := s.proof(ctx, opID, "")
	if err != nil {
		return scheduleError(err)
	}
	r, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (registrationRequest, error) {
		if e := s.checkProof(ctx, tx, p); e != nil {
			return registrationRequest{}, e
		}
		r, w, e := s.registrationCurrent(ctx, tx, id, opID, l)
		if e != nil {
			return r, e
		}
		now, e := scheduleClock(ctx, tx)
		if e != nil {
			return r, e
		}
		if e = validateRegistrationResult(w, result, now); e != nil {
			return r, e
		}
		if result.Outcome != "unknown" && result.Outcome != "held" && !w.Dispatched && !w.Reconciliation {
			return r, live.ErrConflict
		}
		return r, nil
	})
	if err != nil {
		return scheduleError(err)
	}
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		current, w, e := s.registrationCurrent(ctx, tx, id, opID, l)
		if e != nil {
			return live.Authority{}, e
		}
		if !reflect.DeepEqual(current, r) {
			return live.Authority{}, live.ErrConflict
		}
		now, e := scheduleClock(ctx, tx)
		if e != nil {
			return live.Authority{}, e
		}
		if e = validateRegistrationResult(w, result, now); e != nil {
			return live.Authority{}, e
		}
		var head string
		e = tx.QueryRow(ctx, "SELECT operation_id FROM app.live_registration_result_heads WHERE request_id=$1", id).Scan(&head)
		if e == nil && head != opID {
			return live.Authority{}, live.ErrConflict
		}
		if e != nil && !errors.Is(e, pgx.ErrNoRows) {
			return live.Authority{}, e
		}
		return w.Authority, nil
	}
	reserve := func(ctx context.Context, tx pgx.Tx) error {
		_, e := tx.Exec(ctx, "INSERT INTO app.live_registration_result_heads(request_id,operation_id) VALUES($1,$2)", id, opID)
		return e
	}
	_, err = s.critical(ctx, liveCommand{ID: opID, Kind: "registration_result", ActorID: r.Work.AccountID, ResourceKind: "registration", ResourceID: id, Payload: body}, auth, reserve, func(ctx context.Context, tx pgx.Tx) (any, error) {
		_, e := tx.Exec(ctx, "INSERT INTO app.live_registration_results(operation_id,request_id,body) VALUES($1,$2,$3)", opID, id, scheduleJSON(body))
		if e != nil {
			return nil, e
		}
		if result.RegistrantID != "" {
			var existing, first string
			e = tx.QueryRow(ctx, "SELECT registrant_id,result_id FROM app.live_registration_bindings WHERE binding_id=$1", r.BindingID).Scan(&existing, &first)
			if errors.Is(e, pgx.ErrNoRows) {
				_, e = tx.Exec(ctx, "INSERT INTO app.live_registration_bindings(binding_id,class_id,revision,target_id,provider_account_id,meeting_id,registrant_id,result_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8)", r.BindingID, r.Work.ClassID, r.Work.ClassRevision, r.TargetID, r.Work.ProviderAccountID, r.Work.MeetingID, result.RegistrantID, opID)
			} else if e == nil {
				if existing != result.RegistrantID {
					return nil, live.ErrConflict
				}
				var source string
				if e = tx.QueryRow(ctx, "SELECT request_id FROM app.live_registration_results WHERE operation_id=$1", first).Scan(&source); e != nil {
					return nil, live.ErrRecovery
				}
				previous, e := registrationAt(ctx, tx, source)
				if e != nil {
					return nil, e
				}
				observation, found, e := registrationResultAt(ctx, tx, previous.Request, opID)
				if e != nil || !found || previous.Request.BindingID != r.BindingID || observation.Result.RegistrantID != existing {
					return nil, live.ErrRecovery
				}
			}
		}
		return body, e
	})
	return scheduleError(err)
}
