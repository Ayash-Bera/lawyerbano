package db_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
)

func exportFixture(t *testing.T) financeFixture {
	t.Helper()
	f := newFinanceFixture(t)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=false"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET role='super_admin' WHERE id=$1", f.session.Account.ID); err != nil {
		t.Fatal(err)
	}
	return f
}

func exportGrant(t *testing.T, f financeFixture, actor identity.Session, scope finance.ExportScope, end *time.Time) string {
	t.Helper()
	var revision uint64
	if err := f.owner.QueryRow(f.ctx, "SELECT revision FROM app.authorization_anchors WHERE account_id=$1", actor.Account.ID).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	_, err := f.accounts.Change(f.ctx, f.session, models.SecurityChange{OperationID: id, TargetID: actor.Account.ID, Kind: "grant", ExpectedRevision: revision, Reason: "Local export permission", Action: "payments.export", Scope: models.Scope{Kind: scope.Kind, ID: scope.ID}, ExpiresAt: end})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func revokeExportGrant(t *testing.T, f financeFixture, actor identity.Session, id string) {
	t.Helper()
	var revision uint64
	if err := f.owner.QueryRow(f.ctx, "SELECT revision FROM app.authorization_anchors WHERE account_id=$1", actor.Account.ID).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	_, err := f.accounts.Change(f.ctx, f.session, models.SecurityChange{OperationID: uuid.NewString(), TargetID: actor.Account.ID, Kind: "revoke", GrantID: id, ExpectedRevision: revision, Reason: "Local export revocation"})
	if err != nil {
		t.Fatal(err)
	}
}

func TestDisposableExportConcurrentReservation(t *testing.T) {
	f := exportFixture(t)
	id := uuid.NewString()
	in := exportRequest()
	entered, release := make(chan struct{}), make(chan struct{})
	var once, unblock sync.Once
	defer unblock.Do(func() { close(release) })
	f.journal.hook = func(e recovery.Evidence) {
		if e.OperationID == id && e.Stage == "intent" {
			once.Do(func() {
				close(entered)
				select {
				case <-release:
				case <-f.ctx.Done():
				}
			})
		}
	}
	done := make(chan error, 1)
	go func() { _, err := f.store.CreateExport(f.ctx, f.session, id, in); done <- err }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("intent not reached")
	}
	other := uuid.NewString()
	if _, err := f.store.CreateExport(f.ctx, f.session, other, in); !errors.Is(err, checkout.ErrConflict) {
		t.Fatal("cross-key dispatch", err)
	}
	var n int
	if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.financial_operations WHERE id=$1", other).Scan(&n); err != nil || n != 0 {
		t.Fatal("competing receipt", n, err)
	}
	unblock.Do(func() { close(release) })
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestDisposableExportGrantScopesAndForeignReads(t *testing.T) {
	f := exportFixture(t)
	admin := f.actor(t, "admin")
	instructor := f.actor(t, "instructor")
	student := f.actor(t, "student")
	in := exportRequest()
	for _, actor := range []identity.Session{admin, instructor, student} {
		if _, err := f.store.CreateExport(f.ctx, actor, uuid.NewString(), in); !errors.Is(err, identity.ErrForbidden) {
			t.Fatal("implicit export permission", err)
		}
	}
	var course string
	if err := f.pool.QueryRow(f.ctx, "SELECT course_id FROM app.batches WHERE id=$1", f.request.BatchID).Scan(&course); err != nil {
		t.Fatal(err)
	}
	exportGrant(t, f, instructor, finance.ExportScope{Kind: "course", ID: course}, nil)
	if _, err := f.store.CreateExport(f.ctx, instructor, uuid.NewString(), in); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("instructor platform", err)
	}
	in.Scope = finance.ExportScope{Kind: "batch", ID: f.request.BatchID}
	id := uuid.NewString()
	if _, err := f.store.CreateExport(f.ctx, instructor, id, in); err != nil {
		t.Fatal("course ancestry", err)
	}
	if _, err := f.store.Export(f.ctx, admin, id); !errors.Is(err, checkout.ErrNotFound) {
		t.Fatal("foreign metadata", err)
	}
	if _, err := f.store.ExportArtifact(f.ctx, f.session, id); !errors.Is(err, checkout.ErrNotFound) {
		t.Fatal("super admin foreign artifact", err)
	}
	page, err := f.store.Exports(f.ctx, admin, 100, "")
	if err != nil || page.Exports == nil || len(page.Exports) != 0 {
		t.Fatal(page, err)
	}
	for _, limit := range []int{0, 101} {
		if _, err := f.store.Exports(f.ctx, instructor, limit, ""); !errors.Is(err, checkout.ErrValidation) {
			t.Fatal(err)
		}
	}
	if _, err := f.store.Exports(f.ctx, instructor, 1, "not-a-cursor"); !errors.Is(err, checkout.ErrValidation) {
		t.Fatal(err)
	}
}

func TestDisposableExportAuthorityAtWorkResultAndArtifact(t *testing.T) {
	for _, stage := range []string{"work", "result", "artifact"} {
		t.Run(stage, func(t *testing.T) {
			f := exportFixture(t)
			actor := f.actor(t, "admin")
			in := exportRequest()
			grant := exportGrant(t, f, actor, in.Scope, nil)
			id := uuid.NewString()
			if _, err := f.store.CreateExport(f.ctx, actor, id, in); err != nil {
				t.Fatal(err)
			}
			if stage != "work" {
				if _, err := f.store.LoadExportWork(f.ctx, id); err != nil {
					t.Fatal(err)
				}
			}
			if stage == "artifact" {
				if err := f.store.RecordExportResult(f.ctx, id, id, exportResult(id)); err != nil {
					t.Fatal(err)
				}
			}
			revokeExportGrant(t, f, actor, grant)
			var err error
			switch stage {
			case "work":
				_, err = f.store.LoadExportWork(f.ctx, id)
			case "result":
				err = f.store.RecordExportResult(f.ctx, id, id, exportResult(id))
			case "artifact":
				_, err = f.store.ExportArtifact(f.ctx, actor, id)
			}
			if !errors.Is(err, identity.ErrForbidden) {
				t.Fatal("revocation not honored", err)
			}
			v, err := f.store.Export(f.ctx, actor, id)
			if err != nil || v.AllowedActions.Download {
				t.Fatal("owned metadata lost or release allowed", v, err)
			}
			attempt, err := f.store.CurrentExportAttempt(f.ctx, actor, in)
			if err != nil || attempt.Attempt == nil || attempt.Attempt.OperationID != id || attempt.AllowedActions.CreateNew {
				t.Fatal(attempt, err)
			}
			if stage != "artifact" {
				if err := f.store.RecordExportResult(f.ctx, id, id, finance.ExportResult{ErrorCode: "permission_changed"}); err != nil {
					t.Fatal("safe held result", err)
				}
				v, err = f.store.Export(f.ctx, actor, id)
				if err != nil || v.Status != "held" || v.RowCount != nil {
					t.Fatal(v, err)
				}
			}
		})
	}
}

func TestDisposableExportGrantExpiryAcrossIntentWait(t *testing.T) {
	f := exportFixture(t)
	actor := f.actor(t, "admin")
	in := exportRequest()
	end := time.Now().UTC().Add(2 * time.Second)
	exportGrant(t, f, actor, in.Scope, &end)
	id := uuid.NewString()
	var once sync.Once
	f.journal.hook = func(e recovery.Evidence) {
		if e.OperationID == id && e.Stage == "intent" {
			once.Do(func() {
				timer := time.NewTimer(time.Until(end.Add(20 * time.Millisecond)))
				defer timer.Stop()
				select {
				case <-timer.C:
				case <-f.ctx.Done():
				}
			})
		}
	}
	if _, err := f.store.CreateExport(f.ctx, actor, id, in); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("expired grant crossed intent wait", err)
	}
	var n int
	if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.finance_exports WHERE id=$1", id).Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

func TestDisposableExportBackgroundIdentity(t *testing.T) {
	for _, change := range []string{"browser_expiry", "role", "blocked", "stale_security"} {
		t.Run(change, func(t *testing.T) {
			f := exportFixture(t)
			id := uuid.NewString()
			if _, err := f.store.CreateExport(f.ctx, f.session, id, exportRequest()); err != nil {
				t.Fatal(err)
			}
			var err error
			switch change {
			case "browser_expiry":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET access_expires_at=clock_timestamp()-interval '1 second' WHERE id=$1", f.session.ID)
			case "role":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.accounts SET role='admin' WHERE id=$1", f.session.Account.ID)
			case "blocked":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", f.session.Account.ID)
			case "stale_security":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.identity_security SET checked_at=clock_timestamp()-interval '5 minutes' WHERE issuer=$1 AND subject=$2", f.session.Key.Issuer, f.session.Key.Subject)
			}
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.store.LoadExportWork(f.ctx, id)
			if change == "browser_expiry" {
				if err != nil {
					t.Fatal("browser lifetime revoked persisted job", err)
				}
			} else if err == nil {
				t.Fatal("changed background authority accepted")
			}
		})
	}
}

func TestDisposableExportAppliedReceiptAndReplay(t *testing.T) {
	f := exportFixture(t)
	id := uuid.NewString()
	in := exportRequest()
	f.journal.failStage = "applied"
	if _, err := f.store.CreateExport(f.ctx, f.session, id, in); !errors.Is(err, checkout.ErrPending) {
		t.Fatal(err)
	}
	if _, err := f.store.Export(f.ctx, f.session, id); !errors.Is(err, checkout.ErrNotFound) {
		t.Fatal("unconfirmed request visible", err)
	}
	if _, err := f.store.LoadExportWork(f.ctx, id); !errors.Is(err, checkout.ErrRecovery) {
		t.Fatal("unconfirmed generation", err)
	}
	f.journal.failStage = ""
	if err := f.store.ReconcileFinancial(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.journal.failStage = "applied"
	result := exportResult(id)
	if err := f.store.RecordExportResult(f.ctx, id, id, result); !errors.Is(err, checkout.ErrPending) {
		t.Fatal(err)
	}
	v, err := f.store.Export(f.ctx, f.session, id)
	if err != nil || v.Status != "held" || v.AllowedActions.Download || v.RowCount != nil {
		t.Fatal(v, err)
	}
	var recorded, expires time.Time
	if err := f.pool.QueryRow(f.ctx, "SELECT recorded_at,expires_at FROM app.finance_export_results WHERE export_id=$1", id).Scan(&recorded, &expires); err != nil || expires.Sub(recorded) != 15*time.Minute {
		t.Fatal(recorded, expires, err)
	}
	f.journal.failStage = ""
	if err := f.store.RecordExportResult(f.ctx, id, id, result); err != nil {
		t.Fatal(err)
	}
	v, err = f.store.Export(f.ctx, f.session, id)
	if err != nil || v.ExpiresAt == nil || !v.ExpiresAt.Equal(expires) || !v.AllowedActions.Download {
		t.Fatal(v, err)
	}
	var body []byte
	if err := f.pool.QueryRow(f.ctx, "SELECT result_body FROM app.financial_operations WHERE id=$1", *v.LastOperationID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	var receipt struct {
		Data struct {
			Result  finance.ExportResult `json:"result"`
			Request struct {
				ActorID string                `json:"actor_id"`
				Request finance.ExportRequest `json:"request"`
			} `json:"request"`
			AuditID string `json:"audit_id"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &receipt) != nil || receipt.Data.Result.Artifact == nil || *receipt.Data.Result.Artifact != *result.Artifact || receipt.Data.Request.ActorID != f.session.Account.ID || receipt.Data.Request.Request != in || receipt.Data.AuditID == "" {
		t.Fatal("receipt binding", string(body))
	}
}

func TestDisposableExportFailedAllowsNewExplicitRequest(t *testing.T) {
	f := exportFixture(t)
	id := uuid.NewString()
	in := exportRequest()
	if _, err := f.store.CreateExport(f.ctx, f.session, id, in); err != nil {
		t.Fatal(err)
	}
	if err := f.store.RecordExportResult(f.ctx, id, id, finance.ExportResult{ErrorCode: "source_unavailable"}); err != nil {
		t.Fatal(err)
	}
	current, err := f.store.CurrentExportAttempt(f.ctx, f.session, in)
	if err != nil || !current.AllowedActions.CreateNew || current.Attempt.OperationID != id {
		t.Fatal(current, err)
	}
	next := uuid.NewString()
	if _, err := f.store.CreateExport(f.ctx, f.session, next, in); err != nil {
		t.Fatal(err)
	}
	if replay, err := f.store.CreateExport(f.ctx, f.session, id, in); err != nil || replay.OperationID != id || replay.Status != "confirmed" {
		t.Fatal("old request replay lost its saved result", replay, err)
	}
	if err := f.store.RecordExportResult(f.ctx, id, id, exportResult(id)); !errors.Is(err, checkout.ErrConflict) {
		t.Fatal("stale result", err)
	}
	page, err := f.store.Exports(f.ctx, f.session, 1, "")
	if err != nil || len(page.Exports) != 1 || page.NextCursor == nil {
		t.Fatal(page, err)
	}
	last, err := f.store.Exports(f.ctx, f.session, 1, *page.NextCursor)
	if err != nil || len(last.Exports) != 1 || last.NextCursor != nil || last.Exports[0].ID == page.Exports[0].ID {
		t.Fatal(last, err)
	}
}

func TestDisposableExportImmutablePrivileges(t *testing.T) {
	f := exportFixture(t)
	id := uuid.NewString()
	if _, err := f.store.CreateExport(f.ctx, f.session, id, exportRequest()); err != nil {
		t.Fatal(err)
	}
	if err := f.store.RecordExportResult(f.ctx, id, id, exportResult(id)); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"finance_exports", "finance_export_current_requests", "finance_export_results"} {
		var rls bool
		if err := f.owner.QueryRow(f.ctx, "SELECT relrowsecurity FROM pg_class WHERE oid=$1::regclass", "app."+table).Scan(&rls); err != nil || !rls {
			t.Fatal(table, rls, err)
		}
		if _, err := f.pool.Exec(f.ctx, "DELETE FROM app."+table); err == nil {
			t.Fatal("runtime delete", table)
		}
	}
	for _, query := range []string{"UPDATE app.finance_exports SET dataset='refunds' WHERE id=$1", "UPDATE app.finance_exports SET password_reset_baseline='changed' WHERE id=$1", "UPDATE app.finance_export_results SET sha256=repeat('b',64) WHERE export_id=$1"} {
		if _, err := f.pool.Exec(f.ctx, query, id); err == nil {
			t.Fatal("runtime mutation", query)
		}
		if _, err := f.owner.Exec(f.ctx, query, id); err == nil {
			t.Fatal("immutable trigger", query)
		}
	}
	if _, err := f.pool.Exec(f.ctx, "UPDATE app.finance_exports SET status='queued' WHERE id=$1", id); err == nil {
		t.Fatal("terminal state rewrite")
	}
}

func TestDisposableExportCanceledContext(t *testing.T) {
	f := exportFixture(t)
	ctx, cancel := context.WithCancel(f.ctx)
	cancel()
	if _, err := f.store.CreateExport(ctx, f.session, uuid.NewString(), exportRequest()); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	var n int
	if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.finance_exports").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

func TestDisposableExportGrantExpiresDuringGuardWait(t *testing.T) {
	for _, stage := range []string{"work", "artifact"} {
		t.Run(stage, func(t *testing.T) {
			f := exportFixture(t)
			actor := f.actor(t, "admin")
			in := exportRequest()
			end := time.Now().UTC().Add(2 * time.Second)
			exportGrant(t, f, actor, in.Scope, &end)
			id := uuid.NewString()
			if _, err := f.store.CreateExport(f.ctx, actor, id, in); err != nil {
				t.Fatal(err)
			}
			if stage == "artifact" {
				if err := f.store.RecordExportResult(f.ctx, id, id, exportResult(id)); err != nil {
					t.Fatal(err)
				}
			}
			tx, err := f.owner.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			if _, err := tx.Exec(f.ctx, "SELECT singleton FROM app.security_guard WHERE singleton FOR UPDATE"); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				var err error
				if stage == "work" {
					_, err = f.store.LoadExportWork(f.ctx, id)
				} else {
					_, err = f.store.ExportArtifact(f.ctx, actor, id)
				}
				done <- err
			}()
			timer := time.NewTimer(time.Until(end.Add(20 * time.Millisecond)))
			defer timer.Stop()
			select {
			case err := <-done:
				t.Fatal("did not wait on guard", err)
			case <-timer.C:
			}
			if err := tx.Commit(f.ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-done; !errors.Is(err, identity.ErrForbidden) {
				t.Fatal("expired grant accepted after wait", err)
			}
		})
	}
}

func TestDisposableExportResultExpiryDuringIntentAndFreshClock(t *testing.T) {
	for _, expire := range []bool{false, true} {
		t.Run(map[bool]string{false: "result_clock", true: "grant_expiry"}[expire], func(t *testing.T) {
			f := exportFixture(t)
			actor := f.actor(t, "admin")
			in := exportRequest()
			end := time.Now().UTC().Add(2 * time.Second)
			var grantEnd *time.Time
			if expire {
				grantEnd = &end
			}
			exportGrant(t, f, actor, in.Scope, grantEnd)
			id := uuid.NewString()
			if _, err := f.store.CreateExport(f.ctx, actor, id, in); err != nil {
				t.Fatal(err)
			}
			var once sync.Once
			var afterWait time.Time
			f.journal.hook = func(e recovery.Evidence) {
				if e.Kind == "export_result" && e.Stage == "intent" {
					once.Do(func() {
						timer := time.NewTimer(time.Until(end.Add(20 * time.Millisecond)))
						defer timer.Stop()
						select {
						case <-timer.C:
						case <-f.ctx.Done():
						}
						if err := f.pool.QueryRow(f.ctx, "SELECT clock_timestamp()").Scan(&afterWait); err != nil {
							t.Error(err)
						}
					})
				}
			}
			err := f.store.RecordExportResult(f.ctx, id, id, exportResult(id))
			if expire {
				if !errors.Is(err, identity.ErrForbidden) {
					t.Fatal("expired result authority", err)
				}
				v, err := f.store.Export(f.ctx, actor, id)
				if err != nil || v.Status != "held" || v.AllowedActions.Download {
					t.Fatal(v, err)
				}
				current, err := f.store.CurrentExportAttempt(f.ctx, actor, in)
				if err != nil || current.AllowedActions.CreateNew {
					t.Fatal("expired authority allowed replacement", current, err)
				}
				if _, err := f.store.CreateExport(f.ctx, actor, uuid.NewString(), in); !errors.Is(err, identity.ErrForbidden) {
					t.Fatal("expired authority replaced request", err)
				}
				exportGrant(t, f, actor, in.Scope, nil)
				current, err = f.store.CurrentExportAttempt(f.ctx, actor, in)
				if err != nil || current.Attempt == nil || current.Attempt.OperationID != id || !current.AllowedActions.CreateNew {
					t.Fatal("restored authority cannot replace rejected result", current, err)
				}
				next := uuid.NewString()
				if _, err := f.store.CreateExport(f.ctx, actor, next, in); err != nil {
					t.Fatal("explicit replacement", err)
				}
				if err := f.store.RecordExportResult(f.ctx, id, id, exportResult(id)); !errors.Is(err, checkout.ErrConflict) {
					t.Fatal("rejected result resumed", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var recorded, expires time.Time
			if err := f.pool.QueryRow(f.ctx, "SELECT recorded_at,expires_at FROM app.finance_export_results WHERE export_id=$1", id).Scan(&recorded, &expires); err != nil || recorded.Before(afterWait) || expires.Sub(recorded) != 15*time.Minute {
				t.Fatal("stale result clock", recorded, afterWait, expires, err)
			}
		})
	}
}

func TestDisposableExportGrantRevokedDuringRequestIntent(t *testing.T) {
	f := exportFixture(t)
	actor := f.actor(t, "admin")
	in := exportRequest()
	grant := exportGrant(t, f, actor, in.Scope, nil)
	id := uuid.NewString()
	var once sync.Once
	f.journal.hook = func(e recovery.Evidence) {
		if e.OperationID == id && e.Stage == "intent" {
			once.Do(func() { revokeExportGrant(t, f, actor, grant) })
		}
	}
	if _, err := f.store.CreateExport(f.ctx, actor, id, in); err == nil {
		t.Fatal("revocation during intent accepted")
	}
	var count int
	if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.finance_exports WHERE id=$1", id).Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
}

func TestDisposableExportResultGrantExpiresDuringWrite(t *testing.T) {
	f := exportFixture(t)
	actor := f.actor(t, "admin")
	in := exportRequest()
	end := time.Now().UTC().Add(2 * time.Second)
	exportGrant(t, f, actor, in.Scope, &end)
	id := uuid.NewString()
	if _, err := f.store.CreateExport(f.ctx, actor, id, in); err != nil {
		t.Fatal(err)
	}
	_, err := f.owner.Exec(f.ctx, `CREATE FUNCTION app.export_test_delay() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_sleep(2.1); RETURN NEW; END $$; CREATE TRIGGER export_test_delay BEFORE INSERT ON app.finance_export_results FOR EACH ROW EXECUTE FUNCTION app.export_test_delay()`)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := f.owner.Exec(ctx, `DROP TRIGGER export_test_delay ON app.finance_export_results; DROP FUNCTION app.export_test_delay()`); err != nil {
			t.Error(err)
		}
	})
	if err := f.store.RecordExportResult(f.ctx, id, id, exportResult(id)); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("expired grant committed after write", err)
	}
	var n int
	if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.finance_export_results WHERE export_id=$1", id).Scan(&n); err != nil || n != 0 {
		t.Fatal("partial result survived rollback", n, err)
	}
}

func TestDisposableExportInheritedDeliveryFence(t *testing.T) {
	f := exportFixture(t)
	id := uuid.NewString()
	if _, err := f.store.CreateExport(f.ctx, f.session, id, exportRequest()); err != nil {
		t.Fatal(err)
	}
	event := payments.VerifiedWebhook{AccountID: "acc_test", Type: "payment.captured", BodySHA256: sha256.Sum256([]byte("local export fence"))}
	if _, err := f.store.Intake(f.ctx, "evt_export_fence", event); err != nil {
		t.Fatal(err)
	}
	queue := db.NewStore(f.pool, nil)
	msg, err := queue.Next(f.ctx)
	if err != nil || msg == nil {
		t.Fatal(msg, err)
	}
	ctx, err := f.store.BeginPaymentDelivery(f.ctx, *msg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET vt=clock_timestamp()-interval '1 second' WHERE msg_id=$1", msg.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.LoadExportWork(ctx, id); !errors.Is(err, db.ErrStaleAttempt) {
		t.Fatal("stale work delivery", err)
	}
	if err := f.store.RecordExportResult(ctx, id, id, exportResult(id)); !errors.Is(err, db.ErrStaleAttempt) {
		t.Fatal("stale result delivery", err)
	}
	var n int
	if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.finance_export_results WHERE export_id=$1", id).Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

func TestDisposableExportCurrentAttemptAfterReauthentication(t *testing.T) {
	f := exportFixture(t)
	id := uuid.NewString()
	in := exportRequest()
	f.journal.failStage = "intent"
	if _, err := f.store.CreateExport(f.ctx, f.session, id, in); !errors.Is(err, checkout.ErrPending) {
		t.Fatal(err)
	}
	f.journal.failStage = ""
	var email, name string
	var revision uint64
	if err := f.owner.QueryRow(f.ctx, "SELECT a.email,a.name,s.revision FROM app.accounts a JOIN app.identity_security s ON (s.issuer,s.subject)=(a.provider_issuer,a.provider_subject) WHERE a.id=$1", f.session.Account.ID).Scan(&email, &name, &revision); err != nil {
		t.Fatal(err)
	}
	session := f.session
	session.ID = uuid.NewString()
	session.AccessHash = sha256.Sum256([]byte(uuid.NewString()))
	again, err := f.accounts.CreateSession(f.ctx, identity.LoginSession{AccessIssuedAt: time.Now().UTC(), Profile: identity.Profile{Key: session.Key, Email: email, Name: name, EmailVerified: true}, SecurityRevision: revision, Session: session})
	if err != nil {
		t.Fatal(err)
	}
	reloaded := db.NewPaymentStore(f.pool, f.accounts, f.journal, db.PaymentOptions{MerchantContext: "acc_test:test", KeyID: "rzp_test_local", MaximumPaise: 1000000})
	current, err := reloaded.CurrentExportAttempt(f.ctx, again, in)
	if err != nil || current.Attempt == nil || current.Attempt.OperationID != id || current.AllowedActions.CreateNew {
		t.Fatal(current, err)
	}
	if _, err := reloaded.CreateExport(f.ctx, again, uuid.NewString(), in); !errors.Is(err, checkout.ErrConflict) {
		t.Fatal("new session bypassed reservation", err)
	}
	if _, err := reloaded.CreateExport(f.ctx, again, id, in); err != nil {
		t.Fatal("same key recovery after reauthentication", err)
	}
}

func TestDisposableExportRejectsForeignLastOperation(t *testing.T) {
	f := exportFixture(t)
	first, second := uuid.NewString(), uuid.NewString()
	in := exportRequest()
	if _, err := f.store.CreateExport(f.ctx, f.session, first, in); err != nil {
		t.Fatal(err)
	}
	in.Dataset = "refunds"
	if _, err := f.store.CreateExport(f.ctx, f.session, second, in); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.finance_exports SET last_operation_id=$2 WHERE id=$1", first, second); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Export(f.ctx, f.session, first); err == nil {
		t.Fatal("foreign operation association accepted")
	}
}

func TestDisposableExportMigrationRoundTrip(t *testing.T) {
	f := exportFixture(t)
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	for _, path := range []string{"migrations/000016_finance_exports.down.sql", "migrations/000016_finance_exports.up.sql"} {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(f.ctx, string(body)); err != nil {
			t.Fatal(path, err)
		}
	}
	var private bool
	if err := tx.QueryRow(f.ctx, `SELECT relrowsecurity AND NOT has_table_privilege('lawyerbano_app','app.finance_exports','DELETE') FROM pg_class WHERE oid='app.finance_exports'::regclass`).Scan(&private); err != nil || !private {
		t.Fatal(private, err)
	}
}

func exportRequest() finance.ExportRequest {
	return finance.ExportRequest{Dataset: "payments", Scope: finance.ExportScope{Kind: "platform"}, From: "2026-01-01", To: "2026-01-02"}
}

func exportResult(id string) finance.ExportResult {
	return finance.ExportResult{Artifact: &finance.ExportArtifact{ObjectKey: "finance/exports/" + id + ".csv", SHA256: strings.Repeat("a", 64), Size: 24, RowCount: 0}}
}

func TestDisposableExportLifecycle(t *testing.T) {
	f := exportFixture(t)
	in, id := exportRequest(), uuid.NewString()
	scopes, err := f.store.ExportScopes(f.ctx, f.session)
	if err != nil || len(scopes.Scopes) != 1 || scopes.Scopes[0].Kind != "platform" || scopes.MaxRows != 10000 {
		t.Fatal(scopes, err)
	}
	op, err := f.store.CreateExport(f.ctx, f.session, id, in)
	if err != nil || op.Status != "confirmed" || op.ResourceID == nil || *op.ResourceID != id {
		t.Fatal(op, err)
	}
	current, err := f.store.CurrentExportAttempt(f.ctx, f.session, in)
	if err != nil || current.Attempt == nil || current.Attempt.OperationID != id || current.AllowedActions.CreateNew {
		t.Fatal(current, err)
	}
	if _, err := f.store.CreateExport(f.ctx, f.session, uuid.NewString(), in); !errors.Is(err, checkout.ErrConflict) {
		t.Fatal("duplicate tuple", err)
	}
	pending, err := f.store.PendingExports(f.ctx, 10)
	if err != nil || len(pending) != 1 || pending[0] != id {
		t.Fatal(pending, err)
	}
	work, err := f.store.LoadExportWork(f.ctx, id)
	if err != nil || work.OperationID != id || work.ActorID != f.session.Account.ID || work.Request != in || work.To.Sub(work.From) != 24*time.Hour {
		t.Fatal(work, err)
	}
	result := exportResult(id)
	if err := f.store.RecordExportResult(f.ctx, id, id, result); err != nil {
		t.Fatal(err)
	}
	v, err := f.store.Export(f.ctx, f.session, id)
	if err != nil || v.Status != "ready" || !v.AllowedActions.Download || v.RowCount == nil || *v.RowCount != 0 || v.ExpiresAt == nil || v.LastOperationID == nil || *v.LastOperationID == id {
		t.Fatal(v, err)
	}
	expires, last := *v.ExpiresAt, *v.LastOperationID
	if err := f.store.RecordExportResult(f.ctx, id, id, result); err != nil {
		t.Fatal("replay", err)
	}
	v, err = f.store.Export(f.ctx, f.session, id)
	if err != nil || !expires.Equal(*v.ExpiresAt) || last != *v.LastOperationID {
		t.Fatal("replay changed immutable result", v, err)
	}
	a, err := f.store.ExportArtifact(f.ctx, f.session, id)
	if err != nil || a != *result.Artifact {
		t.Fatal(a, err)
	}
	result.Artifact.SHA256 = strings.Repeat("b", 64)
	if err := f.store.RecordExportResult(f.ctx, id, id, result); !errors.Is(err, checkout.ErrConflict) {
		t.Fatal("artifact changed", err)
	}
	if err := f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal(err)
	}
}

func TestDisposableExportIntentFailureAndAbort(t *testing.T) {
	f := exportFixture(t)
	in, id := exportRequest(), uuid.NewString()
	f.journal.failStage = "intent"
	op, err := f.store.CreateExport(f.ctx, f.session, id, in)
	if !errors.Is(err, checkout.ErrPending) || op.Status != "pending" {
		t.Fatal(op, err)
	}
	var count int
	if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.finance_exports").Scan(&count); err != nil || count != 0 {
		t.Fatal("visible job before intent", count, err)
	}
	if _, err := f.store.CreateExport(f.ctx, f.session, uuid.NewString(), in); !errors.Is(err, checkout.ErrConflict) {
		t.Fatal(err)
	}
	current, err := f.store.CurrentExportAttempt(f.ctx, f.session, in)
	if err != nil || current.Attempt == nil || current.Attempt.OperationID != id || current.AllowedActions.CreateNew {
		t.Fatal(current, err)
	}
	f.journal.failStage = ""
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.financial_operations SET created_at=clock_timestamp()-interval '3 minutes' WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	if err := f.store.ReconcileFinancial(f.ctx); err != nil {
		t.Fatal(err)
	}
	current, err = f.store.CurrentExportAttempt(f.ctx, f.session, in)
	if err != nil || current.Attempt == nil || current.Attempt.Status != "rejected" || !current.AllowedActions.CreateNew {
		t.Fatal(current, err)
	}
	if _, err := f.store.CreateExport(f.ctx, f.session, uuid.NewString(), in); err != nil {
		t.Fatal(err)
	}
}

func TestDisposableExportResultAbortAllowsExplicitReplacement(t *testing.T) {
	f := exportFixture(t)
	in, id := exportRequest(), uuid.NewString()
	if _, err := f.store.CreateExport(f.ctx, f.session, id, in); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.LoadExportWork(f.ctx, id); err != nil {
		t.Fatal(err)
	}
	f.journal.failStage = "intent"
	if err := f.store.RecordExportResult(f.ctx, id, id, exportResult(id)); !errors.Is(err, checkout.ErrPending) {
		t.Fatal(err)
	}
	var resultID string
	if err := f.pool.QueryRow(f.ctx, "SELECT last_operation_id FROM app.finance_exports WHERE id=$1", id).Scan(&resultID); err != nil || resultID == id {
		t.Fatal(resultID, err)
	}
	for _, state := range []string{"prepared", "applied"} {
		if state == "applied" {
			if _, err := f.owner.Exec(f.ctx, "UPDATE app.financial_operations SET created_at=clock_timestamp()-interval '3 minutes' WHERE id=$1", resultID); err != nil {
				t.Fatal(err)
			}
			f.journal.failStage = "applied"
			if err := f.store.ReconcileFinancial(f.ctx); err == nil {
				t.Fatal("missing applied receipt accepted")
			}
		}
		var got string
		if err := f.pool.QueryRow(f.ctx, "SELECT state FROM app.financial_operations WHERE id=$1", resultID).Scan(&got); err != nil || got != state {
			t.Fatal(got, err)
		}
		current, err := f.store.CurrentExportAttempt(f.ctx, f.session, in)
		if err != nil || current.Attempt == nil || current.Attempt.OperationID != id || current.AllowedActions.CreateNew {
			t.Fatal("unresolved result released tuple", state, current, err)
		}
		if _, err := f.store.CreateExport(f.ctx, f.session, uuid.NewString(), in); !errors.Is(err, checkout.ErrConflict) {
			t.Fatal("unresolved result replacement", state, err)
		}
	}
	f.journal.failStage = ""
	if err := f.store.ReconcileFinancial(f.ctx); err != nil {
		t.Fatal(err)
	}
	reloaded := db.NewPaymentStore(f.pool, f.accounts, f.journal, db.PaymentOptions{MerchantContext: "acc_test:test", KeyID: "rzp_test_local", MaximumPaise: 1000000})
	current, err := reloaded.CurrentExportAttempt(f.ctx, f.session, in)
	if err != nil || current.Attempt == nil || current.Attempt.OperationID != id || !current.AllowedActions.CreateNew {
		t.Fatal("confirmed result abort still blocks tuple", current, err)
	}
	var before []byte
	if err := f.pool.QueryRow(f.ctx, "SELECT result_body FROM app.financial_operations WHERE id=$1 AND state='confirmed'", resultID).Scan(&before); err != nil || !strings.Contains(string(before), "operation_aborted") {
		t.Fatal(string(before), err)
	}
	if err := reloaded.RecordExportResult(f.ctx, id, id, exportResult(id)); err == nil {
		t.Fatal("aborted result resumed")
	}
	next := uuid.NewString()
	if _, err := reloaded.CreateExport(f.ctx, f.session, next, in); err != nil {
		t.Fatal("explicit replacement", err)
	}
	if _, err := reloaded.LoadExportWork(f.ctx, id); err == nil {
		t.Fatal("rejected work revived")
	}
	if err := reloaded.RecordExportResult(f.ctx, id, id, finance.ExportResult{ErrorCode: "canceled"}); !errors.Is(err, checkout.ErrConflict) {
		t.Fatal("rejected result replaced", err)
	}
	pending, err := reloaded.PendingExports(f.ctx, 10)
	if err != nil || len(pending) != 1 || pending[0] != next {
		t.Fatal("unexpected generation", pending, err)
	}
	v, err := reloaded.Export(f.ctx, f.session, id)
	if err != nil || v.Status != "held" || v.ExpiresAt != nil || v.LastOperationID == nil || *v.LastOperationID != resultID || v.AllowedActions.Download {
		t.Fatal("rejected metadata changed", v, err)
	}
	var after []byte
	var count int
	if err := f.pool.QueryRow(f.ctx, "SELECT result_body FROM app.financial_operations WHERE id=$1", resultID).Scan(&after); err != nil || string(before) != string(after) {
		t.Fatal("abort receipt changed", err)
	}
	if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.finance_export_results WHERE export_id=$1", id).Scan(&count); err != nil || count != 0 {
		t.Fatal("rejected result produced artifact", count, err)
	}
	if err := reloaded.CheckHistory(f.ctx); err != nil {
		t.Fatal(err)
	}
}

func TestDisposableExportReplayRequiresFinancialEvidence(t *testing.T) {
	for _, mode := range []string{"prepared_request", "prepared_result", "applied_result", "confirmed_request", "confirmed_result"} {
		t.Run(mode, func(t *testing.T) {
			f := exportFixture(t)
			in, id := exportRequest(), uuid.NewString()
			other, otherIn := uuid.NewString(), in
			otherIn.Dataset = "refunds"
			if _, err := f.store.CreateExport(f.ctx, f.session, other, otherIn); err != nil {
				t.Fatal(err)
			}
			if mode == "prepared_request" {
				f.journal.failStage = "intent"
			}
			_, err := f.store.CreateExport(f.ctx, f.session, id, in)
			if mode == "prepared_request" {
				if !errors.Is(err, checkout.ErrPending) {
					t.Fatal(err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if strings.HasSuffix(mode, "result") {
				if mode == "prepared_result" {
					f.journal.failStage = "intent"
				} else if mode == "applied_result" {
					f.journal.failStage = "applied"
				}
				err = f.store.RecordExportResult(f.ctx, id, id, exportResult(id))
				if mode == "confirmed_result" {
					if err != nil {
						t.Fatal(err)
					}
				} else if !errors.Is(err, checkout.ErrPending) {
					t.Fatal(err)
				}
			}
			f.journal.failStage = ""
			missing := other
			if mode == "prepared_result" || mode == "applied_result" {
				missing = id
			}
			f.journal.mu.Lock()
			receipt := f.journal.records[missing+"applied"]
			delete(f.journal.records, missing+"applied")
			f.journal.mu.Unlock()
			replay := func() error {
				if strings.HasSuffix(mode, "result") {
					return f.store.RecordExportResult(f.ctx, id, id, exportResult(id))
				}
				_, err := f.store.CreateExport(f.ctx, f.session, id, in)
				return err
			}
			var before string
			if err := f.pool.QueryRow(f.ctx, `SELECT coalesce(jsonb_agg(to_jsonb(o) ORDER BY id),'[]'::jsonb)::text FROM app.financial_operations o`).Scan(&before); err != nil {
				t.Fatal(err)
			}
			if err := replay(); !errors.Is(err, checkout.ErrRecovery) {
				t.Fatal("missing financial evidence allowed replay", err)
			}
			var after string
			if err := f.pool.QueryRow(f.ctx, `SELECT coalesce(jsonb_agg(to_jsonb(o) ORDER BY id),'[]'::jsonb)::text FROM app.financial_operations o`).Scan(&after); err != nil || after != before {
				t.Fatal("unverified replay advanced operation", err)
			}
			if mode == "prepared_result" {
				var status string
				var count int
				if err := f.pool.QueryRow(f.ctx, "SELECT status,(SELECT count(*) FROM app.finance_export_results WHERE export_id=$1) FROM app.finance_exports WHERE id=$1", id).Scan(&status, &count); err != nil || status != "queued" || count != 0 {
					t.Fatal("unverified result advanced export", status, count, err)
				}
			}
			f.journal.mu.Lock()
			f.journal.records[missing+"applied"] = receipt
			f.journal.mu.Unlock()
			if err := replay(); err != nil {
				t.Fatal("healthy replay did not converge", err)
			}
			if err := f.store.CheckHistory(f.ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDisposableExportSecurityRefresh(t *testing.T) {
	for _, stage := range []string{"work", "result", "artifact"} {
		for _, change := range []string{"unchanged", "blocked", "missing", "password_reset", "provider_issuer", "provider_subject"} {
			t.Run(stage+"/"+change, func(t *testing.T) {
				f := exportFixture(t)
				id := uuid.NewString()
				if _, err := f.store.CreateExport(f.ctx, f.session, id, exportRequest()); err != nil {
					t.Fatal(err)
				}
				if stage != "work" {
					if _, err := f.store.LoadExportWork(f.ctx, id); err != nil {
						t.Fatal(err)
					}
				}
				if stage == "artifact" {
					if err := f.store.RecordExportResult(f.ctx, id, id, exportResult(id)); err != nil {
						t.Fatal(err)
					}
				}
				state := identity.SecurityState{Exists: true}
				switch change {
				case "blocked":
					state.Blocked = true
				case "missing":
					state.Exists = false
				case "password_reset":
					state.PasswordReset = "new-reset"
				}
				key := f.session.Key
				if change == "provider_issuer" {
					key.Issuer = "https://changed.example.test/"
				} else if change == "provider_subject" {
					key.Subject = "auth0|" + uuid.NewString()
				}
				snapshot, err := f.accounts.EnsureSecurity(f.ctx, key, time.Now().UTC(), 0, func(context.Context) (identity.SecurityState, error) { return state, nil })
				if err != nil || snapshot.Revision < 1 || key == f.session.Key && snapshot.Revision < 2 {
					t.Fatal("confirmed security refresh", snapshot, err)
				}
				if key != f.session.Key {
					if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET provider_issuer=$2,provider_subject=$3 WHERE id=$1", f.session.Account.ID, key.Issuer, key.Subject); err != nil {
						t.Fatal(err)
					}
				}
				switch stage {
				case "work":
					_, err = f.store.LoadExportWork(f.ctx, id)
				case "result":
					err = f.store.RecordExportResult(f.ctx, id, id, exportResult(id))
				case "artifact":
					_, err = f.store.ExportArtifact(f.ctx, f.session, id)
				}
				if change == "unchanged" && err != nil {
					t.Fatal("identical security refresh revoked export", err)
				}
				if change != "unchanged" && err == nil {
					t.Fatal("security invalidation accepted")
				}
			})
		}
	}
}

func TestDisposableExportCurrentPointerBinding(t *testing.T) {
	for _, change := range []string{"wrong_tuple", "foreign_actor"} {
		t.Run(change, func(t *testing.T) {
			f := exportFixture(t)
			in, id := exportRequest(), uuid.NewString()
			if _, err := f.store.CreateExport(f.ctx, f.session, id, in); err != nil {
				t.Fatal(err)
			}
			otherActor, otherIn := f.session, in
			if change == "wrong_tuple" {
				otherIn.Dataset = "refunds"
			} else {
				otherActor = f.actor(t, "admin")
				exportGrant(t, f, otherActor, in.Scope, nil)
			}
			stale := uuid.NewString()
			if _, err := f.store.CreateExport(f.ctx, otherActor, stale, otherIn); err != nil {
				t.Fatal(err)
			}
			if err := f.store.RecordExportResult(f.ctx, stale, stale, finance.ExportResult{ErrorCode: "source_unavailable"}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.CreateExport(f.ctx, otherActor, uuid.NewString(), otherIn); err != nil {
				t.Fatal(err)
			}
			if _, err := f.owner.Exec(f.ctx, "UPDATE app.finance_export_current_requests SET operation_id=$2 WHERE operation_id=$1", id, stale); err != nil {
				t.Fatal(err)
			}
			if err := f.store.CheckHistory(f.ctx); err != nil {
				t.Fatal("fixture changed immutable evidence", err)
			}
			current, err := f.store.CurrentExportAttempt(f.ctx, f.session, in)
			if !errors.Is(err, checkout.ErrRecovery) || current.AllowedActions.CreateNew {
				t.Fatal("contradictory pointer trusted", current, err)
			}
			next := uuid.NewString()
			if _, err := f.store.CreateExport(f.ctx, f.session, next, in); !errors.Is(err, checkout.ErrRecovery) {
				t.Fatal("contradictory pointer permitted reservation", err)
			}
			var count int
			if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.financial_operations WHERE id=$1", next).Scan(&count); err != nil || count != 0 {
				t.Fatal("successor receipt created", count, err)
			}
		})
	}
}

func TestDisposableExportEvidenceLostDuringIntent(t *testing.T) {
	for _, kind := range []string{"request", "result"} {
		t.Run(kind, func(t *testing.T) {
			f := exportFixture(t)
			in, id := exportRequest(), uuid.NewString()
			predecessor, otherIn := uuid.NewString(), in
			otherIn.Dataset = "refunds"
			if _, err := f.store.CreateExport(f.ctx, f.session, predecessor, otherIn); err != nil {
				t.Fatal(err)
			}
			if kind == "result" {
				if _, err := f.store.CreateExport(f.ctx, f.session, id, in); err != nil {
					t.Fatal(err)
				}
			}
			var once sync.Once
			var receipt string
			f.journal.hook = func(e recovery.Evidence) {
				if e.Kind == "export_"+kind && e.Stage == "intent" {
					once.Do(func() {
						f.journal.mu.Lock()
						defer f.journal.mu.Unlock()
						receipt = f.journal.records[predecessor+"applied"]
						delete(f.journal.records, predecessor+"applied")
					})
				}
			}
			run := func() error {
				if kind == "result" {
					return f.store.RecordExportResult(f.ctx, id, id, exportResult(id))
				}
				_, err := f.store.CreateExport(f.ctx, f.session, id, in)
				return err
			}
			if err := run(); !errors.Is(err, checkout.ErrPending) {
				t.Fatal("lost predecessor allowed apply", err)
			}
			var count int
			query := "SELECT count(*) FROM app.finance_exports WHERE id=$1"
			if kind == "result" {
				query = "SELECT count(*) FROM app.finance_export_results WHERE export_id=$1"
			}
			if err := f.pool.QueryRow(f.ctx, query, id).Scan(&count); err != nil || count != 0 {
				t.Fatal("domain row applied without evidence", count, err)
			}
			f.journal.mu.Lock()
			f.journal.records[predecessor+"applied"] = receipt
			f.journal.mu.Unlock()
			if err := run(); err != nil {
				t.Fatal("healthy pending recovery", err)
			}
		})
	}
}

type exportVerifyJournal struct {
	recovery.EvidenceJournal
	afterVerify func([]recovery.Evidence)
}

func (j exportVerifyJournal) Verify(ctx context.Context, epoch int64, records []recovery.Evidence) error {
	if err := j.EvidenceJournal.Verify(ctx, epoch, records); err != nil {
		return err
	}
	j.afterVerify(records)
	return nil
}

func TestDisposableExportProofStampAfterVerify(t *testing.T) {
	for _, change := range []string{"epoch", "revision", "operation_state"} {
		t.Run(change, func(t *testing.T) {
			f := exportFixture(t)
			id := uuid.NewString()
			if _, err := f.store.CreateExport(f.ctx, f.session, id, exportRequest()); err != nil {
				t.Fatal(err)
			}
			var once sync.Once
			changed := false
			journal := exportVerifyJournal{EvidenceJournal: f.journal, afterVerify: func(records []recovery.Evidence) {
				for _, r := range records {
					if r.Kind == "export_result" && r.Stage == "intent" {
						once.Do(func() {
							query := "UPDATE app.financial_guard SET revision=revision+1"
							if change == "epoch" {
								query = "UPDATE app.recovery_barrier SET epoch=epoch+1"
								_, err := f.owner.Exec(f.ctx, query)
								if err != nil {
									t.Fatal(err)
								}
							} else if change == "operation_state" {
								_, err := f.owner.Exec(f.ctx, `UPDATE app.financial_operations SET state='applied',result_body=$2 WHERE id=$1`, r.OperationID, []byte(`{"error":"operation_aborted"}`))
								if err != nil {
									t.Fatal(err)
								}
							} else if _, err := f.owner.Exec(f.ctx, query); err != nil {
								t.Fatal(err)
							}
							changed = true
						})
					}
				}
			}}
			store := db.NewPaymentStore(f.pool, f.accounts, journal, db.PaymentOptions{MerchantContext: "acc_test:test", KeyID: "rzp_test_local", MaximumPaise: 1000000})
			if err := store.RecordExportResult(f.ctx, id, id, exportResult(id)); !errors.Is(err, checkout.ErrPending) || !changed {
				t.Fatal("changed proof allowed application", changed, err)
			}
			var count int
			if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.finance_export_results WHERE export_id=$1", id).Scan(&count); err != nil || count != 0 {
				t.Fatal("stale proof created result", count, err)
			}
		})
	}
}
