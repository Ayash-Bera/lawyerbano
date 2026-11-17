package db

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/google/uuid"
)

func liveQueueFixture(t *testing.T) (liveTestFixture, *LiveQueue, map[string]int64) {
	t.Helper()
	f := newLiveTestFixture(t)
	if _, err := f.owner.Exec(f.ctx, "TRUNCATE pgmq.q_lawyerbano_jobs,app.live_job_schedules,app.live_delivery_attempts"); err != nil {
		t.Fatal(err)
	}
	f.store.payments = NewPaymentStore(f.store.pool, f.store.accounts, &liveTestJournal{records: map[string]string{}}, PaymentOptions{})
	ids := map[string]int64{}
	for _, kind := range []string{"live_webhook", "live_host", "live_schedule", "live_registration", "live_permit_registration", "live_recording", "finance_report", "prune_rate_windows"} {
		var id int64
		if err := f.owner.QueryRow(f.ctx, "SELECT pgmq.send('lawyerbano_jobs',jsonb_build_object('kind',$1::text,'operation_key',$2::text))", kind, uuid.NewString()).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids[kind] = id
	}
	return f, NewLiveQueue(NewStore(f.store.pool, nil), f.store, true, true, true), ids
}

func TestDisposableLiveQueueReleaseFlags(t *testing.T) {
	for mask := 0; mask < 8; mask++ {
		t.Run(fmt.Sprint(mask), func(t *testing.T) {
			f, q, ids := liveQueueFixture(t)
			q = NewLiveQueue(q.Store, f.store, mask&1 != 0, mask&2 != 0, mask&4 != 0)
			want := map[string]bool{"finance_report": true, "prune_rate_windows": true}
			if mask&1 != 0 {
				want["live_webhook"], want["live_recording"] = true, true
				if mask&2 != 0 {
					want["live_host"], want["live_schedule"] = true, true
					if mask&4 != 0 {
						want["live_registration"], want["live_permit_registration"] = true, true
					}
				}
			}
			seen := map[string]bool{}
			for i := 0; i < len(ids)+1; i++ {
				msg, err := q.Next(f.ctx)
				if err != nil {
					t.Fatal(err)
				}
				if msg == nil {
					break
				}
				if !want[msg.Kind] || seen[msg.Kind] || msg.ID != ids[msg.Kind] || msg.ReadCount != 1 {
					t.Fatal("disabled or repeated delivery", mask, msg)
				}
				seen[msg.Kind] = true
			}
			if len(seen) != len(want) {
				t.Fatal("eligible work starved", mask, seen)
			}
			for kind, id := range ids {
				var count int
				var remaining float64
				if err := f.owner.QueryRow(f.ctx, "SELECT read_ct,extract(epoch FROM vt-clock_timestamp()) FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1", id).Scan(&count, &remaining); err != nil {
					t.Fatal(err)
				}
				if !want[kind] && count != 0 {
					t.Fatal("closed work spent a delivery", kind, count)
				}
				if kind == "finance_report" && remaining < 80 || kind == "prune_rate_windows" && (remaining < 20 || remaining > 30) {
					t.Fatal("existing visibility changed", kind, remaining)
				}
			}
		})
	}
}

func TestDisposableLiveQueueCurrentEvidence(t *testing.T) {
	for _, cause := range []string{"held", "live_history", "financial_history", "changed_after_verify", "missing_store"} {
		t.Run(cause, func(t *testing.T) {
			f, q, ids := liveQueueFixture(t)
			switch cause {
			case "held":
				if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=true"); err != nil {
					t.Fatal(err)
				}
			case "live_history":
				f.journal.records["missing"] = "evidence"
			case "financial_history":
				f.store.payments.journal.(*liveTestJournal).records["missing"] = "evidence"
			case "changed_after_verify":
				f.journal.verify = func() {
					if _, err := f.owner.Exec(f.ctx, "UPDATE app.live_guard SET revision=revision+1"); err != nil {
						t.Fatal(err)
					}
				}
			case "missing_store":
				q.live = nil
			}
			for i := 0; i < 2; i++ {
				m, err := q.Next(f.ctx)
				if err != nil || m == nil || m.Kind != []string{"finance_report", "prune_rate_windows"}[i] {
					t.Fatal("held work consumed or independent work starved", m, err)
				}
			}
			if m, err := q.Next(f.ctx); err != nil || m != nil {
				t.Fatal("held delivery consumed", m, err)
			}
			for kind, id := range ids {
				if kind == "finance_report" || kind == "prune_rate_windows" {
					continue
				}
				var count int
				if err := f.owner.QueryRow(f.ctx, "SELECT read_ct FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1", id).Scan(&count); err != nil || count != 0 {
					t.Fatal("held job budget changed", count, err)
				}
			}
			f.journal.verify = nil
			delete(f.journal.records, "missing")
			delete(f.store.payments.journal.(*liveTestJournal).records, "missing")
			if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=false"); err != nil {
				t.Fatal(err)
			}
			q.live = f.store
			if m, err := q.Next(f.ctx); err != nil || m == nil || m.ID != ids["live_webhook"] || m.ReadCount != 1 {
				t.Fatal("restored authority did not resume original delivery", m, err)
			}
		})
	}
}

func TestDisposableLiveQueueConcurrentClaim(t *testing.T) {
	f, q, ids := liveQueueFixture(t)
	if _, err := f.owner.Exec(f.ctx, "DELETE FROM pgmq.q_lawyerbano_jobs WHERE msg_id<>$1", ids["live_webhook"]); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	got := make(chan int64, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			msg, err := q.Next(f.ctx)
			if err != nil {
				t.Error(err)
			} else if msg != nil {
				got <- msg.ID
			}
		}()
	}
	wg.Wait()
	close(got)
	if len(got) != 1 || <-got != ids["live_webhook"] {
		t.Fatal("concurrent readers did not select exactly one delivery")
	}
	ctx, cancel := context.WithCancel(f.ctx)
	cancel()
	if msg, err := q.Next(ctx); err == nil || msg != nil {
		t.Fatal("canceled dequeue accepted")
	}
}
