package db

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/google/uuid"
)

func TestLiveEnqueueInput(t *testing.T) {
	var s *LiveStore
	for _, limit := range []int{0, 101} {
		if err := s.EnqueueLiveTasks(context.Background(), true, true, true, limit); !errors.Is(err, live.ErrValidation) {
			t.Fatal("unbounded enqueue", err)
		}
	}
	if err := s.EnqueueLiveTasks(nil, true, true, true, 1); !errors.Is(err, live.ErrValidation) {
		t.Fatal("nil context", err)
	}
}

func TestDisposableLiveEnqueueScheduling(t *testing.T) {
	f := newScheduleFixture(t)
	resetEnqueueFixture(t, f.liveTestFixture)
	f.store.payments = NewPaymentStore(f.store.pool, f.store.accounts, &liveTestJournal{records: map[string]string{}}, PaymentOptions{})
	account := scheduleAccount(t, f.liveTestFixture, "instructor")
	host, hostKey := uuid.NewString(), uuid.NewString()
	if _, err := f.store.ChangeHost(f.ctx, f.session, hostKey, host, scheduling.HostChange{AccountID: account, ProviderUserID: "new-check", Label: "New host", Enabled: true, Reason: "Synthetic enqueue fixture"}); err != nil {
		t.Fatal(err)
	}
	c := f.change(f.start)
	if _, err := f.store.ScheduleChange(f.ctx, f.session, c); err != nil {
		t.Fatal(err)
	}
	for _, flags := range [][3]bool{{false, true, true}, {true, false, true}} {
		if err := f.store.EnqueueLiveTasks(f.ctx, flags[0], flags[1], flags[2], 100); err != nil {
			t.Fatal("closed effects", err)
		}
	}
	var count int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_job_schedules").Scan(&count); err != nil || count != 0 {
		t.Fatal("closed effects enqueued", count, err)
	}
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := f.store.EnqueueLiveTasks(f.ctx, true, true, false, 100); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	for kind, key := range map[string]string{"live_host": hostKey, "live_schedule": c.OperationID} {
		var exact bool
		if err := f.owner.QueryRow(f.ctx, "SELECT count(*),coalesce(bool_and(q.message=jsonb_build_object('kind',s.kind,'operation_key',s.operation_key::text) AND s.generation=0),false) FROM app.live_job_schedules s JOIN pgmq.q_lawyerbano_jobs q ON q.msg_id=s.message_id WHERE s.kind=$1 AND s.operation_key=$2", kind, key).Scan(&count, &exact); err != nil || count != 1 || !exact {
			t.Fatal("noncanonical or duplicate enqueue", kind, count, exact, err)
		}
	}
	for _, args := range [][]any{{"arbitrary", uuid.NewString(), 0}, {"live_schedule", uuid.NewString(), 0}, {"live_schedule", c.OperationID, 1}, {"live_permit_registration", c.OperationID, 2}} {
		if _, err := f.store.pool.Exec(f.ctx, "SELECT app.enqueue_live_job($1,$2,$3)", args...); err == nil {
			t.Fatal("unbound task accepted", args[0])
		}
	}
}

func TestDisposableLiveEnqueueHistoryAndRollback(t *testing.T) {
	for _, cause := range []string{"live", "financial", "held", "changed", "queue_failure", "association_failure"} {
		t.Run(cause, func(t *testing.T) {
			f := newScheduleFixture(t)
			resetEnqueueFixture(t, f.liveTestFixture)
			j := &liveTestJournal{records: map[string]string{}}
			f.store.payments = NewPaymentStore(f.store.pool, f.store.accounts, j, PaymentOptions{})
			c := f.change(f.start)
			if _, err := f.store.ScheduleChange(f.ctx, f.session, c); err != nil {
				t.Fatal(err)
			}
			switch cause {
			case "live":
				f.journal.records["missing"] = "synthetic"
			case "financial":
				j.records["missing"] = "synthetic"
			case "held":
				if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=true"); err != nil {
					t.Fatal(err)
				}
			case "changed":
				f.journal.verify = func() {
					if _, err := f.owner.Exec(f.ctx, "UPDATE app.live_guard SET revision=revision+1"); err != nil {
						t.Error(err)
					}
				}
			case "queue_failure":
				if _, err := f.owner.Exec(f.ctx, "REVOKE EXECUTE ON FUNCTION app.enqueue_live_job(text,uuid,bigint) FROM lawyerbano_runtime"); err != nil {
					t.Fatal(err)
				}
				defer f.owner.Exec(context.Background(), "GRANT EXECUTE ON FUNCTION app.enqueue_live_job(text,uuid,bigint) TO lawyerbano_runtime")
			case "association_failure":
				if _, err := f.owner.Exec(f.ctx, `CREATE FUNCTION app.test_enqueue_reject() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'synthetic association failure'; END $$;
CREATE TRIGGER test_enqueue_reject BEFORE INSERT ON app.live_job_schedules FOR EACH ROW EXECUTE FUNCTION app.test_enqueue_reject()`); err != nil {
					t.Fatal(err)
				}
				defer f.owner.Exec(context.Background(), "DROP TRIGGER test_enqueue_reject ON app.live_job_schedules; DROP FUNCTION app.test_enqueue_reject()")
			}
			if err := f.store.EnqueueLiveTasks(f.ctx, true, true, true, 100); err == nil {
				t.Fatal("unverified enqueue")
			}
			var count int
			if err := f.owner.QueryRow(f.ctx, "SELECT (SELECT count(*) FROM app.live_job_schedules)+(SELECT count(*) FROM pgmq.q_lawyerbano_jobs)").Scan(&count); err != nil || count != 0 {
				t.Fatal("partial enqueue", count, err)
			}
		})
	}
}

func TestDisposableLiveEnqueueRecording(t *testing.T) {
	f, class, start := eventScheduleFixture(t)
	resetEnqueueFixture(t, f.liveTestFixture)
	inbox := eventInbox(t, f.liveTestFixture)
	id, _, _ := eventIngest(t, f.liveTestFixture, inbox, "meeting.started", start, eventObject(start))
	if err := NewLiveEventService(f.store, inbox).Process(f.ctx, id); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := f.store.EnqueueLiveTasks(f.ctx, true, false, false, 100); err != nil {
			t.Fatal(err)
		}
	}
	var count int
	var generation, latest int64
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*),min(generation),max(generation) FROM app.live_job_schedules WHERE kind='live_recording' AND operation_key=$1", class).Scan(&count, &generation, &latest); err != nil || count < 1 || count > 2 || generation <= 0 || latest-generation != int64(count-1) {
		t.Fatal("recording interval", count, generation, err)
	}
	beforeEnd := count
	if _, err := f.store.pool.Exec(f.ctx, "SELECT app.enqueue_live_job('live_recording',$1,$2)", class, generation+100); err == nil {
		t.Fatal("future recording generation")
	}
	ended := scheduleNow(t, f.liveTestFixture).Add(-time.Second).Truncate(time.Millisecond)
	object := eventObject(start)
	object["end_time"] = ended.Format(time.RFC3339Nano)
	id, _, _ = eventIngest(t, f.liveTestFixture, inbox, "meeting.ended", ended, object)
	if err := NewLiveEventService(f.store, inbox).Process(f.ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := f.store.EnqueueLiveTasks(f.ctx, true, false, false, 100); err != nil {
		t.Fatal(err)
	}
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_job_schedules WHERE kind='live_recording' AND operation_key=$1", class).Scan(&count); err != nil || count != beforeEnd {
		t.Fatal("ended occurrence enqueued", count, err)
	}
}

func resetEnqueueFixture(t *testing.T, f liveTestFixture) {
	t.Helper()
	if _, err := f.owner.Exec(f.ctx, "TRUNCATE pgmq.q_lawyerbano_jobs,app.live_job_schedules,app.live_delivery_attempts"); err != nil {
		t.Fatal(err)
	}
}
