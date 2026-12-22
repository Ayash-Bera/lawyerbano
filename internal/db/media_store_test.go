package db

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/media"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestMediaStoreInputBoundary(t *testing.T) {
	store := NewMediaStore(nil, MediaOptions{Environment: "local", StreamAccountID: "local-stream"})
	for _, id := range []string{"", "not-a-uuid", "00000000-0000-0000-0000-000000000000"} {
		work, err := store.LoadWork(context.Background(), id)
		if !errors.Is(err, media.ErrValidation) || !reflect.DeepEqual(work, media.Work{}) {
			t.Fatalf("malformed task returned work: %v", err)
		}
	}
	if work, err := store.LoadWork(nil, uuid.NewString()); !errors.Is(err, media.ErrValidation) || !reflect.DeepEqual(work, media.Work{}) {
		t.Fatalf("nil context: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if work, err := store.LoadWork(ctx, uuid.NewString()); !errors.Is(err, context.Canceled) || !reflect.DeepEqual(work, media.Work{}) {
		t.Fatalf("canceled context: %v", err)
	}
	if work, err := store.LoadWork(context.Background(), uuid.NewString()); !errors.Is(err, media.ErrUnavailable) || !reflect.DeepEqual(work, media.Work{}) {
		t.Fatalf("missing dependencies: %v", err)
	}
}

type mediaTestFixture struct {
	scheduleFixture
	media   *MediaStore
	work    media.Work
	receipt string
}

func newMediaTestFixture(t *testing.T) mediaTestFixture {
	t.Helper()
	f, class, start := eventScheduleFixture(t)
	inbox := eventInbox(t, f.liveTestFixture)
	object := eventObject(start)
	object["end_time"] = start.Add(10 * time.Minute).Format(time.RFC3339Nano)
	object["recording_files"] = []map[string]string{{"id": "synthetic-file"}}
	receipt, _, _ := eventIngest(t, f.liveTestFixture, inbox, "recording.completed", start.Add(11*time.Minute), object)
	if err := NewLiveEventService(f.store, inbox).Process(f.ctx, receipt); err != nil {
		t.Fatal("signed recording fixture", err)
	}
	proof, err := f.store.proof(f.ctx, "", "")
	if err != nil {
		t.Fatal("fixture history", err)
	}
	work, err := withTx(f.ctx, f.store.pool, func(ctx context.Context, tx pgx.Tx) (media.Work, error) {
		if err := f.store.checkProof(ctx, tx, proof); err != nil {
			return media.Work{}, err
		}
		events, err := f.store.liveEventRecords(ctx, tx, "")
		if err != nil || len(events) != 1 {
			return media.Work{}, live.ErrRecovery
		}
		r, err := f.store.liveEventSchedule(ctx, tx, events[0])
		if err != nil {
			return media.Work{}, err
		}
		now, err := scheduleClock(ctx, tx)
		if err != nil {
			return media.Work{}, err
		}
		w := media.Work{TaskID: uuid.NewString(), OperationID: uuid.NewString(), MutationOperationID: uuid.NewString(), ClassID: class, BatchID: f.batch, ClassRevision: events[0].ClassRevision, Revision: 1, Authority: r.Mutation.Work.Authority, CheckedAt: now, Stage: media.StageDiscovery}
		w.Discovery = &media.DiscoveryWork{Environment: "local", AccountID: events[0].Event.AccountID, OwnerID: events[0].Event.OwnerID, MeetingID: events[0].Event.MeetingID, OccurrenceID: events[0].Event.OccurrenceID, Window: live.RecordingWindow{From: start.Add(-time.Hour), Until: now}, LayoutPolicy: media.DefaultLayout}
		w.RequestSHA256, err = media.WorkRequestDigest(w)
		return w, err
	})
	if err != nil || media.ValidateWork(work, scheduleNow(t, f.liveTestFixture)) != nil {
		t.Fatal("discovery fixture", err)
	}
	return mediaTestFixture{f, NewMediaStore(f.store, MediaOptions{Environment: "local", StreamAccountID: "local-stream"}), work, receipt}
}

func TestDisposableMediaSchema(t *testing.T) {
	f := newLiveTestFixture(t)
	tables := []string{"media_recordings", "media_recording_parts", "media_sources", "media_source_progress", "media_readback_checkpoints", "media_assets", "media_work_requests", "media_work_claims", "media_work_results", "media_retention_batches", "media_retention_anchors", "media_publications"}
	for _, table := range tables {
		var enabled, forced, canDelete, anonymousRead bool
		err := f.owner.QueryRow(f.ctx, "SELECT c.relrowsecurity,c.relforcerowsecurity,has_table_privilege('lawyerbano_runtime',c.oid,'DELETE'),EXISTS(SELECT 1 FROM aclexplode(coalesce(c.relacl,acldefault('r',c.relowner))) a WHERE a.grantee=0 AND a.privilege_type='SELECT') FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='app' AND c.relname=$1", table).Scan(&enabled, &forced, &canDelete, &anonymousRead)
		if err != nil || !enabled || !forced || canDelete || anonymousRead {
			t.Fatalf("media schema privilege boundary %s: rls=%t forced=%t delete=%t public=%t err=%v", table, enabled, forced, canDelete, anonymousRead, err)
		}
	}
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	for _, path := range []string{"migrations/000051_media_publications.down.sql", "migrations/000025_media.down.sql", "migrations/000025_media.up.sql", "migrations/000051_media_publications.up.sql"} {
		body, err := migrations.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(f.ctx, string(body)); err != nil {
			t.Fatal("transactional media migration", path, err)
		}
	}
	var count int
	if err = tx.QueryRow(f.ctx, "SELECT count(*) FROM app.media_work_requests").Scan(&count); err != nil || count != 0 {
		t.Fatal("transactional schema recreation", count, err)
	}
	if err = tx.QueryRow(f.ctx, "SELECT count(*) FROM app.media_publications").Scan(&count); err != nil || count != 0 {
		t.Fatal("transactional publication recreation", count, err)
	}
}

func TestDisposableMediaRuntimeHistory(t *testing.T) {
	f, work := mediaTransferFixture(t, 1024)
	work = mediaClaimWork(t, f, work)
	result := mediaCompleteStep(t, f, work)
	if err := f.media.RecordResult(f.ctx, work, result); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		"UPDATE app.media_work_claims SET claimed_at=clock_timestamp() WHERE task_id=$1",
		"DELETE FROM app.media_work_claims WHERE task_id=$1",
		"UPDATE app.media_work_results SET observed_at=clock_timestamp() WHERE task_id=$1",
		"DELETE FROM app.media_work_results WHERE task_id=$1",
	} {
		_, err := f.store.pool.Exec(f.ctx, query, work.TaskID)
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Code != "42501" {
			t.Fatal("runtime history privilege", err)
		}
	}
	_, err := f.store.pool.Exec(f.ctx, "UPDATE app.media_work_requests SET claim_body=convert_to('{}','UTF8') WHERE task_id=$1", work.TaskID)
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != "P0001" {
		t.Fatal("retained candidate changed", err)
	}
	next, err := f.media.mediaPlanSuccessor(f.ctx, work.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.store.pool.Exec(f.ctx, "INSERT INTO app.media_work_results(operation_id,task_id,observed_at,body,body_sha256) VALUES($1,$2,clock_timestamp(),$3,$4)", work.OperationID, next.TaskID, []byte("{}"), hashBytes([]byte("{}")))
	if !errors.As(err, &pg) || pg.Code != "23503" {
		t.Fatal("foreign actual operation filled planned result association", err)
	}
	_, err = f.store.pool.Exec(f.ctx, "UPDATE app.media_recording_parts SET source_generation=source_generation+1 WHERE id=$1", work.Transfer.PartID)
	if !errors.As(err, &pg) || pg.Code != "23503" {
		t.Fatal("foreign source generation attached to part", err)
	}
	if got, err := f.media.LoadWork(f.ctx, next.TaskID); err != nil || got.TaskID != next.TaskID || got.Dispatched {
		t.Fatal("failed domain writes changed valid work", err)
	}
}

func TestDisposableMediaWorkPlan(t *testing.T) {
	t.Run("confirmed_plan_and_exact_replay", func(t *testing.T) {
		f := newMediaTestFixture(t)
		for range 2 {
			if err := f.media.mediaPlanWork(f.ctx, f.work, f.receipt); err != nil {
				t.Fatal("plan", err)
			}
		}
		got, err := f.media.LoadWork(f.ctx, f.work.TaskID)
		if err != nil || got.RequestSHA256 != f.work.RequestSHA256 || got.Authority != f.work.Authority || got.Dispatched || got.Reconciliation || !reflect.DeepEqual(got.Discovery, f.work.Discovery) {
			t.Fatalf("bound plan: %v", err)
		}
		var requests, operations int
		if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.media_work_requests WHERE task_id=$1", f.work.TaskID).Scan(&requests); err != nil {
			t.Fatal(err)
		}
		if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_operations WHERE id=$1", f.work.OperationID).Scan(&operations); err != nil || requests != 1 || operations != 1 {
			t.Fatal("plan duplicated", requests, operations, err)
		}
	})
	t.Run("changed_original_body_conflicts", func(t *testing.T) {
		f := newMediaTestFixture(t)
		if err := f.media.mediaPlanWork(f.ctx, f.work, f.receipt); err != nil {
			t.Fatal(err)
		}
		changed := f.work
		discovery := *changed.Discovery
		discovery.LayoutPolicy = "speaker_view"
		changed.Discovery = &discovery
		changed.RequestSHA256, _ = media.WorkRequestDigest(changed)
		if err := f.media.mediaPlanWork(f.ctx, changed, f.receipt); !errors.Is(err, media.ErrConflict) {
			t.Fatal("changed original accepted", err)
		}
	})
	t.Run("missing_independent_event_receipt", func(t *testing.T) {
		f := newMediaTestFixture(t)
		f.journal.mu.Lock()
		delete(f.journal.records, liveEventKey(f.receipt)+"applied")
		f.journal.mu.Unlock()
		if err := f.media.mediaPlanWork(f.ctx, f.work, f.receipt); !errors.Is(err, media.ErrRecovery) {
			t.Fatal("unverified event planned", err)
		}
	})
	t.Run("historical_owner_login_not_required", func(t *testing.T) {
		f := newMediaTestFixture(t)
		if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET access_expires_at=clock_timestamp()-interval '1 second'"); err != nil {
			t.Fatal(err)
		}
		if err := f.media.mediaPlanWork(f.ctx, f.work, f.receipt); err != nil {
			t.Fatal("historical preservation requires login", err)
		}
		if _, err := f.media.LoadWork(f.ctx, f.work.TaskID); err != nil {
			t.Fatal("historical work unavailable", err)
		}
	})
	for _, stage := range []string{"intent", "applied"} {
		t.Run("pending_"+stage, func(t *testing.T) {
			f := newMediaTestFixture(t)
			f.journal.fail = stage
			if err := f.media.mediaPlanWork(f.ctx, f.work, f.receipt); !errors.Is(err, media.ErrPending) {
				t.Fatal("unconfirmed plan", err)
			}
			if got, err := f.media.LoadWork(f.ctx, f.work.TaskID); !errors.Is(err, media.ErrRecovery) || !reflect.DeepEqual(got, media.Work{}) {
				t.Fatal("pending plan released work", err)
			}
			f.journal.fail = ""
			if err := f.media.mediaPlanWork(f.ctx, f.work, f.receipt); err != nil {
				t.Fatal("same plan recovery", err)
			}
			got, err := f.media.LoadWork(f.ctx, f.work.TaskID)
			if err != nil || got.RequestSHA256 != f.work.RequestSHA256 || got.Dispatched {
				t.Fatal("recovered immutable plan", err)
			}
		})
	}
	for _, drift := range []bool{false, true} {
		name := "unchanged"
		if drift {
			name = "finance_revision_changed"
		}
		t.Run("independent_verification_"+name, func(t *testing.T) {
			f := newMediaTestFixture(t)
			journal := f.store.payments.journal.(*liveTestJournal)
			entered, release := make(chan struct{}), make(chan struct{})
			var enterOnce, releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			defer unblock()
			journal.verify = func() { enterOnce.Do(func() { close(entered); <-release }) }
			ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- f.media.mediaPlanWork(ctx, f.work, f.receipt) }()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("verification was not reached")
			}
			tx, err := f.owner.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			for _, sql := range []string{"SET LOCAL lock_timeout='1s'", "SELECT singleton FROM app.security_guard WHERE singleton FOR UPDATE", "SELECT app.lock_recovery_epoch()", "SELECT app.lock_live_guard()", "SELECT revision FROM app.financial_guard WHERE singleton FOR UPDATE"} {
				if _, err = tx.Exec(ctx, sql); err != nil {
					t.Fatal("external verification retained a guard", err)
				}
			}
			if drift {
				if _, err = tx.Exec(ctx, "UPDATE app.financial_guard SET revision=revision+1 WHERE singleton"); err != nil {
					t.Fatal(err)
				}
			}
			if err = tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			unblock()
			err = <-done
			if drift && !errors.Is(err, media.ErrRecovery) || !drift && err != nil {
				t.Fatal("guarded stamp comparison", err)
			}
		})
	}
}
