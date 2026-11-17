package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"time"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type permitAllocation struct {
	Work     live.CredentialWork
	IssuedAt time.Time
}
type permitState struct {
	Allocation permitAllocation
	Operation  liveOperation
}

func accessKey(kind, id string, body any) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, append([]byte("live-access:"+kind+":v1|"+id+"|"), hashBytes(scheduleJSON(body))...)).String()
}
func accessInput(ctx context.Context, session identity.Session, id string) bool {
	return ctx != nil && canonicalID(id) && canonicalID(session.ID) && canonicalID(session.Account.ID)
}
func accessText(value string, min, max int) bool {
	if !utf8.ValidString(value) || utf8.RuneCountInString(value) < min || utf8.RuneCountInString(value) > max {
		return false
	}
	for _, r := range value {
		if r < 32 || r >= 127 && r <= 159 {
			return false
		}
	}
	return true
}
func accessMeeting(w scheduling.Work) (live.MeetingSpec, []string, error) {
	ids, emails := []string{}, []string{}
	seenID, seenEmail := map[string]bool{}, map[string]bool{}
	for _, p := range []struct{ id, email string }{{w.ProviderInstructorID, w.ProviderInstructorEmail}, {w.ProviderSubstituteID, w.ProviderSubstituteEmail}} {
		if p.id == "" || p.id == w.ProviderOwnerID {
			continue
		}
		if seenID[p.id] || seenEmail[p.email] || !accessText(p.id, 1, 256) || !accessText(p.email, 1, 254) {
			return live.MeetingSpec{}, nil, live.ErrRecovery
		}
		ids, emails = append(ids, p.id), append(emails, p.email)
		seenID[p.id], seenEmail[p.email] = true, true
	}
	return live.MeetingSpec{OwnerID: w.ProviderOwnerID, Topic: w.Proposal.Title, Correlation: w.CorrelationID, StartsAt: w.Proposal.StartsAt.UTC(), DurationMinutes: int(w.Proposal.EndsAt.Sub(w.Proposal.StartsAt) / time.Minute), AlternativeHosts: ids}, emails, nil
}
func accessCredential(f liveAccessFacts, session identity.Session, id, purpose string, issued time.Time) (permitAllocation, error) {
	spec, emails, err := accessMeeting(f.Work)
	if err != nil {
		return permitAllocation{}, err
	}
	if !accessText(f.Actor.Name, 1, 200) {
		return permitAllocation{}, live.ErrValidation
	}
	w := live.CredentialWork{PermitID: id, ClassID: f.Class.Class.ID, SessionID: session.ID, AccountID: session.Account.ID, ClassRevision: f.Class.Class.Revision, Purpose: purpose, Authority: f.Authority, ProviderAccountID: f.Work.ProviderAccountID, MeetingID: f.Class.ProviderMeetingID, ProviderUserID: f.ProviderUserID, Email: f.Email, DisplayName: f.Actor.Name, ExpectedMeeting: spec, AlternativeHostEmails: emails, PermitExpiresAt: issued.Add(live.PermitLifetime)}
	return permitAllocation{Work: w, IssuedAt: issued}, nil
}
func permitAt(ctx context.Context, tx pgx.Tx, id string) (permitState, error) {
	var p permitState
	var raw []byte
	var class, account, session, purpose string
	var rev uint64
	var issued, expires time.Time
	err := tx.QueryRow(ctx, "SELECT class_id,revision,account_id,session_id,purpose,issued_at,expires_at,body FROM app.live_permit_requests WHERE operation_id=$1", id).Scan(&class, &rev, &account, &session, &purpose, &issued, &expires, &raw)
	if err != nil {
		return p, err
	}
	if json.Unmarshal(raw, &p.Allocation) != nil || !bytes.Equal(raw, scheduleJSON(p.Allocation)) {
		return p, live.ErrRecovery
	}
	a := p.Allocation
	w := a.Work
	if w.PermitID != id || w.ClassID != class || w.ClassRevision != rev || w.AccountID != account || w.SessionID != session || w.Purpose != purpose || !a.IssuedAt.Equal(issued) || !w.PermitExpiresAt.Equal(expires) || !expires.Equal(issued.Add(live.PermitLifetime)) || !w.ConsumedAt.IsZero() || w.RegistrantID != "" {
		return p, live.ErrRecovery
	}
	var authority live.Authority
	p.Operation, authority, err = scheduleOperation(ctx, tx, id, "permit_issue", "permit", id, a)
	if err == nil && (authority != w.Authority || authority.AccountID != account) {
		err = live.ErrRecovery
	}
	if err == nil && p.Operation.State == "confirmed" && !scheduleRejected(p.Operation) {
		err = scheduleApplied(p.Operation, a)
	}
	return p, err
}
func permitOwned(p permitState, session identity.Session) error {
	if p.Allocation.Work.AccountID != session.Account.ID || p.Allocation.Work.SessionID != session.ID {
		return live.ErrNotFound
	}
	return nil
}
func permitConsumedAt(ctx context.Context, tx pgx.Tx, p permitState, own string) (live.CredentialWork, bool, error) {
	var id string
	var at time.Time
	var raw []byte
	var w live.CredentialWork
	err := tx.QueryRow(ctx, "SELECT operation_id,consumed_at,body FROM app.live_permit_consumptions WHERE permit_id=$1", p.Allocation.Work.PermitID).Scan(&id, &at, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return w, false, nil
	}
	if err != nil {
		return w, false, err
	}
	if json.Unmarshal(raw, &w) != nil || !bytes.Equal(raw, scheduleJSON(w)) || id != accessKey("consume", w.PermitID, w.PermitID) || !w.ConsumedAt.Equal(at) || at.Before(p.Allocation.IssuedAt) || !at.Before(w.PermitExpiresAt) {
		return live.CredentialWork{}, false, live.ErrRecovery
	}
	copy := w
	copy.ConsumedAt = time.Time{}
	copy.RegistrantID = ""
	if !reflect.DeepEqual(copy, p.Allocation.Work) {
		return live.CredentialWork{}, false, live.ErrRecovery
	}
	o, a, err := scheduleOperation(ctx, tx, id, "permit_consume", "permit", w.PermitID, w)
	if err != nil || a != w.Authority || !(id == own && o.State == "prepared") && scheduleApplied(o, w) != nil || o.State != "confirmed" && id != own {
		return live.CredentialWork{}, false, live.ErrRecovery
	}
	return w, true, nil
}
func (s *LiveStore) permitAccess(ctx context.Context, tx pgx.Tx, p permitState, session identity.Session, proof learningProof, window bool) (liveAccessFacts, error) {
	if err := permitOwned(p, session); err != nil {
		return liveAccessFacts{}, err
	}
	w := p.Allocation.Work
	f, err := s.liveAccessAt(ctx, tx, session, w.ClassID, w.ClassRevision, w.Purpose, proof, window)
	if err != nil {
		return liveAccessFacts{}, err
	}
	current, err := accessCredential(f, session, w.PermitID, w.Purpose, p.Allocation.IssuedAt)
	if err != nil {
		return liveAccessFacts{}, err
	}
	if !reflect.DeepEqual(current, p.Allocation) {
		return liveAccessFacts{}, identity.ErrForbidden
	}
	return f, nil
}
func (s *LiveStore) IssuePermit(ctx context.Context, session identity.Session, key, classID string, in live.PermitRequest) (live.Permit, error) {
	if !accessInput(ctx, session, key) || !canonicalID(classID) || in.ExpectedRevision == 0 || in.ExpectedRevision > 9007199254740991 || in.Purpose != "join" && in.Purpose != "start" {
		return live.Permit{}, live.ErrValidation
	}
	learning, err := s.learningProof(ctx)
	if err != nil {
		return live.Permit{}, scheduleError(err)
	}
	proof, err := s.proof(ctx, key, "")
	if err != nil {
		return live.Permit{}, scheduleError(err)
	}
	var existing bool
	a, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (permitAllocation, error) {
		if err := s.checkProof(ctx, tx, proof); err != nil {
			return permitAllocation{}, err
		}
		old, e := permitAt(ctx, tx, key)
		if e == nil {
			if err := permitOwned(old, session); err != nil {
				return permitAllocation{}, err
			}
			w := old.Allocation.Work
			if w.ClassID != classID || w.ClassRevision != in.ExpectedRevision || w.Purpose != in.Purpose {
				return permitAllocation{}, live.ErrConflict
			}
			if _, err := s.permitAccess(ctx, tx, old, session, learning, old.Operation.State != "confirmed"); err != nil {
				return permitAllocation{}, err
			}
			if scheduleRejected(old.Operation) {
				return permitAllocation{}, identity.ErrForbidden
			}
			existing = old.Operation.State == "confirmed"
			return old.Allocation, nil
		}
		if !errors.Is(e, pgx.ErrNoRows) {
			return permitAllocation{}, e
		}
		f, e := s.liveAccessAt(ctx, tx, session, classID, in.ExpectedRevision, in.Purpose, learning, true)
		if e != nil {
			return permitAllocation{}, e
		}
		return accessCredential(f, session, key, in.Purpose, f.CheckedAt)
	})
	if err != nil {
		return live.Permit{}, scheduleError(err)
	}
	if existing {
		return s.Permit(ctx, session, key)
	}
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		f, e := s.permitAccess(ctx, tx, permitState{Allocation: a}, session, learning, true)
		if e != nil {
			return live.Authority{}, e
		}
		if !f.CheckedAt.Before(a.Work.PermitExpiresAt) {
			return live.Authority{}, live.ErrPermitExpired
		}
		return f.Authority, nil
	}
	reserve := func(ctx context.Context, tx pgx.Tx) error {
		rows, e := tx.Query(ctx, "SELECT operation_id FROM app.live_permit_requests WHERE account_id=$1 AND session_id=$2 AND class_id=$3 AND revision=$4 AND purpose=$5 AND expires_at>clock_timestamp() ORDER BY operation_id LIMIT 101", session.Account.ID, session.ID, classID, in.ExpectedRevision, in.Purpose)
		if e != nil {
			return e
		}
		ids := []string{}
		for rows.Next() {
			var id string
			if e = rows.Scan(&id); e != nil {
				rows.Close()
				return e
			}
			ids = append(ids, id)
		}
		rows.Close()
		if e = rows.Err(); e != nil {
			return e
		}
		if len(ids) > 100 {
			return live.ErrRecovery
		}
		for _, id := range ids {
			old, e := permitAt(ctx, tx, id)
			if e != nil {
				return e
			}
			if old.Operation.State != "confirmed" {
				return live.ErrRecovery
			}
			if scheduleRejected(old.Operation) {
				continue
			}
			_, consumed, e := permitConsumedAt(ctx, tx, old, "")
			if e != nil {
				return e
			}
			if !consumed {
				return live.ErrConflict
			}
		}
		_, e = tx.Exec(ctx, "INSERT INTO app.live_permit_requests(operation_id,class_id,revision,account_id,session_id,purpose,issued_at,expires_at,body) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)", key, classID, in.ExpectedRevision, session.Account.ID, session.ID, in.Purpose, a.IssuedAt, a.Work.PermitExpiresAt, scheduleJSON(a))
		return e
	}
	_, err = s.critical(ctx, liveCommand{ID: key, Kind: "permit_issue", ActorID: session.Account.ID, ResourceKind: "permit", ResourceID: key, Payload: a}, auth, reserve, func(ctx context.Context, tx pgx.Tx) (any, error) {
		p, e := permitAt(ctx, tx, key)
		if e != nil || !reflect.DeepEqual(p.Allocation, a) {
			return nil, live.ErrRecovery
		}
		return a, nil
	})
	if err != nil {
		return live.Permit{}, scheduleError(err)
	}
	return s.Permit(ctx, session, key)
}
func (s *LiveStore) Permit(ctx context.Context, session identity.Session, id string) (live.Permit, error) {
	if !accessInput(ctx, session, id) {
		return live.Permit{}, live.ErrValidation
	}
	l, err := s.learningProof(ctx)
	if err != nil {
		return live.Permit{}, scheduleError(err)
	}
	p, err := s.proof(ctx, id, "")
	if err != nil {
		return live.Permit{}, scheduleError(err)
	}
	out, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (live.Permit, error) {
		if err := s.checkProof(ctx, tx, p); err != nil {
			return live.Permit{}, err
		}
		v, e := permitAt(ctx, tx, id)
		if e != nil {
			return live.Permit{}, e
		}
		f, e := s.permitAccess(ctx, tx, v, session, l, false)
		if e != nil {
			return live.Permit{}, e
		}
		w := v.Allocation.Work
		status := "pending"
		if v.Operation.State == "confirmed" {
			status = "issued"
			if scheduleRejected(v.Operation) {
				status = "denied"
			} else {
				_, used, e := permitConsumedAt(ctx, tx, v, "")
				if e != nil {
					return live.Permit{}, e
				}
				if used {
					status = "consumed"
				} else if !f.CheckedAt.Before(w.PermitExpiresAt) {
					status = "expired"
				}
			}
		}
		return live.Permit{ID: id, ClassID: w.ClassID, ClassRevision: w.ClassRevision, Purpose: w.Purpose, Status: status, ExpiresAt: w.PermitExpiresAt}, nil
	})
	if err != nil {
		return live.Permit{}, scheduleError(err)
	}
	return out, nil
}
func (s *LiveStore) consumeWork(ctx context.Context, tx pgx.Tx, p permitState, session identity.Session, l learningProof, own string) (live.CredentialWork, bool, error) {
	f, err := s.permitAccess(ctx, tx, p, session, l, true)
	if err != nil {
		return live.CredentialWork{}, false, err
	}
	if p.Operation.State != "confirmed" || scheduleApplied(p.Operation, p.Allocation) != nil {
		return live.CredentialWork{}, false, live.ErrRecovery
	}
	if !f.CheckedAt.Before(p.Allocation.Work.PermitExpiresAt) {
		return live.CredentialWork{}, false, live.ErrPermitExpired
	}
	w, used, err := permitConsumedAt(ctx, tx, p, own)
	if err != nil {
		return live.CredentialWork{}, false, err
	}
	if !used {
		w = p.Allocation.Work
	}
	if w.Purpose == "join" {
		id, e := s.permitRegistrationAt(ctx, tx, f, w.AccountID)
		if e != nil {
			return live.CredentialWork{}, false, e
		}
		if used && w.RegistrantID != id {
			return live.CredentialWork{}, false, live.ErrRecovery
		}
		w.RegistrantID = id
	}
	// Enrollment and registration row reads may wait; sample authority and time afterward.
	f, err = s.permitAccess(ctx, tx, p, session, l, true)
	if err != nil {
		return live.CredentialWork{}, false, err
	}
	if !f.CheckedAt.Before(w.PermitExpiresAt) {
		return live.CredentialWork{}, false, live.ErrPermitExpired
	}
	if !used {
		w.ConsumedAt = f.CheckedAt
	}
	return w, used, nil
}
func (s *LiveStore) ConsumePermit(ctx context.Context, session identity.Session, id string) (live.CredentialWork, error) {
	if !accessInput(ctx, session, id) {
		return live.CredentialWork{}, live.ErrValidation
	}
	opID := accessKey("consume", id, id)
	l, err := s.learningProof(ctx)
	if err != nil {
		return live.CredentialWork{}, scheduleError(err)
	}
	p, err := s.proof(ctx, opID, "")
	if err != nil {
		return live.CredentialWork{}, scheduleError(err)
	}
	w, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (live.CredentialWork, error) {
		if err := s.checkProof(ctx, tx, p); err != nil {
			return live.CredentialWork{}, err
		}
		v, e := permitAt(ctx, tx, id)
		if e != nil {
			return live.CredentialWork{}, e
		}
		work, used, e := s.consumeWork(ctx, tx, v, session, l, opID)
		if e != nil {
			return work, e
		}
		old, e := scanLive(tx.QueryRow(ctx, "SELECT "+liveColumns+" FROM app.live_operations WHERE id=$1", opID))
		if e == nil {
			if used && old.State == "confirmed" {
				return live.CredentialWork{}, live.ErrPermitConsumed
			}
			var in liveIntent
			var stored live.CredentialWork
			if json.Unmarshal(old.Intent, &in) != nil || json.Unmarshal(in.Request, &stored) != nil {
				return live.CredentialWork{}, live.ErrRecovery
			}
			candidate := work
			candidate.ConsumedAt = stored.ConsumedAt
			if !reflect.DeepEqual(candidate, stored) {
				return live.CredentialWork{}, live.ErrConflict
			}
			return stored, nil
		}
		if !errors.Is(e, pgx.ErrNoRows) {
			return work, e
		}
		if used {
			return live.CredentialWork{}, live.ErrRecovery
		}
		return work, nil
	})
	if err != nil {
		return live.CredentialWork{}, scheduleError(err)
	}
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		v, e := permitAt(ctx, tx, id)
		if e != nil {
			return live.Authority{}, e
		}
		current, _, e := s.consumeWork(ctx, tx, v, session, l, opID)
		current.ConsumedAt = w.ConsumedAt
		if e == nil && !reflect.DeepEqual(current, w) {
			e = live.ErrConflict
		}
		return w.Authority, e
	}
	won := false
	_, err = s.critical(ctx, liveCommand{ID: opID, Kind: "permit_consume", ActorID: session.Account.ID, ResourceKind: "permit", ResourceID: id, Payload: w}, auth, nil, func(ctx context.Context, tx pgx.Tx) (any, error) {
		_, e := tx.Exec(ctx, "INSERT INTO app.live_permit_consumptions(operation_id,permit_id,consumed_at,body) VALUES($1,$2,$3,$4)", opID, id, w.ConsumedAt, scheduleJSON(w))
		if e == nil {
			won = true
		}
		return w, e
	})
	if err != nil {
		return live.CredentialWork{}, scheduleError(err)
	}
	if !won {
		return live.CredentialWork{}, live.ErrPermitConsumed
	}
	return s.LoadConsumedPermit(ctx, session, id)
}
func (s *LiveStore) LoadConsumedPermit(ctx context.Context, session identity.Session, id string) (live.CredentialWork, error) {
	if !accessInput(ctx, session, id) {
		return live.CredentialWork{}, live.ErrValidation
	}
	l, err := s.learningProof(ctx)
	if err != nil {
		return live.CredentialWork{}, scheduleError(err)
	}
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return live.CredentialWork{}, scheduleError(err)
	}
	w, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (live.CredentialWork, error) {
		if err := s.checkProof(ctx, tx, p); err != nil {
			return live.CredentialWork{}, err
		}
		v, e := permitAt(ctx, tx, id)
		if e != nil {
			return live.CredentialWork{}, e
		}
		w, used, e := s.consumeWork(ctx, tx, v, session, l, "")
		if e == nil && !used {
			e = live.ErrConflict
		}
		return w, e
	})
	if err != nil {
		return live.CredentialWork{}, scheduleError(err)
	}
	return w, nil
}
