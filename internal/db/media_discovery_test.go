package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/media"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type discoveryFactory interface {
	EnqueueRecordingDiscovery(context.Context, int) error
	PrepareRecordingDiscovery(context.Context, string) error
}

func TestRecordingDiscoveryFactoryRequired(t *testing.T) {
	if _, ok := any(NewMediaStore(nil, MediaOptions{})).(discoveryFactory); !ok {
		t.Fatal("production media store cannot schedule and prepare confirmed recording discovery")
	}
}

func TestDisposableRecordingDiscoveryAtomicIntent(t *testing.T) {
	f := newDiscoveryFixture(t)
	factory, ok := any(f.media).(discoveryFactory)
	if !ok {
		t.Fatal("production discovery factory missing")
	}
	for range 2 {
		if err := factory.EnqueueRecordingDiscovery(f.ctx, 10); err != nil {
			t.Fatal("enqueue confirmed recording", err)
		}
	}
	var requests, schedules int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.media_discovery_requests").Scan(&requests); err != nil {
		t.Fatal(err)
	}
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_job_schedules WHERE kind='live_media_prepare' AND operation_key=$1", f.class).Scan(&schedules); err != nil || requests != 1 || schedules != 1 {
		t.Fatal("duplicate discovery intent", requests, schedules, err)
	}
	if err := factory.PrepareRecordingDiscovery(f.ctx, f.class); err == nil {
		t.Fatal("planning accepted without an original current delivery")
	}
}

func TestDisposableRecordingDiscoveryWorker(t *testing.T) {
	f := newDiscoveryFixture(t)
	if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err != nil {
		t.Fatal(err)
	}
	d := f.retained(t, 1)
	ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	defer cancel()
	worker := jobs.Worker{Queue: f.queue(), PollInterval: time.Millisecond, Handle: func(parent context.Context, msg jobs.Message) error {
		bounded, stop := context.WithTimeout(parent, 20*time.Second)
		defer stop()
		delivery, err := f.store.BeginLiveDelivery(bounded, msg)
		if err != nil {
			return err
		}
		switch msg.Kind {
		case "live_webhook":
			err = NewLiveEventService(f.store, f.inbox).Process(delivery, msg.OperationKey)
		case "live_media_prepare":
			err = f.media.PrepareRecordingDiscovery(delivery, msg.OperationKey)
		default:
			err = jobs.ErrInvalidContract
		}
		if err != nil {
			return err
		}
		return f.store.CompleteLiveDelivery(delivery)
	}}
	done := make(chan error, 1)
	go func() { done <- worker.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		var archived bool
		err := f.owner.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pgmq.a_lawyerbano_jobs a JOIN app.live_job_schedules s ON s.message_id=a.msg_id WHERE s.kind='live_media_prepare' AND s.operation_key=$1 AND s.generation=1)`, f.class).Scan(&archived)
		if err != nil {
			t.Fatal("worker archive", err)
		}
		if archived {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("worker did not archive confirmed discovery", ctx.Err())
		case <-tick.C:
		}
	}
	work, err := f.media.LoadWork(f.ctx, d.Request.Work.TaskID)
	if err != nil || !bytes.Equal(scheduleJSON(work), d.Request.Raw) || work.Stage != media.StageDiscovery || work.Dispatched {
		t.Fatal("worker archived without original confirmed work", err)
	}
	var failures int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.job_failures").Scan(&failures); err != nil || failures != 0 {
		t.Fatal("worker failed deliveries", failures, err)
	}
}

type discoveryFixture struct {
	scheduleFixture
	media          *MediaStore
	inbox          *LiveInbox
	class, receipt string
	start          time.Time
}

func newDiscoveryFixture(t *testing.T) discoveryFixture {
	return newDiscoveryFixtureAfter(t, nil)
}

func newDiscoveryFixtureAfter(t *testing.T, after func(scheduleFixture, string), files ...string) discoveryFixture {
	t.Helper()
	f, class, start := eventScheduleFixtureAfter(t, after)
	if _, err := f.owner.Exec(f.ctx, "TRUNCATE pgmq.q_lawyerbano_jobs,pgmq.a_lawyerbano_jobs,app.live_job_schedules,app.live_delivery_attempts"); err != nil {
		t.Fatal(err)
	}
	d := discoveryFixture{scheduleFixture: f, media: NewMediaStore(f.store, MediaOptions{Environment: "test", StreamAccountID: "fixture-stream", DiscoveryPlanning: true}), inbox: eventInbox(t, f.liveTestFixture), class: class, start: start}
	if len(files) == 0 {
		files = []string{"file-b", "file-a"}
	}
	d.receipt = d.recording(t, files, "initial")
	return d
}

func (f discoveryFixture) recording(t *testing.T, files []string, variant string) string {
	t.Helper()
	object := eventObject(f.start)
	object["end_time"] = f.start.Add(10 * time.Minute).Format(time.RFC3339Nano)
	object["topic"] = variant
	manifest := []map[string]string{}
	for _, id := range files {
		manifest = append(manifest, map[string]string{"id": id})
	}
	object["recording_files"] = manifest
	id, _, _ := eventIngest(t, f.liveTestFixture, f.inbox, "recording.completed", f.start.Add(11*time.Minute), object)
	if err := NewLiveEventService(f.store, f.inbox).Process(f.ctx, id); err != nil {
		t.Fatal("verified application", err)
	}
	return id
}

func (f discoveryFixture) queue() *LiveQueue {
	return NewMediaDiscoveryQueue(NewStore(f.store.pool, nil), f.store, true, false, false, true)
}

func (f discoveryFixture) next(t *testing.T) (jobs.Message, context.Context) {
	t.Helper()
	for range 20 {
		msg, err := f.queue().Next(f.ctx)
		if err != nil || msg == nil {
			t.Fatal("released queue", msg, err)
		}
		ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
		t.Cleanup(cancel)
		delivery, err := f.store.BeginLiveDelivery(ctx, *msg)
		if err != nil {
			t.Fatal("claim original delivery", err)
		}
		if msg.Kind == "live_media_prepare" {
			return *msg, delivery
		}
		if msg.Kind != "live_webhook" {
			t.Fatal("unexpected queue kind", msg.Kind)
		}
		if err = NewLiveEventService(f.store, f.inbox).Process(delivery, msg.OperationKey); err != nil {
			t.Fatal(err)
		}
		if err = f.store.CompleteLiveDelivery(delivery); err != nil {
			t.Fatal(err)
		}
		if err = f.queue().Archive(f.ctx, *msg); err != nil {
			t.Fatal(err)
		}
		cancel()
	}
	t.Fatal("discovery delivery absent")
	return jobs.Message{}, nil
}

func (f discoveryFixture) retained(t *testing.T, generation int) discoveryRequest {
	t.Helper()
	var task string
	if err := f.owner.QueryRow(f.ctx, "SELECT task_id FROM app.media_discovery_requests WHERE class_id=$1 AND generation=$2", f.class, generation).Scan(&task); err != nil {
		t.Fatal(err)
	}
	d, err := withTx(f.ctx, f.store.pool, func(ctx context.Context, tx pgx.Tx) (discoveryRequest, error) {
		return discoveryRequestAt(ctx, tx, task)
	})
	if err != nil {
		t.Fatal("retained immutable request", err)
	}
	return d
}

func TestDisposableRecordingDiscoveryConfirmedReplay(t *testing.T) {
	f := newDiscoveryFixture(t)
	if err := f.media.EnqueueRecordingDiscovery(f.ctx, 1); err != nil {
		t.Fatal(err)
	}
	d := f.retained(t, 1)
	if d.Event.Event.ReceiptID != f.receipt || d.Request.Work.CheckedAt != f.start.Add(11*time.Minute) || d.Semantic.Files[0] != "file-a" || d.Semantic.Files[1] != "file-b" {
		t.Fatal("original event facts changed")
	}
	from := time.Date(f.start.Year(), f.start.Month(), f.start.Day(), 0, 0, 0, 0, time.UTC)
	if d.Request.Work.Discovery.Window.From != from || d.Request.Work.Discovery.Window.Until != from.AddDate(0, 0, 1) {
		t.Fatal("window not original UTC day")
	}
	msg, delivery := f.next(t)
	if err := f.store.CompleteLiveDelivery(delivery); err == nil {
		t.Fatal("unplanned job completed")
	}
	if err := f.queue().Archive(f.ctx, msg); err == nil {
		t.Fatal("unplanned job archived")
	}
	for range 2 {
		if err := f.media.PrepareRecordingDiscovery(delivery, f.class); err != nil {
			t.Fatal("production factory", err)
		}
		got, err := f.media.LoadWork(f.ctx, d.Request.Work.TaskID)
		if err != nil || !bytes.Equal(scheduleJSON(got), d.Request.Raw) || got.Stage != media.StageDiscovery || got.Dispatched {
			t.Fatal("confirmed original work", err)
		}
	}
	if err := f.store.CompleteLiveDelivery(delivery); err != nil {
		t.Fatal(err)
	}
	if err := f.queue().Archive(f.ctx, msg); err != nil {
		t.Fatal(err)
	}
	if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err != nil {
		t.Fatal(err)
	}
	if msg, err := f.queue().Next(f.ctx); err != nil || msg != nil {
		t.Fatal("archived plan recreated", msg, err)
	}
	var effects int
	if err := f.owner.QueryRow(f.ctx, `SELECT (SELECT count(*) FROM app.media_work_claims)+(SELECT count(*) FROM app.media_work_results)+(SELECT count(*) FROM app.media_recordings)+(SELECT count(*) FROM app.media_sources)+(SELECT count(*) FROM app.media_assets)`).Scan(&effects); err != nil || effects != 0 {
		t.Fatal("planning expanded media effects", effects, err)
	}
	changed := NewMediaStore(f.store, MediaOptions{Environment: "other", StreamAccountID: "changed", DiscoveryPlanning: true})
	if _, err := changed.LoadWork(f.ctx, d.Request.Work.TaskID); err == nil {
		t.Fatal("configuration drift rebuilt work")
	}
	if got := f.retained(t, 1); !bytes.Equal(got.Request.Raw, d.Request.Raw) || got.ID != d.ID {
		t.Fatal("replay changed bytes")
	}
}

func TestDisposableRecordingDiscoveryAliasesAndGenerations(t *testing.T) {
	f := newDiscoveryFixture(t)
	if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err != nil {
		t.Fatal(err)
	}
	original := f.retained(t, 1)
	f.recording(t, []string{"file-a", "file-b"}, "reordered")
	f.recording(t, []string{"file-b", "file-a"}, "changed-unselected-body")
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- f.media.EnqueueRecordingDiscovery(f.ctx, 10) }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil && !errors.Is(err, media.ErrRecovery) {
			t.Fatal("concurrent projection", err)
		}
	}
	if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err != nil {
		t.Fatal("retry proof race", err)
	}
	var requests, aliases, schedules int
	if err := f.owner.QueryRow(f.ctx, "SELECT (SELECT count(*) FROM app.media_discovery_requests),(SELECT count(*) FROM app.media_discovery_receipts),(SELECT count(*) FROM app.live_job_schedules WHERE kind='live_media_prepare')").Scan(&requests, &aliases, &schedules); err != nil || requests != 1 || aliases != 3 || schedules != 1 {
		t.Fatal("semantic duplicates split", requests, aliases, schedules, err)
	}
	f.recording(t, []string{"file-c", "file-a", "file-b"}, "added-file")
	if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err != nil {
		t.Fatal(err)
	}
	next := f.retained(t, 2)
	if next.ID == original.ID || next.Request.Work.TaskID == original.Request.Work.TaskID || !bytes.Equal(f.retained(t, 1).Request.Raw, original.Request.Raw) {
		t.Fatal("new manifest overwrote original")
	}
	for range 2 {
		msg, delivery := f.next(t)
		if err := f.media.PrepareRecordingDiscovery(delivery, f.class); err != nil {
			t.Fatal(err)
		}
		if err := f.store.CompleteLiveDelivery(delivery); err != nil {
			t.Fatal(err)
		}
		if err := f.queue().Archive(f.ctx, msg); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDisposableRecordingDiscoveryJournalRecovery(t *testing.T) {
	for _, stage := range []string{"intent", "applied"} {
		t.Run(stage, func(t *testing.T) {
			f := newDiscoveryFixture(t)
			if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err != nil {
				t.Fatal(err)
			}
			d := f.retained(t, 1)
			msg, delivery := f.next(t)
			f.journal.fail = stage
			if err := f.media.PrepareRecordingDiscovery(delivery, f.class); !errors.Is(err, media.ErrPending) {
				t.Fatal("lost journal confirmation", err)
			}
			if _, err := f.media.LoadWork(f.ctx, d.Request.Work.TaskID); err == nil {
				t.Fatal("pending plan consumable")
			}
			if err := f.store.CompleteLiveDelivery(delivery); err == nil {
				t.Fatal("pending plan completed")
			}
			if err := f.queue().Archive(f.ctx, msg); err == nil {
				t.Fatal("pending plan archived")
			}
			f.journal.fail = ""
			if stage == "applied" {
				if err := f.store.ReconcileLive(f.ctx); err != nil {
					t.Fatal("applied recovery", err)
				}
			}
			if err := f.media.PrepareRecordingDiscovery(delivery, f.class); err != nil {
				t.Fatal("original retry", err)
			}
			got, err := f.media.LoadWork(f.ctx, d.Request.Work.TaskID)
			if err != nil || !bytes.Equal(scheduleJSON(got), d.Request.Raw) {
				t.Fatal("recovery replaced original", err)
			}
		})
	}
}

func TestDisposableRecordingDiscoveryLeaseAcrossJournal(t *testing.T) {
	for _, stage := range []string{"intent", "applied"} {
		t.Run(stage, func(t *testing.T) {
			f := newDiscoveryFixture(t)
			if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err != nil {
				t.Fatal(err)
			}
			d := f.retained(t, 1)
			msg, delivery := f.next(t)
			f.journal.record = func(e recovery.Evidence) {
				if e.OperationID != d.Request.Work.OperationID || e.Stage != stage {
					return
				}
				ctx, cancel := context.WithTimeout(f.ctx, time.Second)
				defer cancel()
				if _, err := f.owner.Exec(ctx, "UPDATE pgmq.q_lawyerbano_jobs SET vt=clock_timestamp()-interval '1 second',read_ct=read_ct+1 WHERE msg_id=$1", msg.ID); err != nil {
					t.Fatal("queue lock held across journal", err)
				}
			}
			if err := f.media.PrepareRecordingDiscovery(delivery, f.class); err == nil {
				t.Fatal("expired delivery confirmed")
			}
			if err := f.store.CompleteLiveDelivery(delivery); err == nil {
				t.Fatal("stale delivery completed")
			}
			if err := f.queue().Archive(f.ctx, msg); err == nil {
				t.Fatal("stale delivery archived")
			}
			var state string
			if err := f.owner.QueryRow(f.ctx, "SELECT state FROM app.live_operations WHERE id=$1", d.Request.Work.OperationID).Scan(&state); err != nil || state == "confirmed" {
				t.Fatal("stale commit", state, err)
			}
			f.journal.record = nil
			if stage == "applied" {
				if err := f.store.ReconcileLive(f.ctx); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET vt=clock_timestamp()+interval '30 seconds' WHERE msg_id=$1", msg.ID); err != nil {
					t.Fatal(err)
				}
				msg.ReadCount++
				ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
				defer cancel()
				current, err := f.store.BeginLiveDelivery(ctx, msg)
				if err != nil {
					t.Fatal(err)
				}
				if err = f.media.PrepareRecordingDiscovery(current, f.class); err != nil {
					t.Fatal("stable prepared recovery", err)
				}
			}
			got, err := f.media.LoadWork(f.ctx, d.Request.Work.TaskID)
			if err != nil || !bytes.Equal(scheduleJSON(got), d.Request.Raw) {
				t.Fatal("recovered original work", err)
			}
		})
	}
}

func TestDisposableRecordingDiscoveryProofAndFlagRefusal(t *testing.T) {
	for _, kind := range []string{"flag", "hold", "event-receipt", "security", "finance", "foreign-class"} {
		t.Run(kind, func(t *testing.T) {
			f := newDiscoveryFixture(t)
			switch kind {
			case "flag":
				f.media.options.DiscoveryPlanning = false
			case "hold":
				if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=true"); err != nil {
					t.Fatal(err)
				}
			case "event-receipt":
				delete(f.journal.records, liveEventKey(f.receipt)+"applied")
			case "security":
				f.store.accounts.journal.(*liveTestJournal).records["missing"] = "missing"
			case "finance":
				f.store.payments.journal.(*liveTestJournal).records["missing"] = "missing"
			case "foreign-class":
				if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err != nil {
					t.Fatal(err)
				}
				_, delivery := f.next(t)
				if err := f.media.PrepareRecordingDiscovery(delivery, uuid.NewString()); err == nil {
					t.Fatal("foreign class accepted")
				}
				return
			}
			if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err == nil {
				t.Fatal("missing authority accepted")
			}
			var count int
			if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.media_discovery_requests").Scan(&count); err != nil || count != 0 {
				t.Fatal("refusal wrote intent", count, err)
			}
		})
	}
}

func TestDisposableRecordingDiscoverySchemaAndRollback(t *testing.T) {
	f := newDiscoveryFixture(t)
	for _, table := range []string{"media_discovery_requests", "media_discovery_receipts"} {
		var rls, forced, update, del, public bool
		err := f.owner.QueryRow(f.ctx, `SELECT relrowsecurity,relforcerowsecurity,has_table_privilege('lawyerbano_runtime',oid,'UPDATE'),has_table_privilege('lawyerbano_runtime',oid,'DELETE'),EXISTS(SELECT 1 FROM aclexplode(coalesce(relacl,acldefault('r',relowner))) a WHERE a.grantee=0) FROM pg_class WHERE oid=('app.'||$1)::regclass`, table).Scan(&rls, &forced, &update, &del, &public)
		if err != nil || !rls || !forced || update || del || public {
			t.Fatal("discovery privileges", table, err)
		}
	}
	if _, err := f.owner.Exec(f.ctx, `CREATE FUNCTION app.reject_discovery_enqueue_test() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'fixture rollback'; END $$; CREATE TRIGGER reject_discovery_enqueue_test BEFORE INSERT ON app.live_job_schedules FOR EACH ROW EXECUTE FUNCTION app.reject_discovery_enqueue_test()`); err != nil {
		t.Fatal(err)
	}
	if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err == nil {
		t.Fatal("queue failure committed")
	}
	var requests, aliases, schedules int
	if err := f.owner.QueryRow(f.ctx, `SELECT (SELECT count(*) FROM app.media_discovery_requests),(SELECT count(*) FROM app.media_discovery_receipts),(SELECT count(*) FROM pgmq.q_lawyerbano_jobs WHERE message->>'kind'='live_media_prepare')`).Scan(&requests, &aliases, &schedules); err != nil || requests+aliases+schedules != 0 {
		t.Fatal("partial enqueue commit", requests, aliases, schedules, err)
	}
	if _, err := f.owner.Exec(f.ctx, "DROP TRIGGER reject_discovery_enqueue_test ON app.live_job_schedules; DROP FUNCTION app.reject_discovery_enqueue_test()"); err != nil {
		t.Fatal(err)
	}
	if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"UPDATE app.media_discovery_requests SET generation=generation", "DELETE FROM app.media_discovery_requests", "UPDATE app.media_discovery_receipts SET request_id=request_id", "DELETE FROM app.media_discovery_receipts"} {
		if _, err := f.store.pool.Exec(f.ctx, query); err == nil {
			t.Fatal("runtime mutated history")
		}
		if _, err := f.owner.Exec(f.ctx, query); err == nil {
			t.Fatal("immutable history changed")
		}
	}
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	for _, path := range []string{"migrations/000026_media_discovery.down.sql", "migrations/000026_media_discovery.up.sql"} {
		body, err := migrations.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(f.ctx, string(body)); err != nil {
			t.Fatal("discovery migration roundtrip", path, err)
		}
	}
}

func TestDisposableRecordingDiscoveryHeldQueueAndExhaustion(t *testing.T) {
	f := newDiscoveryFixture(t)
	if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err != nil {
		t.Fatal(err)
	}
	// Remove only already confirmed webhook deliveries from this queue fixture.
	if _, err := f.owner.Exec(f.ctx, "DELETE FROM pgmq.q_lawyerbano_jobs WHERE message->>'kind'='live_webhook'"); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := f.owner.QueryRow(f.ctx, "SELECT message_id FROM app.live_job_schedules WHERE kind='live_media_prepare'").Scan(&id); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"compatibility", "flag", "held", "missing-proof"} {
		switch mode {
		case "compatibility":
			var count int
			if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.read_live_job(true,true,true)").Scan(&count); err != nil || count != 0 {
				t.Fatal("old reader consumed discovery", err)
			}
		case "flag":
			if msg, err := NewLiveQueue(NewStore(f.store.pool, nil), f.store, true, true, true).Next(f.ctx); err != nil || msg != nil {
				t.Fatal("closed planning consumed", msg, err)
			}
		case "held":
			if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=true"); err != nil {
				t.Fatal(err)
			}
			if msg, err := f.queue().Next(f.ctx); err != nil || msg != nil {
				t.Fatal("held planning consumed", msg, err)
			}
			if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=false"); err != nil {
				t.Fatal(err)
			}
		case "missing-proof":
			f.journal.records["missing"] = "missing"
			if msg, err := f.queue().Next(f.ctx); err != nil || msg != nil {
				t.Fatal("missing-proof planning consumed", msg, err)
			}
			delete(f.journal.records, "missing")
		}
		var count int
		if err := f.owner.QueryRow(f.ctx, "SELECT read_ct FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1", id).Scan(&count); err != nil || count != 0 {
			t.Fatal("held planning spent retry", mode, count, err)
		}
	}
	for attempt := 1; attempt <= jobs.MaxDeliveries; attempt++ {
		msg, err := f.queue().Next(f.ctx)
		if err != nil || msg == nil || msg.ID != id || msg.ReadCount != attempt {
			t.Fatal("delivery budget", msg, err)
		}
		if err = f.queue().Fail(f.ctx, *msg, "handler_failed", attempt == jobs.MaxDeliveries); err != nil {
			t.Fatal(err)
		}
		if attempt < jobs.MaxDeliveries {
			if _, err = f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET vt=clock_timestamp()-interval '1 second' WHERE msg_id=$1", id); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err != nil {
		t.Fatal(err)
	}
	if msg, err := f.queue().Next(f.ctx); err != nil || msg != nil {
		t.Fatal("terminal schedule recreated", msg, err)
	}
}

func TestDisposableRecordingDiscoveryTerminalAbort(t *testing.T) {
	f := newDiscoveryFixture(t)
	if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err != nil {
		t.Fatal(err)
	}
	d := f.retained(t, 1)
	msg, delivery := f.next(t)
	f.journal.fail = "intent"
	if err := f.media.PrepareRecordingDiscovery(delivery, f.class); !errors.Is(err, media.ErrPending) {
		t.Fatal(err)
	}
	f.journal.fail = ""
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	if _, err = tx.Exec(f.ctx, "ALTER TABLE app.live_operations DISABLE TRIGGER USER"); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(f.ctx, "UPDATE app.live_operations SET created_at=clock_timestamp()-interval '3 minutes' WHERE id=$1", d.Request.Work.OperationID); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(f.ctx, "ALTER TABLE app.live_operations ENABLE TRIGGER USER"); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.store.ReconcileLive(f.ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.media.PrepareRecordingDiscovery(delivery, f.class); err == nil {
		t.Fatal("aborted plan treated as success")
	}
	if _, err := f.media.LoadWork(f.ctx, d.Request.Work.TaskID); err == nil {
		t.Fatal("aborted work consumable")
	}
	if err := f.store.CompleteLiveDelivery(delivery); err == nil {
		t.Fatal("abort completed delivery")
	}
	if err := f.queue().Archive(f.ctx, msg); err == nil {
		t.Fatal("abort archived as success")
	}
	if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err != nil {
		t.Fatal(err)
	}
	if got := f.retained(t, 1); got.ID != d.ID || !bytes.Equal(got.Request.Raw, d.Request.Raw) {
		t.Fatal("abort replaced identity")
	}
}

func TestDisposableRecordingDiscoveryHistoricalOccurrence(t *testing.T) {
	for _, kind := range []string{"reschedule", "cancel"} {
		t.Run(kind, func(t *testing.T) {
			var before func(scheduleFixture, string)
			if kind == "reschedule" {
				before = func(f scheduleFixture, class string) {
					change := f.change(f.start.Add(2 * time.Hour))
					change.Kind = "reschedule"
					change.ClassID = class
					change.ExpectedRevision = 1
					scheduleConfirm(t, f, change)
				}
			}
			f := newDiscoveryFixtureAfter(t, before)
			object := eventObject(f.start)
			object["end_time"] = f.start.Add(10 * time.Minute).Format(time.RFC3339Nano)
			id, _, _ := eventIngest(t, f.liveTestFixture, f.inbox, "meeting.ended", f.start.Add(12*time.Minute), object)
			if err := NewLiveEventService(f.store, f.inbox).Process(f.ctx, id); err != nil {
				t.Fatal(err)
			}
			if kind == "cancel" {
				change := scheduling.Change{OperationID: uuid.NewString(), Kind: kind, ClassID: f.class, ExpectedRevision: 1, Reason: "Fixture historical cancellation"}
				if _, err := f.store.ScheduleChange(f.ctx, f.session, change); err != nil {
					t.Fatal("later schedule revision", err)
				}
			}
			if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err != nil {
				t.Fatal("ended historical event denied", err)
			}
			d := f.retained(t, 1)
			if d.Request.Work.ClassRevision != 1 || d.Event.Event.ReceiptID != f.receipt {
				t.Fatal("history retargeted")
			}
			_, delivery := f.next(t)
			if err := f.media.PrepareRecordingDiscovery(delivery, f.class); err != nil {
				t.Fatal("historical plan", err)
			}
		})
	}
}

func TestDisposableRecordingDiscoveryRetainedTamper(t *testing.T) {
	for _, mode := range []string{"configuration", "alias", "schedule", "original-snapshot", "work-body", "manifest"} {
		t.Run(mode, func(t *testing.T) {
			f := newDiscoveryFixture(t)
			if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "configuration":
				f.media.options.Environment = "other"
			case "alias":
				if _, err := f.owner.Exec(f.ctx, `ALTER TABLE app.media_discovery_receipts DISABLE TRIGGER USER; UPDATE app.media_discovery_receipts SET event_body=convert_to('{}','UTF8'),event_sha256=sha256(convert_to('{}','UTF8')); ALTER TABLE app.media_discovery_receipts ENABLE TRIGGER USER`); err != nil {
					t.Fatal(err)
				}
			case "schedule":
				if _, err := f.owner.Exec(f.ctx, `ALTER TABLE app.live_job_schedules DISABLE TRIGGER USER; DELETE FROM app.live_job_schedules WHERE kind='live_media_prepare'; ALTER TABLE app.live_job_schedules ENABLE TRIGGER USER`); err != nil {
					t.Fatal(err)
				}
			case "original-snapshot":
				if _, err := f.owner.Exec(f.ctx, `ALTER TABLE app.class_revisions DISABLE TRIGGER USER; UPDATE app.class_revisions SET body=convert_to('{}','UTF8'); ALTER TABLE app.class_revisions ENABLE TRIGGER USER`); err != nil {
					t.Fatal(err)
				}
			case "work-body":
				if _, err := f.owner.Exec(f.ctx, `ALTER TABLE app.media_discovery_requests DISABLE TRIGGER USER; UPDATE app.media_discovery_requests SET body=convert_to('{}','UTF8'),body_sha256=sha256(convert_to('{}','UTF8')); ALTER TABLE app.media_discovery_requests ENABLE TRIGGER USER`); err != nil {
					t.Fatal(err)
				}
			case "manifest":
				if _, err := f.owner.Exec(f.ctx, `ALTER TABLE app.media_discovery_requests DISABLE TRIGGER USER; UPDATE app.media_discovery_requests SET file_ids=ARRAY['foreign']; ALTER TABLE app.media_discovery_requests ENABLE TRIGGER USER`); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err == nil {
				t.Fatal("retained association silently accepted", mode)
			}
		})
	}
}

func TestDisposableRecordingDiscoveryHoldDuringJournal(t *testing.T) {
	for _, stage := range []string{"intent", "applied"} {
		t.Run(stage, func(t *testing.T) {
			f := newDiscoveryFixture(t)
			if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err != nil {
				t.Fatal(err)
			}
			d := f.retained(t, 1)
			msg, delivery := f.next(t)
			f.journal.record = func(e recovery.Evidence) {
				if e.OperationID == d.Request.Work.OperationID && e.Stage == stage {
					ctx, cancel := context.WithTimeout(f.ctx, time.Second)
					defer cancel()
					if _, err := f.owner.Exec(ctx, "UPDATE app.recovery_barrier SET held=true"); err != nil {
						t.Fatal("journal wait held recovery lock", err)
					}
				}
			}
			if err := f.media.PrepareRecordingDiscovery(delivery, f.class); err == nil {
				t.Fatal("hold during journal accepted")
			}
			if err := f.store.CompleteLiveDelivery(delivery); err == nil {
				t.Fatal("held delivery completed")
			}
			if err := f.queue().Archive(f.ctx, msg); err == nil {
				t.Fatal("held delivery archived")
			}
			if _, err := f.media.LoadWork(f.ctx, d.Request.Work.TaskID); err == nil {
				t.Fatal("held work readable")
			}
			var state string
			if err := f.owner.QueryRow(f.ctx, "SELECT state FROM app.live_operations WHERE id=$1", d.Request.Work.OperationID).Scan(&state); err != nil || state == "confirmed" {
				t.Fatal("held plan confirmed", state, err)
			}
		})
	}
}

func TestDisposableRecordingDiscoveryFailureBinding(t *testing.T) {
	for _, mode := range []string{"class", "generation", "hold", "read-count", "expired"} {
		t.Run(mode, func(t *testing.T) {
			f := newDiscoveryFixture(t)
			if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err != nil {
				t.Fatal(err)
			}
			msg, _ := f.next(t)
			switch mode {
			case "class":
				msg.OperationKey = uuid.NewString()
			case "generation":
				if _, err := f.owner.Exec(f.ctx, "ALTER TABLE app.live_job_schedules DISABLE TRIGGER USER; UPDATE app.live_job_schedules SET generation=generation+1 WHERE kind='live_media_prepare'; ALTER TABLE app.live_job_schedules ENABLE TRIGGER USER"); err != nil {
					t.Fatal(err)
				}
			case "hold":
				if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=true"); err != nil {
					t.Fatal(err)
				}
			case "read-count":
				msg.ReadCount++
			case "expired":
				if _, err := f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET vt=clock_timestamp()-interval '1 second' WHERE msg_id=$1", msg.ID); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.queue().Fail(f.ctx, msg, "handler_failed", true); err == nil {
				t.Fatal("stale discovery failure archived")
			}
			var queued bool
			var failures int
			if err := f.owner.QueryRow(f.ctx, "SELECT EXISTS(SELECT 1 FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1),(SELECT count(*) FROM app.job_failures WHERE msg_id=$1)", msg.ID).Scan(&queued, &failures); err != nil || !queued || failures != 0 {
				t.Fatal("stale failure changed queue", queued, failures, err)
			}
		})
	}
}

func TestDisposableRecordingDiscoveryReserveRollback(t *testing.T) {
	f := newDiscoveryFixture(t)
	if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err != nil {
		t.Fatal(err)
	}
	d := f.retained(t, 1)
	_, delivery := f.next(t)
	if _, err := f.owner.Exec(f.ctx, `CREATE FUNCTION app.reject_discovery_reserve_test() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'fixture reserve rollback'; END $$; CREATE TRIGGER reject_discovery_reserve_test BEFORE INSERT ON app.media_work_requests FOR EACH ROW EXECUTE FUNCTION app.reject_discovery_reserve_test()`); err != nil {
		t.Fatal(err)
	}
	if err := f.media.PrepareRecordingDiscovery(delivery, f.class); err == nil {
		t.Fatal("failed reserve committed")
	}
	var work, operations, retention int
	if err := f.owner.QueryRow(f.ctx, `SELECT (SELECT count(*) FROM app.media_work_requests),(SELECT count(*) FROM app.live_operations WHERE id=$1),(SELECT count(*) FROM app.media_retention_batches)`, d.Request.Work.OperationID).Scan(&work, &operations, &retention); err != nil || work+operations+retention != 0 {
		t.Fatal("partial critical reservation", work, operations, retention, err)
	}
	if _, err := f.owner.Exec(f.ctx, "DROP TRIGGER reject_discovery_reserve_test ON app.media_work_requests; DROP FUNCTION app.reject_discovery_reserve_test()"); err != nil {
		t.Fatal(err)
	}
	if err := f.media.PrepareRecordingDiscovery(delivery, f.class); err != nil {
		t.Fatal("same request retry", err)
	}
}

func TestDisposableRecordingDiscoveryProofRevisionRace(t *testing.T) {
	for _, guard := range []string{"security_guard", "financial_guard", "live_guard"} {
		t.Run(guard, func(t *testing.T) {
			f := newDiscoveryFixture(t)
			journal := f.store.payments.journal.(*liveTestJournal)
			journal.verify = func() {
				ctx, cancel := context.WithTimeout(f.ctx, time.Second)
				defer cancel()
				query := "UPDATE app." + guard + " SET revision=revision+1 WHERE singleton"
				if guard == "security_guard" {
					query = "BEGIN; SELECT singleton FROM app.security_guard FOR UPDATE; UPDATE app.security_operations SET result_body=convert_to('{\"tampered\":true}','UTF8') WHERE id=(SELECT id FROM app.security_operations LIMIT 1); COMMIT"
				}
				if _, err := f.owner.Exec(ctx, query); err != nil {
					t.Fatal("proof wait held guard", err)
				}
			}
			if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err == nil {
				t.Fatal("proof stamp race accepted")
			}
			var count int
			if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.media_discovery_requests").Scan(&count); err != nil || count != 0 {
				t.Fatal("stale proof committed", count, err)
			}
		})
	}
}

func TestDisposableRecordingDiscoverySnapshotConstraint(t *testing.T) {
	f := newDiscoveryFixture(t)
	if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err != nil {
		t.Fatal(err)
	}
	d := f.retained(t, 1)
	var mutation scheduleMutation
	if err := json.Unmarshal(d.Snapshot, &mutation); err != nil {
		t.Fatal(err)
	}
	meaning := d.Semantic
	meaning.Layout = "speaker_view"
	bad, err := discoveryBuild(d.Event, scheduleRequest{Mutation: mutation}, meaning, d.ApplyID, d.StreamAccount, 2)
	if err != nil {
		t.Fatal(err)
	}
	bad.Snapshot = []byte("{}")
	if err = withTxErr(f.ctx, f.store.pool, func(ctx context.Context, tx pgx.Tx) error { return discoveryInsert(ctx, tx, bad) }); err == nil {
		t.Fatal("SQL accepted a foreign original snapshot")
	}
}
