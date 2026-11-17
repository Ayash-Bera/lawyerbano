package db

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func liveDeliveryFixture(t *testing.T, kind string) (liveTestFixture, jobs.Message) {
	t.Helper()
	f := newLiveTestFixture(t)
	if _, err := f.owner.Exec(f.ctx, "TRUNCATE pgmq.q_lawyerbano_jobs,app.live_job_schedules,app.live_delivery_attempts"); err != nil {
		t.Fatal(err)
	}
	key := uuid.NewString()
	var id int64
	if err := f.owner.QueryRow(f.ctx, "SELECT pgmq.send('lawyerbano_jobs',jsonb_build_object('kind',$1::text,'operation_key',$2::text))", kind, key).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if kind == "live_webhook" {
		if _, err := f.owner.Exec(f.ctx, "INSERT INTO app.live_webhook_receipts(id,account_id,event,event_at,signature_at,body_hash,raw_ciphertext) VALUES($1,'synthetic','unsupported',clock_timestamp(),clock_timestamp(),decode(repeat('00',32),'hex'),decode(repeat('00',29),'hex'))", key); err != nil {
			t.Fatal(err)
		}
		if _, err := f.owner.Exec(f.ctx, "INSERT INTO app.live_webhook_queue(receipt_id,message_id) VALUES($1,$2)", key, id); err != nil {
			t.Fatal(err)
		}
	} else if _, err := f.owner.Exec(f.ctx, "INSERT INTO app.live_job_schedules(kind,operation_key,generation,message_id) VALUES($1,$2,0,$3)", kind, key, id); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := f.owner.QueryRow(f.ctx, "SELECT read_ct FROM pgmq.read('lawyerbano_jobs',30,1)").Scan(&count); err != nil {
		t.Fatal(err)
	}
	return f, jobs.Message{ID: id, ReadCount: count, Kind: kind, OperationKey: key}
}

func TestDisposableLiveDeliveryCompletionAndBinding(t *testing.T) {
	for _, kind := range []string{"live_webhook", "live_host", "live_schedule", "live_registration", "live_permit_registration", "live_recording"} {
		t.Run(kind, func(t *testing.T) {
			f, msg := liveDeliveryFixture(t, kind)
			ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
			defer cancel()
			for _, change := range []func(*jobs.Message){func(m *jobs.Message) { m.OperationKey = uuid.NewString() }, func(m *jobs.Message) { m.ReadCount++ }, func(m *jobs.Message) { m.Kind = "live_other" }} {
				bad := msg
				change(&bad)
				if _, err := f.store.BeginLiveDelivery(ctx, bad); err == nil {
					t.Fatal("unbound delivery accepted")
				}
			}
			delivery, err := f.store.BeginLiveDelivery(ctx, msg)
			if err != nil {
				t.Fatal("current delivery", err)
			}
			queue := NewStore(f.store.pool, nil)
			if err := queue.Archive(f.ctx, msg); !errors.Is(err, ErrStaleAttempt) {
				t.Fatal("unfinished live job archived", err)
			}
			if err := f.store.CompleteLiveDelivery(delivery); err != nil {
				t.Fatal("complete", err)
			}
			if err := queue.Archive(f.ctx, msg); err != nil {
				t.Fatal("archive completed delivery", err)
			}
			if err := f.store.CompleteLiveDelivery(delivery); !errors.Is(err, ErrStaleAttempt) {
				t.Fatal("archived delivery remained current", err)
			}
		})
	}
}

func TestDisposableLiveDeliveryLeaseAndRedelivery(t *testing.T) {
	f, msg := liveDeliveryFixture(t, "live_schedule")
	ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	defer cancel()
	old, err := f.store.BeginLiveDelivery(ctx, msg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET vt=clock_timestamp()-interval '1 second' WHERE msg_id=$1", msg.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.BeginLiveDelivery(ctx, msg); !errors.Is(err, ErrStaleAttempt) {
		t.Fatal("expired claim accepted", err)
	}
	queue := NewStore(f.store.pool, nil)
	current, err := queue.Next(f.ctx)
	if err != nil || current == nil || current.ID != msg.ID || current.ReadCount != 2 {
		t.Fatal("redelivery", current, err)
	}
	next, err := f.store.BeginLiveDelivery(ctx, *current)
	if err != nil {
		t.Fatal("replacement delivery", err)
	}
	called := false
	if err := withTxErr(old, f.store.pool, func(context.Context, pgx.Tx) error { called = true; return nil }); !errors.Is(err, ErrStaleAttempt) || called {
		t.Fatal("old delivery entered domain callback", called, err)
	}
	if err := f.store.CompleteLiveDelivery(old); !errors.Is(err, ErrStaleAttempt) {
		t.Fatal("old delivery completed new attempt", err)
	}
	if err := queue.Archive(f.ctx, msg); !errors.Is(err, ErrStaleAttempt) {
		t.Fatal("old delivery archived current", err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.live_delivery_attempts SET lease_until=clock_timestamp()+interval '150 milliseconds' WHERE message_id=$1", msg.ID); err != nil {
		t.Fatal(err)
	}
	var before int64
	if err := f.owner.QueryRow(f.ctx, "SELECT revision FROM app.live_guard").Scan(&before); err != nil {
		t.Fatal(err)
	}
	err = withTxErr(next, f.store.pool, func(ctx context.Context, tx pgx.Tx) error {
		called = true
		if _, err := tx.Exec(ctx, "INSERT INTO app.live_operations(id,kind,actor_id,resource_kind,resource_id,epoch,request_hash,intent_body) VALUES($1,'local_test',$2,'class',$1,1,$3,$4)", uuid.NewString(), f.session.Account.ID, make([]byte, 32), []byte(`{"synthetic":"rollback"}`)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "SELECT pg_sleep(0.2)")
		return err
	})
	if !errors.Is(err, ErrStaleAttempt) || !called {
		t.Fatal("expired callback committed", err)
	}
	var after int64
	if err := f.owner.QueryRow(f.ctx, "SELECT revision FROM app.live_guard").Scan(&after); err != nil || before != after {
		t.Fatal("expired callback changed domain", before, after, err)
	}
}

func TestDisposableLiveDeliveryAcrossJournalWait(t *testing.T) {
	for _, stage := range []string{"intent", "applied"} {
		t.Run(stage, func(t *testing.T) {
			f, msg := liveDeliveryFixture(t, "live_schedule")
			ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
			defer cancel()
			old, err := f.store.BeginLiveDelivery(ctx, msg)
			if err != nil {
				t.Fatal(err)
			}
			command := f.command()
			calls := 0
			apply := func(context.Context, pgx.Tx) (any, error) {
				calls++
				return map[string]string{"id": command.ResourceID}, nil
			}
			var next context.Context
			var current *jobs.Message
			f.journal.record = func(e recovery.Evidence) {
				if e.Stage != stage {
					return
				}
				bounded, stop := context.WithTimeout(ctx, time.Second)
				defer stop()
				if _, err := f.owner.Exec(bounded, "UPDATE pgmq.q_lawyerbano_jobs SET vt=clock_timestamp()-interval '1 second' WHERE msg_id=$1", msg.ID); err != nil {
					t.Fatal("queue lock held during journal", err)
				}
				current, err = NewStore(f.store.pool, nil).Next(bounded)
				if err != nil || current == nil {
					t.Fatal("redelivery during journal", err)
				}
				next, err = f.store.BeginLiveDelivery(ctx, *current)
				if err != nil {
					t.Fatal(err)
				}
			}
			if data, err := f.store.critical(old, command, f.auth, nil, apply); err == nil || data != nil {
				t.Fatal("stale delivery returned confirmed data", err)
			}
			var state string
			if err := f.owner.QueryRow(f.ctx, "SELECT state FROM app.live_operations WHERE id=$1", command.ID).Scan(&state); err != nil || state == "confirmed" {
				t.Fatal("stale confirmation", state, err)
			}
			if (stage == "intent" && calls != 0) || (stage == "applied" && calls != 1) {
				t.Fatal("unexpected domain applications", stage, calls)
			}
			f.journal.record = nil
			if next == nil {
				t.Fatal("replacement missing")
			}
			if _, err := f.store.critical(next, command, f.auth, nil, apply); err != nil || calls != 1 {
				t.Fatal("current recovery duplicated domain", calls, err)
			}
			if err := f.store.CompleteLiveDelivery(next); err != nil {
				t.Fatal(err)
			}
			if err := NewStore(f.store.pool, nil).Archive(f.ctx, *current); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDisposableLiveDeliveryPrivilegesAndMigration(t *testing.T) {
	f, msg := liveDeliveryFixture(t, "live_host")
	for _, query := range []string{"UPDATE app.live_job_schedules SET operation_key=operation_key", "DELETE FROM app.live_job_schedules", "INSERT INTO app.live_delivery_attempts(message_id,read_count,lease_until) VALUES(99,1,clock_timestamp())"} {
		if _, err := f.store.pool.Exec(f.ctx, query); err == nil {
			t.Fatal("runtime changed private delivery evidence")
		}
	}
	var unboundID int64
	if err := f.owner.QueryRow(f.ctx, "SELECT pgmq.send('lawyerbano_jobs',jsonb_build_object('kind','live_host','operation_key',$1::text))", msg.OperationKey).Scan(&unboundID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET read_ct=1,vt=clock_timestamp()+interval '30 seconds' WHERE msg_id=$1", unboundID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	defer cancel()
	msg.ID = unboundID
	if _, err := f.store.BeginLiveDelivery(ctx, msg); !errors.Is(err, ErrStaleAttempt) {
		t.Fatal("queue row without association accepted", err)
	}
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	for _, path := range []string{"migrations/000024_live_jobs.down.sql", "migrations/000024_live_jobs.up.sql"} {
		sql, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(f.ctx, string(sql)); err != nil {
			t.Fatal(path, err)
		}
	}
	var count int
	if err := tx.QueryRow(f.ctx, "SELECT count(*) FROM pg_class WHERE oid IN('app.live_job_schedules'::regclass,'app.live_delivery_attempts'::regclass) AND relrowsecurity").Scan(&count); err != nil || count != 2 {
		t.Fatal("private delivery RLS", count, err)
	}
}
