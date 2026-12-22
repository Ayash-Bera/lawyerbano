package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type reviewTestJournal struct {
	mu       sync.Mutex
	records  map[string]recovery.Evidence
	write    func(recovery.Evidence)
	verified func()
}

func (j *reviewTestJournal) Record(_ context.Context, e recovery.Evidence) error {
	if j.write != nil {
		j.write(e)
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	key := e.OperationID + e.Stage
	if old, ok := j.records[key]; ok && !sameRecoveryHistory(old, e) {
		return recovery.ErrConflict
	}
	j.records[key] = e
	return nil
}

func (j *reviewTestJournal) Verify(_ context.Context, _ int64, records []recovery.Evidence) error {
	j.mu.Lock()
	err := error(nil)
	if len(records) != len(j.records) {
		err = recovery.ErrHeld
	}
	for _, e := range records {
		if !sameRecoveryHistory(j.records[e.OperationID+e.Stage], e) {
			err = recovery.ErrHeld
		}
	}
	j.mu.Unlock()
	if err == nil && j.verified != nil {
		j.verified()
	}
	return err
}

func TestRecoveryReviewProofInventory(t *testing.T) {
	ctx := context.Background()
	id, other := uuid.NewString(), uuid.NewString()
	intent := recovery.Evidence{OperationID: id, Kind: "order_create", Stage: "intent", Body: json.RawMessage(`{"epoch":1}`)}
	applied := recovery.Evidence{OperationID: id, Kind: "order_create", Stage: "applied", Body: json.RawMessage(`{"epoch":1,"result":{}}`)}
	predecessor := recovery.Evidence{OperationID: other, Kind: "order_create", Stage: "applied", Body: json.RawMessage(`{"epoch":1,"result":{}}`)}
	for _, state := range []string{"prepared", "applied", "confirmed"} {
		t.Run(state, func(t *testing.T) {
			p := reviewProof{own: id, financial: financialHistory{Epoch: 1, Operations: []financialOperation{{ID: id, State: state}}, Records: []recovery.Evidence{predecessor, intent}}}
			if state != "prepared" {
				p.financial.Records = append(p.financial.Records, applied)
			}
			j := &reviewTestJournal{records: map[string]recovery.Evidence{other + "applied": predecessor}}
			if state != "prepared" {
				j.records[id+"intent"] = intent
			}
			err := verifyReviewFinancial(ctx, j, p)
			if (state == "confirmed") != (err != nil) {
				t.Fatal("pending write classification", err)
			}
			for _, e := range p.financial.Records {
				j.records[e.OperationID+e.Stage] = e
			}
			if err := verifyReviewFinancial(ctx, j, p); err != nil {
				t.Fatal("exact inventory", err)
			}
			delete(j.records, other+"applied")
			if verifyReviewFinancial(ctx, j, p) == nil {
				t.Fatal("missing predecessor accepted")
			}
			j.records[other+"applied"] = predecessor
			j.records["unknown"] = predecessor
			if verifyReviewFinancial(ctx, j, p) == nil {
				t.Fatal("extra evidence accepted")
			}
		})
	}
}

func TestRecoveryReviewAnchors(t *testing.T) {
	a, b := uuid.NewString(), uuid.NewString()
	var auth financialAuthority
	auth.Session.Account.ID = a
	auth.Anchors = []string{b, a, b}
	auth.Reauthorize = func(context.Context, pgx.Tx, financialAuthorityPhase) error { return nil }
	before := slices.Clone(auth.Anchors)
	got, err := reviewAnchors(auth)
	if err != nil || len(got) != 2 || !slices.IsSorted(got) || !slices.Equal(before, auth.Anchors) {
		t.Fatal(got, err)
	}
	auth.Reauthorize = nil
	if _, err = reviewAnchors(auth); err == nil {
		t.Fatal("missing current authority accepted")
	}
}

func financialPreparedCorruptionFixture(t *testing.T, ctx context.Context, owner *pgx.Conn, id string, corrupt []byte) (func(), func()) {
	t.Helper()
	const constraintQuery = `SELECT conname,pg_get_constraintdef(oid),convalidated
FROM pg_constraint WHERE conrelid='app.financial_operations'::regclass AND contype='c'
AND cardinality(conkey)=2 AND conkey @> ARRAY[
 (SELECT attnum FROM pg_attribute WHERE attrelid='app.financial_operations'::regclass AND attname='state'),
 (SELECT attnum FROM pg_attribute WHERE attrelid='app.financial_operations'::regclass AND attname='result_body')
]::smallint[]`
	var name, definition string
	var validated bool
	if err := owner.QueryRow(ctx, constraintQuery).Scan(&name, &definition, &validated); err != nil || !validated {
		t.Fatal("original prepared-result constraint unavailable", err)
	}
	quoted := pgx.Identifier{name}.Sanitize()
	restore := func() {
		t.Helper()
		if _, err := owner.Exec(ctx, "UPDATE app.financial_operations SET result_body=NULL WHERE id=$1 AND state='prepared'", id); err != nil {
			t.Fatal("restore genuine NULL fixture", err)
		}
		if _, err := owner.Exec(ctx, "ALTER TABLE app.financial_operations VALIDATE CONSTRAINT "+quoted); err != nil {
			t.Fatal("validate original fixture constraint", err)
		}
		var currentName, currentDefinition string
		if err := owner.QueryRow(ctx, constraintQuery).Scan(&currentName, &currentDefinition, &validated); err != nil || !validated || currentName != name || currentDefinition != definition {
			t.Fatal("original fixture constraint changed", err)
		}
	}
	t.Cleanup(restore)
	inject := func() {
		t.Helper()
		tx, err := owner.Begin(ctx)
		if err != nil {
			t.Fatal("begin disposable corruption fixture", err)
		}
		defer tx.Rollback(ctx)
		if _, err = tx.Exec(ctx, "ALTER TABLE app.financial_operations DROP CONSTRAINT "+quoted); err != nil {
			t.Fatal("suspend original fixture constraint", err)
		}
		if tag, err := tx.Exec(ctx, "UPDATE app.financial_operations SET result_body=$2 WHERE id=$1", id, corrupt); err != nil || tag.RowsAffected() != 1 {
			t.Fatal("inject original retained corruption", err)
		}
		if _, err = tx.Exec(ctx, "ALTER TABLE app.financial_operations ADD CONSTRAINT "+quoted+" "+definition+" NOT VALID"); err != nil {
			t.Fatal("restore original fixture predicate", err)
		}
		if err = tx.Commit(ctx); err != nil {
			t.Fatal("commit disposable corruption fixture", err)
		}
		var currentName, currentDefinition string
		if err := owner.QueryRow(ctx, constraintQuery).Scan(&currentName, &currentDefinition, &validated); err != nil || validated || currentName != name || currentDefinition != definition+" NOT VALID" {
			t.Fatal("corruption fixture lost original constraint", err)
		}
	}
	return inject, restore
}

func TestRecoveryFinanceProofSQL(t *testing.T) {
	if os.Getenv("TEST_RECOVERY_PROOF") != "1" {
		t.Skip("explicit disposable proof lane required")
	}
	ownerURL, runtimeURL := os.Getenv("TEST_MIGRATION_DATABASE_URL"), os.Getenv("TEST_DATABASE_URL")
	if !strings.Contains(ownerURL, "127.0.0.1:") || !strings.Contains(ownerURL, "/lawyerbano_test?") {
		t.Fatal("confined source required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	if err := Migrate(ctx, ownerURL); err != nil {
		t.Fatal(err)
	}
	owner, err := pgx.Connect(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(ctx)
	pool, err := Open(ctx, runtimeURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := owner.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	reset := func() {
		exec("TRUNCATE app.accounts,app.security_operations,app.financial_operations,app.payment_events CASCADE; UPDATE app.recovery_barrier SET held=false,epoch=1; UPDATE app.financial_guard SET revision=1")
	}
	defer reset()
	fixture := func(t *testing.T) (*PaymentStore, identity.Session, *reviewTestJournal) {
		reset()
		security := &reviewTestJournal{records: map[string]recovery.Evidence{}}
		accounts := NewIdentityStore(pool, security)
		now := time.Now().UTC()
		key := identity.Key{Issuer: "https://proof.example.test/", Subject: "auth0|" + uuid.NewString()}
		state, err := accounts.EnsureSecurity(ctx, key, now, identity.SecurityFreshness, func(context.Context) (identity.SecurityState, error) {
			return identity.SecurityState{Exists: true}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		session, err := accounts.CreateSession(ctx, identity.LoginSession{AccessIssuedAt: now, Profile: identity.Profile{Key: key, Name: "Local proof", Email: uuid.NewString() + "@example.test", EmailVerified: true}, SecurityRevision: state.Revision, Session: identity.Session{ID: uuid.NewString(), Key: key, Generation: 1, AccessHash: sha256.Sum256([]byte(uuid.NewString())), RefreshCiphertext: []byte("local-only"), CSRFToken: "local-only", AccessExpiresAt: now.Add(time.Hour), AbsoluteExpiresAt: now.Add(time.Hour), IdleExpiresAt: now.Add(time.Hour)}})
		if err != nil {
			t.Fatal(err)
		}
		journal := &reviewTestJournal{records: map[string]recovery.Evidence{}}
		return NewPaymentStore(pool, accounts, journal, PaymentOptions{}), session, journal
	}
	auth := func(context.Context, pgx.Tx, financialAuthorityPhase) error { return nil }
	apply := func(context.Context, pgx.Tx) (any, error) { return map[string]string{"original": "result"}, nil }
	call := func(s *PaymentStore, session identity.Session, id string) (json.RawMessage, error) {
		return s.criticalReview(ctx, id, "order_create", session, "", []string{session.Account.ID}, struct{}{}, nil, apply, auth)
	}
	for _, proof := range []bool{false, true} {
		for _, size := range []int{0, 128 << 10, (128 << 10) + 1} {
			t.Run(fmt.Sprintf("prepared result nullness proof=%t bytes=%d", proof, size), func(t *testing.T) {
				s, session, j := fixture(t)
				id := uuid.NewString()
				corrupt := bytes.Repeat([]byte{'x'}, size)
				inject, restore := financialPreparedCorruptionFixture(t, ctx, owner, id, corrupt)
				applies, writes := 0, 0
				apply := func(context.Context, pgx.Tx) (any, error) { applies++; return struct{}{}, nil }
				invoke := func() error {
					if proof {
						_, err := s.criticalReview(ctx, id, "order_create", session, "", nil, struct{}{}, nil, apply, auth)
						return err
					}
					_, err := s.critical(ctx, id, "order_create", session.Account.ID, "", struct{}{}, nil, apply)
					return err
				}
				j.write = func(e recovery.Evidence) {
					if e.OperationID == id && e.Stage == "intent" {
						writes++
						inject()
					}
				}
				if err := invoke(); !errors.Is(err, checkout.ErrRecovery) {
					t.Errorf("prepared corruption did not hold: %v", err)
				}
				var state string
				var result []byte
				if err := owner.QueryRow(ctx, "SELECT state,result_body FROM app.financial_operations WHERE id=$1", id).Scan(&state, &result); err != nil {
					t.Fatal(err)
				}
				if writes != 1 || applies != 0 || state != "prepared" || result == nil || !bytes.Equal(result, corrupt) {
					t.Errorf("corruption overwritten: writes=%d applies=%d state=%s bytes=%d", writes, applies, state, len(result))
				}
				if _, err := scanFinancial(owner.QueryRow(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE id=$1", id)); !errors.Is(err, checkout.ErrRecovery) {
					t.Errorf("direct scan accepted prepared corruption: %v", err)
				}
				if _, err := withTx(ctx, pool, func(ctx context.Context, tx pgx.Tx) (financialHistory, error) { return financialHistoryAt(ctx, tx, id) }); !errors.Is(err, checkout.ErrRecovery) {
					t.Errorf("history scan accepted prepared corruption: %v", err)
				}
				if t.Failed() {
					return
				}
				j.write = nil
				restore()
				if err := invoke(); err != nil || applies != 1 {
					t.Fatal("genuine NULL original resume", applies, err)
				}
				count := len(j.records)
				if err := invoke(); err != nil || applies != 1 || len(j.records) != count {
					t.Fatal("original replay changed result or charge", applies, err)
				}
			})
		}
	}
	t.Run("all anchors precede every authority phase", func(t *testing.T) {
		s, session, _ := fixture(t)
		student := uuid.NewString()
		exec("INSERT INTO app.accounts(id,provider_subject,role) VALUES($1,$2,'student')", student, "auth0|"+student)
		exec("INSERT INTO app.authorization_anchors(account_id) VALUES($1)", student)
		var phases []financialAuthorityPhase
		authorize := func(ctx context.Context, tx pgx.Tx, phase financialAuthorityPhase) error {
			phases = append(phases, phase)
			for _, account := range []string{student, session.Account.ID} {
				var revision int64
				err := owner.QueryRow(ctx, "SELECT revision FROM app.authorization_anchors WHERE account_id=$1 FOR UPDATE NOWAIT", account).Scan(&revision)
				var pe *pgconn.PgError
				if !errors.As(err, &pe) || pe.Code != "55P03" {
					t.Fatalf("anchor not locked before phase %d: %v", phase, err)
				}
			}
			return nil
		}
		id := uuid.NewString()
		for i := 0; i < 2; i++ {
			if _, err := s.criticalReview(ctx, id, "order_create", session, "", []string{student, session.Account.ID}, struct{}{}, nil, apply, authorize); err != nil {
				t.Fatal(err)
			}
		}
		if !slices.Equal(phases, []financialAuthorityPhase{financialReserve, financialApply, financialFinal, financialReplay}) {
			t.Fatal("authority phases", phases)
		}
	})
	t.Run("confirmed replay authorizes and verifies", func(t *testing.T) {
		s, session, j := fixture(t)
		id := uuid.NewString()
		want, err := call(s, session, id)
		if err != nil {
			t.Fatal(err)
		}
		got, err := call(s, session, id)
		if err != nil || string(want) != string(got) {
			t.Fatal("original replay", err)
		}
		delete(j.records, id+"applied")
		if _, err = call(s, session, id); !errors.Is(err, checkout.ErrRecovery) {
			t.Fatal("missing receipt replay", err)
		}
		h, err := s.history(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range h.Records {
			j.records[e.OperationID+e.Stage] = e
		}
		exec("UPDATE app.accounts SET blocked=true WHERE id=$1", session.Account.ID)
		if _, err = call(s, session, id); err == nil {
			t.Fatal("blocked confirmed replay")
		}
	})
	for _, stage := range []string{"intent", "applied"} {
		t.Run("revocation during "+stage, func(t *testing.T) {
			s, session, j := fixture(t)
			id := uuid.NewString()
			j.write = func(e recovery.Evidence) {
				if e.Stage == stage {
					exec("UPDATE app.accounts SET blocked=true WHERE id=$1", session.Account.ID)
				}
			}
			if _, err := call(s, session, id); err == nil {
				t.Fatal("revocation ignored")
			}
			var state string
			if err := pool.QueryRow(ctx, "SELECT state FROM app.financial_operations WHERE id=$1", id).Scan(&state); err != nil {
				t.Fatal(err)
			}
			if stage == "intent" && state != "prepared" {
				t.Fatal("effect applied after revoke", state)
			}
			j.write = nil
			exec("UPDATE app.accounts SET blocked=false WHERE id=$1", session.Account.ID)
			if _, err := call(s, session, id); err != nil {
				t.Fatal("original operation resume", err)
			}
		})
	}
	t.Run("history bytes changed without guard revision", func(t *testing.T) {
		s, session, j := fixture(t)
		id := uuid.NewString()
		if _, err := call(s, session, id); err != nil {
			t.Fatal(err)
		}
		j.verified = func() { exec("UPDATE app.financial_operations SET actor_id=NULL WHERE id=$1", id) }
		if _, err := s.verifiedHistory(ctx); !errors.Is(err, checkout.ErrRecovery) {
			t.Fatal("changed original row accepted", err)
		}
	})
	t.Run("proof changes after wait", func(t *testing.T) {
		s, session, _ := fixture(t)
		id := uuid.NewString()
		if _, err := call(s, session, id); err != nil {
			t.Fatal(err)
		}
		proof, err := s.prepareReviewProof(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		exec("UPDATE app.financial_guard SET revision=revision+1")
		err = withTxErr(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			if _, _, err := s.lock(ctx, tx); err != nil {
				return err
			}
			return checkReviewProofCurrent(ctx, tx, proof)
		})
		if !errors.Is(err, checkout.ErrRecovery) {
			t.Fatal("stale proof accepted", err)
		}
		if err = checkReviewProofCurrent(ctx, nil, reviewProof{}); !errors.Is(err, checkout.ErrRecovery) {
			t.Fatal("zero proof accepted", err)
		}
	})
	t.Run("500 and 501 conserved", func(t *testing.T) {
		s, session, j := fixture(t)
		for i := 0; i < 499; i++ {
			id := uuid.NewString()
			intent, result := []byte(`{"epoch":1}`), []byte(`{"data":{}}`)
			exec("INSERT INTO app.financial_operations(id,kind,actor_id,epoch,request_hash,intent_body,result_body,state) VALUES($1,'order_create',$2,1,$3,$4,$5,'confirmed')", id, session.Account.ID, make([]byte, 32), intent, result)
			o := financialOperation{ID: id, Kind: "order_create", Epoch: 1, Intent: intent, Result: result}
			for _, e := range []recovery.Evidence{{OperationID: id, Kind: o.Kind, Stage: "intent", Body: intent}, {OperationID: id, Kind: o.Kind, Stage: "applied", Body: financeReceipt(o)}} {
				j.records[id+e.Stage] = e
			}
		}
		id := uuid.NewString()
		if _, err := call(s, session, id); err != nil {
			t.Fatal("500 refused", err)
		}
		if len(j.records) != 1000 {
			t.Fatal("receipt conservation", len(j.records))
		}
		j.records["unexpected"] = recovery.Evidence{OperationID: uuid.NewString(), Kind: "order_create", Stage: "intent", Body: json.RawMessage(`{"epoch":1}`)}
		if _, err := call(s, session, id); !errors.Is(err, checkout.ErrRecovery) {
			t.Fatal("1001 journal records accepted", err)
		}
		delete(j.records, "unexpected")
		if _, err := call(s, session, uuid.NewString()); !errors.Is(err, checkout.ErrRecovery) {
			t.Fatal("501 accepted", err)
		}
		if _, err := call(s, session, id); err != nil {
			t.Fatal("500 replay charged", err)
		}
		var count int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM app.financial_operations").Scan(&count); err != nil || count != 500 {
			t.Fatal(count, err)
		}
	})
	for _, when := range []string{"during verify", "after proof"} {
		for _, column := range []string{"actor_id", "target_id", "request_hash", "result_body"} {
			t.Run("security original "+column+" "+when, func(t *testing.T) {
				s, session, _ := fixture(t)
				change := func() {
					switch column {
					case "actor_id", "target_id":
						exec("UPDATE app.security_operations SET "+column+"=$1 WHERE kind='session_create'", session.Account.ID)
					case "request_hash":
						exec("UPDATE app.security_operations SET request_hash=decode(repeat('01',32),'hex') WHERE kind='session_create'")
					case "result_body":
						exec("UPDATE app.security_operations SET result_body=result_body||convert_to(' ','UTF8') WHERE kind='session_create'")
					}
				}
				if when == "during verify" {
					s.accounts.journal.(*reviewTestJournal).verified = change
					if _, err := s.prepareReviewProof(ctx, ""); err == nil {
						t.Fatal("substituted original security row accepted")
					}
				} else {
					p, err := s.prepareReviewProof(ctx, "")
					if err != nil {
						t.Fatal(err)
					}
					change()
					err = withTxErr(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
						if _, _, err := s.lock(ctx, tx); err != nil {
							return err
						}
						return checkReviewProofCurrent(ctx, tx, p)
					})
					if err == nil {
						t.Fatal("changed original security row accepted after proof")
					}
				}
			})
		}
	}
	for _, stage := range []string{"intent", "applied"} {
		for _, scope := range []string{"own", "prior"} {
			for _, column := range []string{"actor_id", "request_hash", "result_body"} {
				if scope == "own" && stage == "intent" && column == "result_body" {
					continue
				}
				t.Run("financial "+scope+" "+column+" during "+stage, func(t *testing.T) {
					s, session, j := fixture(t)
					id, victim := uuid.NewString(), ""
					if scope == "prior" {
						victim = uuid.NewString()
						if _, err := call(s, session, victim); err != nil {
							t.Fatal(err)
						}
					} else {
						victim = id
					}
					var actor string
					var hash, result []byte
					changed := false
					applies := 0
					j.write = func(e recovery.Evidence) {
						if changed || e.OperationID != id || e.Stage != stage {
							return
						}
						changed = true
						if err := owner.QueryRow(ctx, "SELECT actor_id,request_hash,result_body FROM app.financial_operations WHERE id=$1", victim).Scan(&actor, &hash, &result); err != nil {
							t.Fatal(err)
						}
						switch column {
						case "actor_id":
							exec("UPDATE app.financial_operations SET actor_id=NULL WHERE id=$1", victim)
						case "request_hash":
							exec("UPDATE app.financial_operations SET request_hash=decode(repeat('01',32),'hex') WHERE id=$1", victim)
						case "result_body":
							exec("UPDATE app.financial_operations SET result_body=result_body||convert_to(' ','UTF8') WHERE id=$1", victim)
						}
					}
					invoke := func() (json.RawMessage, error) {
						return s.criticalReview(ctx, id, "order_create", session, "", nil, struct{}{}, nil, func(context.Context, pgx.Tx) (any, error) {
							applies++
							return map[string]string{"original": "result"}, nil
						}, auth)
					}
					if _, err := invoke(); err == nil {
						t.Fatal("metadata substitution rebased after journal write")
					}
					if !changed || stage == "intent" && applies != 0 {
						t.Fatal("changed intent reached apply", changed, applies)
					}
					j.write = nil
					exec("UPDATE app.financial_operations SET actor_id=$2,request_hash=$3,result_body=$4 WHERE id=$1", victim, actor, hash, result)
					if _, err := invoke(); err != nil {
						t.Fatal("original resume", err)
					}
					if _, err := invoke(); err != nil || applies != 1 {
						t.Fatal("replay lost original result or reapplied", applies, err)
					}
					var count int
					want := 1
					if scope == "prior" {
						want = 2
					}
					if err := owner.QueryRow(ctx, "SELECT count(*) FROM app.financial_operations").Scan(&count); err != nil || count != want {
						t.Fatal("replay charged", count, err)
					}
				})
			}
		}
	}
	t.Run("independently confirmed security addition", func(t *testing.T) {
		s, session, j := fixture(t)
		id := uuid.NewString()
		added := false
		j.write = func(e recovery.Evidence) {
			if added || e.OperationID != id || e.Stage != "intent" {
				return
			}
			added = true
			_, err := s.accounts.EnsureSecurity(ctx, identity.Key{Issuer: "https://proof.example.test/", Subject: "auth0|" + uuid.NewString()}, time.Now().UTC(), identity.SecurityFreshness, func(context.Context) (identity.SecurityState, error) {
				return identity.SecurityState{Exists: true}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		if _, err := call(s, session, id); err != nil || !added {
			t.Fatal("legitimate complete-history addition refused", added, err)
		}
	})
}
