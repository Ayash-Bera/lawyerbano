package db

import (
	"context"
	"crypto/sha256"
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func LiveAccessAccountForTest(ctx context.Context, s *LiveStore, session identity.Session, id string) (string, error) {
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return "", err
	}
	l, err := s.learningProof(ctx)
	if err != nil {
		return "", err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (string, error) {
		if err := s.checkProof(ctx, tx, p); err != nil {
			return "", err
		}
		out, err := s.liveAccessAt(ctx, tx, session, id, 1, "join", l, false)
		return out.Actor.ID, err
	})
}

func TestDisposableLiveAccessCurrentAuthority(t *testing.T) {
	f := newScheduleFixture(t)
	f.store.payments = NewPaymentStore(f.store.pool, f.store.accounts, &liveTestJournal{records: map[string]string{}}, PaymentOptions{MerchantContext: "local"})
	f.assign(t, f.instructor, scheduleNow(t, f.liveTestFixture).Add(-time.Hour), f.start.Add(24*time.Hour))
	c := f.change(f.start)
	w := scheduleConfirm(t, f, c)
	read := func(session identity.Session, revision uint64, purpose string, window bool) (liveAccessFacts, error) {
		p, err := f.store.proof(f.ctx, "", "")
		if err != nil {
			return liveAccessFacts{}, err
		}
		learning, err := f.store.learningProof(f.ctx)
		if err != nil {
			return liveAccessFacts{}, err
		}
		return withTx(f.ctx, f.store.pool, func(ctx context.Context, tx pgx.Tx) (liveAccessFacts, error) {
			if err := f.store.checkProof(ctx, tx, p); err != nil {
				return liveAccessFacts{}, err
			}
			return f.store.liveAccessAt(ctx, tx, session, c.OperationID, revision, purpose, learning, window)
		})
	}
	a, err := read(f.session, 1, "start", false)
	if err != nil || a.Actor.ID != f.session.Account.ID || a.ProviderUserID != w.ProviderOwnerID || a.Class.Class.ID != c.OperationID || a.Work.CorrelationID != w.CorrelationID || a.Email == "" {
		t.Fatalf("own host authority: %+v %v", a, err)
	}
	instructor := f.session
	instructor.ID, instructor.Account.ID, instructor.Key.Subject = uuid.NewString(), f.instructor, "local|"+f.instructor
	instructor.AccessHash = sha256.Sum256([]byte(uuid.NewString()))
	if _, err = f.owner.Exec(f.ctx, "INSERT INTO app.identity_sessions(id,account_id,access_hash,refresh_ciphertext,csrf_token,access_expires_at,absolute_expires_at,idle_expires_at) VALUES($1,$2,$3,$4,'local',$5,$5,$5)", instructor.ID, instructor.Account.ID, instructor.AccessHash[:], []byte("synthetic"), instructor.AccessExpiresAt); err != nil {
		t.Fatal(err)
	}
	if got, e := read(instructor, 1, "start", false); e != nil || got.ProviderUserID != w.ProviderInstructorID || got.Actor.ID != f.instructor {
		t.Fatalf("assigned own identity: %+v %v", got, e)
	}
	for _, tc := range []struct {
		name, purpose string
		revision      uint64
		window        bool
	}{
		{"revision", "start", 2, false}, {"early", "start", 1, true}, {"student role", "join", 1, false}, {"purpose", "unknown", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, e := read(f.session, tc.revision, tc.purpose, tc.window)
			if e == nil || got.Actor.ID != "" {
				t.Fatalf("denial: %+v %v", got, e)
			}
		})
	}
	for _, role := range []string{"super_admin", "admin", "student", "instructor"} {
		other := scheduleSession(t, f, role)
		if got, e := read(other, 1, "start", false); !errors.Is(e, identity.ErrForbidden) || got.Actor.ID != "" {
			t.Fatalf("foreign %s: %+v %v", role, got, e)
		}
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", f.session.Account.ID); err != nil {
		t.Fatal(err)
	}
	if got, e := read(f.session, 1, "start", false); e == nil || got.Actor.ID != "" {
		t.Fatalf("blocked actor: %+v %v", got, e)
	}
}
