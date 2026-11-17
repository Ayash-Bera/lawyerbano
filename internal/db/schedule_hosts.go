package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/mail"
	"strings"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/jackc/pgx/v5"
)

type hostMutation struct {
	HostID            string
	Change            scheduling.HostChange
	Binding           live.Authority
	ProviderAccountID string
}
type hostRequest struct {
	ID        string
	Revision  uint64
	Mutation  hostMutation
	Operation liveOperation
	Authority live.Authority
}
type hostObservation struct {
	RequestID string
	Facts     live.HostFacts
}
type hostApproval struct {
	RequestID        string
	ProviderCapacity *int
	Readiness        scheduling.HostReadiness
}
type hostState struct {
	Request  hostRequest
	Account  scheduling.HostAccount
	Facts    *live.HostFacts
	Approval *hostApproval
	Current  bool
}

func hostRequestAt(ctx context.Context, tx pgx.Tx, id string) (hostRequest, error) {
	r := hostRequest{ID: id}
	var hostID string
	var raw []byte
	if err := tx.QueryRow(ctx, "SELECT host_id,revision,body FROM app.host_requests WHERE operation_id=$1", id).Scan(&hostID, &r.Revision, &raw); err != nil {
		return r, err
	}
	if json.Unmarshal(raw, &r.Mutation) != nil || !bytes.Equal(raw, scheduleJSON(r.Mutation)) || r.Mutation.HostID != hostID || r.Mutation.Change.ExpectedRevision == math.MaxUint64 || r.Revision != r.Mutation.Change.ExpectedRevision+1 || r.Mutation.Binding.AccountID != r.Mutation.Change.AccountID || scheduling.ValidateHostChange(r.Mutation.Change) != nil {
		return r, live.ErrRecovery
	}
	var err error
	r.Operation, r.Authority, err = scheduleOperation(ctx, tx, id, "host_change", "host", hostID, r.Mutation)
	return r, err
}
func (s *LiveStore) hostBinding(ctx context.Context, tx pgx.Tx, r hostRequest) error {
	if r.Mutation.ProviderAccountID != s.options.ProviderAccountID || !scheduleText(s.options.ProviderAccountID, 1, 256) {
		return live.ErrUnavailable
	}
	_, err := s.backgroundActor(ctx, tx, r.Mutation.Binding, "instructor", "super_admin")
	return err
}
func (s *LiveStore) hostAuthority(ctx context.Context, tx pgx.Tx, r hostRequest) error {
	if err := lockAnchors(ctx, tx, false, r.Authority.AccountID, r.Mutation.Binding.AccountID); err != nil {
		return err
	}
	if _, err := s.backgroundActor(ctx, tx, r.Authority, "super_admin"); err != nil {
		return err
	}
	return s.hostBinding(ctx, tx, r)
}
func hostHead(ctx context.Context, tx pgx.Tx, hostID string) (hostRequest, error) {
	var id string
	if err := tx.QueryRow(ctx, "SELECT operation_id FROM app.host_heads WHERE host_id=$1", hostID).Scan(&id); err != nil {
		return hostRequest{}, err
	}
	r, err := hostRequestAt(ctx, tx, id)
	if err == nil && r.Mutation.HostID != hostID {
		err = live.ErrRecovery
	}
	return r, err
}
func hostCurrent(ctx context.Context, tx pgx.Tx, r hostRequest) error {
	head, err := hostHead(ctx, tx, r.Mutation.HostID)
	if err != nil {
		return err
	}
	if head.ID != r.ID {
		return live.ErrConflict
	}
	var id string
	var revision uint64
	if err = tx.QueryRow(ctx, "SELECT request_id,revision FROM app.host_accounts WHERE id=$1", r.Mutation.HostID).Scan(&id, &revision); err != nil {
		return err
	}
	if id != r.ID || revision != r.Revision {
		return live.ErrConflict
	}
	if r.Operation.State != "confirmed" {
		return live.ErrRecovery
	}
	return scheduleApplied(r.Operation, r.Mutation)
}

func scheduleHostAnchors(ctx context.Context, tx pgx.Tx, host string, ids ...string) error {
	var old string
	err := tx.QueryRow(ctx, "SELECT account_id FROM app.host_accounts WHERE id=$1", host).Scan(&old)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	return lockAnchors(ctx, tx, false, append(ids, old)...)
}

func (s *LiveStore) ChangeHost(ctx context.Context, session identity.Session, opID, hostID string, change scheduling.HostChange) (live.Operation, error) {
	if ctx == nil || !canonicalID(opID) || !canonicalID(hostID) || !canonicalID(session.Account.ID) || change.ExpectedRevision >= math.MaxInt64 || scheduling.ValidateHostChange(change) != nil {
		return live.Operation{}, live.ErrValidation
	}
	p, err := s.proof(ctx, opID, "")
	if err != nil {
		return live.Operation{}, scheduleError(err)
	}
	mutation, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (hostMutation, error) {
		m := hostMutation{HostID: hostID, Change: change, ProviderAccountID: s.options.ProviderAccountID}
		if err := s.checkProof(ctx, tx, p); err != nil {
			return m, err
		}
		if err := scheduleHostAnchors(ctx, tx, hostID, session.Account.ID, change.AccountID); err != nil {
			return m, err
		}
		if _, _, err := s.browserActor(ctx, tx, session, "super_admin"); err != nil {
			return m, err
		}
		old, err := hostRequestAt(ctx, tx, opID)
		if err == nil {
			if old.Mutation.HostID != hostID || !bytes.Equal(scheduleJSON(old.Mutation.Change), scheduleJSON(change)) {
				return m, live.ErrConflict
			}
			return old.Mutation, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return m, err
		}
		m.Binding, err = liveAuthorityAt(ctx, tx, change.AccountID)
		if err != nil {
			return m, err
		}
		_, err = s.backgroundActor(ctx, tx, m.Binding, "instructor", "super_admin")
		return m, err
	})
	if err != nil {
		return live.Operation{}, scheduleError(err)
	}
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		if err := scheduleHostAnchors(ctx, tx, hostID, session.Account.ID, change.AccountID); err != nil {
			return live.Authority{}, err
		}
		if err := scheduleLocks(ctx, tx, "host:"+hostID, "person:"+change.AccountID, "provider:"+change.ProviderUserID); err != nil {
			return live.Authority{}, err
		}
		_, a, err := s.browserActor(ctx, tx, session, "super_admin")
		if err != nil {
			return a, err
		}
		if err = s.hostBinding(ctx, tx, hostRequest{Mutation: mutation}); err != nil {
			return a, err
		}
		return a, nil
	}
	check := func(ctx context.Context, tx pgx.Tx) error {
		var revision uint64
		var oldAccount, oldUser string
		err := tx.QueryRow(ctx, "SELECT revision,account_id,provider_user_id FROM app.host_accounts WHERE id=$1 FOR UPDATE", hostID).Scan(&revision, &oldAccount, &oldUser)
		if errors.Is(err, pgx.ErrNoRows) {
			if change.ExpectedRevision != 0 {
				return live.ErrConflict
			}
		} else if err != nil {
			return err
		} else if revision != change.ExpectedRevision {
			return live.ErrConflict
		}
		if oldAccount != "" {
			current, err := s.hostAt(ctx, tx, hostID, true)
			if err != nil {
				return err
			}
			if !current.Current {
				head, err := hostHead(ctx, tx, hostID)
				if err != nil {
					return err
				}
				if head.ID != opID && !scheduleRejected(head.Operation) {
					return live.ErrRecovery
				}
			}
			if oldAccount != change.AccountID || oldUser != change.ProviderUserID || current.Request.Mutation.Binding != mutation.Binding {
				rows, err := scheduleReservationRows(ctx, tx, "SELECT "+scheduleReservationColumns+" FROM app.schedule_reservations WHERE (resource_kind='host' AND resource_id=$1) OR (resource_kind='person' AND resource_id=$2) ORDER BY request_id,resource_kind,resource_id LIMIT 2001", hostID, oldAccount)
				if err != nil {
					return err
				}
				for _, row := range rows {
					_, released, err := scheduleReservationValid(ctx, tx, row, "")
					if err != nil {
						return err
					}
					if !released {
						return live.ErrConflict
					}
				}
			}
		}
		var duplicate bool
		if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.host_accounts WHERE id<>$1 AND (account_id=$2 OR provider_user_id=$3))", hostID, change.AccountID, change.ProviderUserID).Scan(&duplicate); err != nil {
			return err
		}
		if duplicate {
			return live.ErrConflict
		}
		return nil
	}
	reserve := func(ctx context.Context, tx pgx.Tx) error {
		if err := check(ctx, tx); err != nil {
			return err
		}
		old, err := hostHead(ctx, tx, hostID)
		if err == nil && old.Operation.State != "confirmed" {
			return live.ErrRecovery
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if _, err = tx.Exec(ctx, "INSERT INTO app.host_requests(operation_id,host_id,revision,body) VALUES($1,$2,$3,$4)", opID, hostID, change.ExpectedRevision+1, scheduleJSON(mutation)); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "INSERT INTO app.host_heads(host_id,operation_id) VALUES($1,$2) ON CONFLICT(host_id) DO UPDATE SET operation_id=excluded.operation_id", hostID, opID)
		return err
	}
	_, err = s.critical(ctx, liveCommand{ID: opID, Kind: "host_change", ActorID: session.Account.ID, ResourceKind: "host", ResourceID: hostID, Payload: mutation}, auth, reserve, func(ctx context.Context, tx pgx.Tx) (any, error) {
		if err := check(ctx, tx); err != nil {
			return nil, err
		}
		head, err := hostHead(ctx, tx, hostID)
		if err != nil {
			return nil, err
		}
		if head.ID != opID {
			return nil, live.ErrConflict
		}
		retainReadiness := false
		if change.ExpectedRevision > 0 {
			var priorID string
			if err = tx.QueryRow(ctx, "SELECT request_id FROM app.host_accounts WHERE id=$1", hostID).Scan(&priorID); err != nil {
				return nil, err
			}
			prior, err := hostRequestAt(ctx, tx, priorID)
			if err != nil {
				return nil, err
			}
			retainReadiness = prior.Mutation.Binding == mutation.Binding && prior.Mutation.ProviderAccountID == mutation.ProviderAccountID
		}
		_, err = tx.Exec(ctx, `INSERT INTO app.host_accounts(id,account_id,provider_user_id,revision,request_id) VALUES($1,$2,$3,$4,$5)
   ON CONFLICT(id) DO UPDATE SET account_id=excluded.account_id,provider_user_id=excluded.provider_user_id,revision=excluded.revision,request_id=excluded.request_id,observation_id=NULL,
   readiness_id=CASE WHEN $6 AND host_accounts.account_id=excluded.account_id AND host_accounts.provider_user_id=excluded.provider_user_id THEN host_accounts.readiness_id END`, hostID, change.AccountID, change.ProviderUserID, change.ExpectedRevision+1, opID, retainReadiness)
		return mutation, err
	})
	return scheduleDone(opID, "host_change", "host", hostID, err)
}

func (s *LiveStore) LoadHostCheck(ctx context.Context, opID string) (scheduling.HostCheck, error) {
	if ctx == nil || !canonicalID(opID) {
		return scheduling.HostCheck{}, live.ErrValidation
	}
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return scheduling.HostCheck{}, scheduleError(err)
	}
	out, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (scheduling.HostCheck, error) {
		var out scheduling.HostCheck
		if err := s.checkProof(ctx, tx, p); err != nil {
			return out, err
		}
		r, err := hostRequestAt(ctx, tx, opID)
		if err != nil {
			return out, err
		}
		if err = s.hostAuthority(ctx, tx, r); err != nil {
			return out, err
		}
		if err = hostCurrent(ctx, tx, r); err != nil {
			return out, err
		}
		if !r.Mutation.Change.Enabled {
			return out, live.ErrUnavailable
		}
		if err = s.hostAuthority(ctx, tx, r); err != nil {
			return out, err
		}
		return scheduling.HostCheck{OperationID: opID, HostID: r.Mutation.HostID, HostRevision: r.Revision, ProviderAccountID: r.Mutation.ProviderAccountID, ProviderUserID: r.Mutation.Change.ProviderUserID, Authority: r.Authority}, nil
	})
	return out, scheduleError(err)
}

func validateHostFacts(f live.HostFacts) bool {
	if !scheduleText(f.UserID, 1, 256) || !scheduleText(f.AccountID, 1, 256) || len(f.Email) > 320 || f.ObservedAt.IsZero() || f.Capacity != nil && (*f.Capacity < 1 || *f.Capacity > 100000) {
		return false
	}
	address, err := mail.ParseAddress(f.Email)
	return err == nil && address.Address == f.Email && !strings.ContainsAny(f.Email, "\r\n\x00") && len(scheduleJSON(f)) <= 8192
}
func (s *LiveStore) RecordHostFacts(ctx context.Context, opID string, facts live.HostFacts) (retErr error) {
	defer func() { retErr = scheduleError(retErr) }()
	if ctx == nil || !canonicalID(opID) || !validateHostFacts(facts) {
		return live.ErrValidation
	}
	body := hostObservation{RequestID: opID, Facts: facts}
	resultID := scheduleKey("host_facts", opID, body)
	p, err := s.proof(ctx, resultID, "")
	if err != nil {
		return err
	}
	r, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (hostRequest, error) {
		if err := s.checkProof(ctx, tx, p); err != nil {
			return hostRequest{}, err
		}
		return hostRequestAt(ctx, tx, opID)
	})
	if err != nil {
		return err
	}
	if facts.UserID != r.Mutation.Change.ProviderUserID || facts.AccountID != r.Mutation.ProviderAccountID {
		return live.ErrValidation
	}
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		if err := s.hostAuthority(ctx, tx, r); err != nil {
			return r.Authority, err
		}
		if err := scheduleLocks(ctx, tx, "host:"+r.Mutation.HostID); err != nil {
			return r.Authority, err
		}
		if err := hostCurrent(ctx, tx, r); err != nil {
			return r.Authority, err
		}
		return r.Authority, s.hostAuthority(ctx, tx, r)
	}
	reserve := func(ctx context.Context, tx pgx.Tx) error {
		var old string
		err := tx.QueryRow(ctx, "SELECT operation_id FROM app.host_fact_heads WHERE request_id=$1", opID).Scan(&old)
		if err == nil {
			return live.ErrConflict
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		_, err = tx.Exec(ctx, "INSERT INTO app.host_fact_heads(request_id,operation_id) VALUES($1,$2)", opID, resultID)
		return err
	}
	_, err = s.critical(ctx, liveCommand{ID: resultID, Kind: "host_facts", ActorID: r.Authority.AccountID, ResourceKind: "host", ResourceID: r.Mutation.HostID, Payload: body}, auth, reserve, func(ctx context.Context, tx pgx.Tx) (any, error) {
		now, err := scheduleClock(ctx, tx)
		if err != nil {
			return nil, err
		}
		if !scheduleFresh(facts.ObservedAt, now) {
			return nil, live.ErrValidation
		}
		var head string
		if err = tx.QueryRow(ctx, "SELECT operation_id FROM app.host_fact_heads WHERE request_id=$1", opID).Scan(&head); err != nil {
			return nil, err
		}
		if head != resultID {
			return nil, live.ErrRecovery
		}
		if _, err = tx.Exec(ctx, "INSERT INTO app.host_observations(operation_id,request_id,body) VALUES($1,$2,$3)", resultID, opID, scheduleJSON(body)); err != nil {
			return nil, err
		}
		_, err = tx.Exec(ctx, `UPDATE app.host_accounts SET observation_id=$2,readiness_id=CASE WHEN
   (SELECT provider_capacity FROM app.host_readiness WHERE operation_id=readiness_id) IS NOT DISTINCT FROM $3::integer THEN readiness_id END WHERE id=$1`, r.Mutation.HostID, resultID, facts.Capacity)
		return body, err
	})
	return err
}

func (s *LiveStore) SetHostReadiness(ctx context.Context, session identity.Session, opID, hostID string, request scheduling.HostReadiness) (live.Operation, error) {
	if ctx == nil || !canonicalID(opID) || !canonicalID(hostID) || !canonicalID(session.Account.ID) || request.ExpectedRevision == 0 || request.ExpectedRevision > math.MaxInt64 || request.PurchasedCapacity < 1 || request.PurchasedCapacity > 100000 || request.ObservedAt.IsZero() || !scheduleText(request.ApprovalReference, 1, 256) || !scheduleText(request.Reason, 3, 500) {
		return live.Operation{}, live.ErrValidation
	}
	p, err := s.proof(ctx, opID, "")
	if err != nil {
		return live.Operation{}, scheduleError(err)
	}
	var r hostRequest
	body, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (hostApproval, error) {
		body := hostApproval{Readiness: request}
		if err := s.checkProof(ctx, tx, p); err != nil {
			return body, err
		}
		var err error
		r, err = hostHead(ctx, tx, hostID)
		if err != nil {
			return body, err
		}
		if err = lockAnchors(ctx, tx, false, session.Account.ID, r.Mutation.Binding.AccountID); err != nil {
			return body, err
		}
		if _, _, err = s.browserActor(ctx, tx, session, "super_admin"); err != nil {
			return body, err
		}
		body.RequestID = r.ID
		if err = hostCurrent(ctx, tx, r); err != nil {
			return body, err
		}
		if r.Revision != request.ExpectedRevision {
			return body, live.ErrConflict
		}
		old, e := scanLive(tx.QueryRow(ctx, "SELECT "+liveColumns+" FROM app.live_operations WHERE id=$1", opID))
		if e == nil {
			var in liveIntent
			if json.Unmarshal(old.Intent, &in) != nil || json.Unmarshal(in.Request, &body) != nil || !bytes.Equal(scheduleJSON(body.Readiness), scheduleJSON(request)) {
				return body, live.ErrConflict
			}
			return body, nil
		}
		if !errors.Is(e, pgx.ErrNoRows) {
			return body, e
		}
		state, err := s.hostAt(ctx, tx, hostID, true)
		if err != nil {
			return body, err
		}
		if state.Facts != nil {
			body.ProviderCapacity = state.Facts.Capacity
		}
		return body, nil
	})
	if err != nil {
		return live.Operation{}, scheduleError(err)
	}
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		if err := lockAnchors(ctx, tx, false, session.Account.ID, r.Mutation.Binding.AccountID); err != nil {
			return live.Authority{}, err
		}
		if err := scheduleLocks(ctx, tx, "host:"+hostID); err != nil {
			return live.Authority{}, err
		}
		_, a, err := s.browserActor(ctx, tx, session, "super_admin")
		if err != nil {
			return a, err
		}
		if err = s.hostBinding(ctx, tx, r); err != nil {
			return a, err
		}
		if body.RequestID != r.ID {
			return a, live.ErrConflict
		}
		return a, hostCurrent(ctx, tx, r)
	}
	_, err = s.critical(ctx, liveCommand{ID: opID, Kind: "host_readiness", ActorID: session.Account.ID, ResourceKind: "host", ResourceID: hostID, Payload: body}, auth, nil, func(ctx context.Context, tx pgx.Tx) (any, error) {
		now, err := scheduleClock(ctx, tx)
		if err != nil {
			return nil, err
		}
		if !scheduleFresh(request.ObservedAt, now) {
			return nil, live.ErrValidation
		}
		state, err := s.hostAt(ctx, tx, hostID, true)
		if err != nil {
			return nil, err
		}
		var capacity *int
		if state.Facts != nil {
			capacity = state.Facts.Capacity
		}
		if !bytes.Equal(scheduleJSON(capacity), scheduleJSON(body.ProviderCapacity)) {
			return nil, live.ErrConflict
		}
		if _, err = tx.Exec(ctx, "INSERT INTO app.host_readiness(operation_id,request_id,provider_capacity,body) VALUES($1,$2,$3,$4)", opID, r.ID, body.ProviderCapacity, scheduleJSON(body)); err != nil {
			return nil, err
		}
		_, err = tx.Exec(ctx, "UPDATE app.host_accounts SET readiness_id=$2 WHERE id=$1", hostID, opID)
		return body, err
	})
	return scheduleDone(opID, "host_readiness", "host", hostID, err)
}

func (s *LiveStore) hostAt(ctx context.Context, tx pgx.Tx, id string, verified bool) (hostState, error) {
	var state hostState
	var account, user, requestID string
	var revision uint64
	var observationID, approvalID *string
	err := tx.QueryRow(ctx, "SELECT account_id,provider_user_id,revision,request_id,observation_id,readiness_id FROM app.host_accounts WHERE id=$1", id).Scan(&account, &user, &revision, &requestID, &observationID, &approvalID)
	if err != nil {
		return state, err
	}
	r, err := hostRequestAt(ctx, tx, requestID)
	if err != nil {
		return state, err
	}
	if r.Mutation.HostID != id || r.Revision != revision || r.Mutation.Change.AccountID != account || r.Mutation.Change.ProviderUserID != user || scheduleApplied(r.Operation, r.Mutation) != nil {
		return state, live.ErrRecovery
	}
	head, err := hostHead(ctx, tx, id)
	if err != nil {
		return state, err
	}
	state.Request = r
	state.Current = head.ID == r.ID
	state.Account = scheduling.HostAccount{ID: id, AccountID: account, Label: r.Mutation.Change.Label, Revision: revision, Enabled: r.Mutation.Change.Enabled, Status: "unchecked", LastOperationID: &requestID, OperationStatus: r.Operation.State}
	confirmed := verified && state.Current && r.Operation.State == "confirmed"
	if observationID != nil {
		var raw []byte
		var observedRequest string
		var obs hostObservation
		if err = tx.QueryRow(ctx, "SELECT request_id,body FROM app.host_observations WHERE operation_id=$1", *observationID).Scan(&observedRequest, &raw); err != nil {
			return state, err
		}
		if json.Unmarshal(raw, &obs) != nil || obs.RequestID != requestID || observedRequest != requestID || !validateHostFacts(obs.Facts) || obs.Facts.UserID != user || obs.Facts.AccountID != r.Mutation.ProviderAccountID {
			return state, live.ErrRecovery
		}
		op, a, e := scheduleOperation(ctx, tx, *observationID, "host_facts", "host", id, obs)
		if e != nil || a != r.Authority || scheduleApplied(op, obs) != nil {
			return state, live.ErrRecovery
		}
		var factHead string
		if err = tx.QueryRow(ctx, "SELECT operation_id FROM app.host_fact_heads WHERE request_id=$1", requestID).Scan(&factHead); err != nil {
			return state, err
		}
		if factHead != *observationID {
			return state, live.ErrRecovery
		}
		confirmed = confirmed && op.State == "confirmed"
		state.Facts = &obs.Facts
		state.Account.CloudRecording = obs.Facts.CloudRecording
		if obs.Facts.ParticipantNotice != nil && obs.Facts.HostConfirmation != nil && obs.Facts.VoiceNotice != nil {
			consent := *obs.Facts.ParticipantNotice && *obs.Facts.HostConfirmation && *obs.Facts.VoiceNotice
			state.Account.RecordingConsent = &consent
		}
		state.Account.VerifiedAt = &obs.Facts.ObservedAt
		state.Account.Capacity = obs.Facts.Capacity
	}
	if approvalID != nil {
		var raw []byte
		var approvalRequest string
		var capacity *int
		var approval hostApproval
		if err = tx.QueryRow(ctx, "SELECT request_id,provider_capacity,body FROM app.host_readiness WHERE operation_id=$1", *approvalID).Scan(&approvalRequest, &capacity, &raw); err != nil {
			return state, err
		}
		if json.Unmarshal(raw, &approval) != nil || approvalRequest != approval.RequestID || !bytes.Equal(scheduleJSON(capacity), scheduleJSON(approval.ProviderCapacity)) {
			return state, live.ErrRecovery
		}
		prior, err := hostRequestAt(ctx, tx, approval.RequestID)
		if err != nil {
			return state, err
		}
		if prior.Mutation.HostID != id || prior.Mutation.Binding != r.Mutation.Binding || prior.Mutation.Change.ProviderUserID != user || prior.Mutation.ProviderAccountID != r.Mutation.ProviderAccountID || prior.Revision != approval.Readiness.ExpectedRevision {
			return state, live.ErrRecovery
		}
		op, _, err := scheduleOperation(ctx, tx, *approvalID, "host_readiness", "host", id, approval)
		if err != nil || scheduleApplied(op, approval) != nil {
			return state, live.ErrRecovery
		}
		confirmed = confirmed && op.State == "confirmed"
		state.Approval = &approval
		state.Account.StorageAvailable = &approval.Readiness.StorageAvailable
		if state.Account.Capacity != nil && approval.Readiness.PurchasedCapacity < *state.Account.Capacity {
			state.Account.Capacity = &approval.Readiness.PurchasedCapacity
		}
	}
	if state.Account.OperationStatus != "confirmed" {
		state.Account.OperationStatus = "pending"
	}
	if !state.Account.Enabled {
		state.Account.Status = "disabled"
	}
	if !confirmed {
		state.Account.Status = "held"
		state.Account.OperationStatus = "pending"
		return state, nil
	}
	now, err := scheduleClock(ctx, tx)
	if err != nil {
		return state, err
	}
	facts, approval := state.Facts, state.Approval
	if state.Account.Enabled && (facts != nil || approval != nil) {
		state.Account.Status = "held"
	}
	yes := func(p *bool) bool { return p != nil && *p }
	if state.Account.Enabled && s.hostBinding(ctx, tx, r) == nil && facts != nil && facts.Active && facts.Licensed && facts.Capacity != nil && scheduleFresh(facts.ObservedAt, now) && yes(facts.CloudRecording) && yes(facts.AutomaticCloudRecording) && yes(facts.ParticipantNotice) && yes(facts.HostConfirmation) && yes(facts.VoiceNotice) && approval != nil && approval.Readiness.StorageAvailable && scheduleFresh(approval.Readiness.ObservedAt, now) && bytes.Equal(scheduleJSON(facts.Capacity), scheduleJSON(approval.ProviderCapacity)) {
		state.Account.Status = "ready"
	}
	return state, nil
}
func (s *LiveStore) Host(ctx context.Context, session identity.Session, id string) (scheduling.HostAccount, error) {
	if ctx == nil || !canonicalID(id) {
		return scheduling.HostAccount{}, live.ErrValidation
	}
	var out scheduling.HostAccount
	err := s.scheduleRead(ctx, session, func(ctx context.Context, tx pgx.Tx, verified bool) error {
		state, err := s.hostAt(ctx, tx, id, verified)
		out = state.Account
		return err
	})
	if err != nil {
		return scheduling.HostAccount{}, scheduleError(err)
	}
	return out, nil
}
func (s *LiveStore) Hosts(ctx context.Context, session identity.Session, cursor string, limit int) (scheduling.HostPage, error) {
	out := scheduling.HostPage{Hosts: []scheduling.HostAccount{}}
	if ctx == nil || limit < 1 || limit > 100 || cursor != "" && !canonicalID(cursor) {
		return out, live.ErrValidation
	}
	err := s.scheduleRead(ctx, session, func(ctx context.Context, tx pgx.Tx, verified bool) error {
		rows, err := tx.Query(ctx, "SELECT id FROM app.host_accounts WHERE ($1='' OR id>NULLIF($1,'')::uuid) ORDER BY id LIMIT $2", cursor, limit+1)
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
		if len(ids) > limit {
			next := ids[limit-1]
			out.NextCursor = &next
			ids = ids[:limit]
		}
		for _, id := range ids {
			state, err := s.hostAt(ctx, tx, id, verified)
			if err != nil {
				return err
			}
			out.Hosts = append(out.Hosts, state.Account)
		}
		return nil
	})
	if err != nil {
		return scheduling.HostPage{Hosts: []scheduling.HostAccount{}}, scheduleError(err)
	}
	return out, nil
}
