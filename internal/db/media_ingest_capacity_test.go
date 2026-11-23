package db

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/media"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestDisposableSourceCapacitySharedAdmission(t *testing.T) {
	f := newLiveTestFixture(t)
	authority, err := withTx(f.ctx, f.store.pool, func(ctx context.Context, tx pgx.Tx) (live.Authority, error) { return f.auth(ctx, tx) })
	if err != nil {
		t.Fatal(err)
	}
	mediaFillHistory(t, mediaTestFixture{scheduleFixture: scheduleFixture{liveTestFixture: f}, work: media.Work{Authority: authority}}, 497)
	r := liveCapacityReservation{Version: 1, ID: uuid.NewString(), Domain: "media_ingest", OwnerID: uuid.NewString(), OperationID: uuid.NewString(), Epoch: 1, Operations: 2, Receipts: 4}
	command := liveCommand{ID: r.OperationID, Kind: "media_source_capacity", ActorID: f.session.Account.ID, ResourceKind: "media_task", ResourceID: r.OwnerID, Payload: r}
	if _, err := f.store.critical(f.ctx, command, f.auth, func(ctx context.Context, tx pgx.Tx) error { return liveReserveCapacityAt(ctx, tx, r) }, func(context.Context, pgx.Tx) (any, error) { return r, nil }); err != nil {
		t.Fatal("reserve last two slots", err)
	}
	reserved := f.command()
	reserved.Kind = "media_result"
	unreserved := f.command()
	ctx := withLiveCapacityReservation(f.ctx, r.ID, r.Domain, r.OwnerID)
	var wg sync.WaitGroup
	wg.Add(2)
	var reservedErr, otherErr error
	go func() {
		defer wg.Done()
		_, reservedErr = f.store.critical(ctx, reserved, f.auth, nil, func(context.Context, pgx.Tx) (any, error) { return true, nil })
	}()
	go func() {
		defer wg.Done()
		_, otherErr = f.store.critical(f.ctx, unreserved, f.auth, nil, func(context.Context, pgx.Tx) (any, error) { return true, nil })
	}()
	wg.Wait()
	if reservedErr != nil || otherErr == nil {
		t.Fatal("non-ingest command consumed reserved capacity", reservedErr, otherErr)
	}
	if _, err := f.store.critical(ctx, reserved, f.auth, nil, func(context.Context, pgx.Tx) (any, error) { t.Error("replayed application"); return true, nil }); err != nil {
		t.Fatal("reserved replay", err)
	}
	last := f.command()
	last.Kind = "media_result"
	if _, err := f.store.critical(ctx, last, f.auth, nil, func(context.Context, pgx.Tx) (any, error) { return true, nil }); err != nil {
		t.Fatal("exact operation500 refused", err)
	}
	if _, err := f.store.critical(f.ctx, f.command(), f.auth, nil, func(context.Context, pgx.Tx) (any, error) { t.Error("operation501 applied"); return true, nil }); err == nil {
		t.Fatal("operation501 accepted")
	}
	var operations, charges int
	if err := f.owner.QueryRow(f.ctx, "SELECT (SELECT count(*) FROM app.live_operations),(SELECT count(*) FROM app.live_capacity_charges)").Scan(&operations, &charges); err != nil || operations != 500 || charges != 2 {
		t.Fatal("capacity conservation", operations, charges, err)
	}
}

func TestDisposableSourceCapacityMissingLedger(t *testing.T) {
	for _, table := range []string{"live_capacity_reservations", "live_capacity_charges"} {
		t.Run(table, func(t *testing.T) {
			f := newLiveTestFixture(t)
			r := liveCapacityReservation{Version: 1, ID: uuid.NewString(), Domain: "attendance", OwnerID: uuid.NewString(), OperationID: uuid.NewString(), Epoch: 1, Operations: 2, Receipts: 4}
			command := liveCommand{ID: r.OperationID, Kind: "attendance_capacity", ActorID: f.session.Account.ID, ResourceKind: "attendance_task", ResourceID: r.OwnerID, Payload: r}
			if _, err := f.store.critical(f.ctx, command, f.auth, func(ctx context.Context, tx pgx.Tx) error { return liveReserveCapacityAt(ctx, tx, r) }, func(context.Context, pgx.Tx) (any, error) { return r, nil }); err != nil {
				t.Fatal(err)
			}
			if table == "live_capacity_charges" {
				command = f.command()
				command.Kind = "attendance_page"
				ctx := withLiveCapacityReservation(f.ctx, r.ID, r.Domain, r.OwnerID)
				if _, err := f.store.critical(ctx, command, f.auth, nil, func(context.Context, pgx.Tx) (any, error) { return true, nil }); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := f.owner.Exec(f.ctx, "ALTER TABLE app."+table+" DISABLE TRIGGER USER; DELETE FROM app."+table+"; ALTER TABLE app."+table+" ENABLE TRIGGER USER"); err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.critical(f.ctx, f.command(), f.auth, nil, func(context.Context, pgx.Tx) (any, error) {
				t.Error("restored missing capacity accepted")
				return true, nil
			}); err == nil {
				t.Fatal("missing independently bound ledger did not hold")
			}
		})
	}
}

func TestDisposableSourceCapacityAuthorityAnchors(t *testing.T) {
	f := newLiveTestFixture(t)
	ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	defer cancel()
	lock, err := f.owner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(ctx)
	if _, err := lock.Exec(ctx, "SELECT account_id FROM app.authorization_anchors WHERE account_id=$1 FOR UPDATE", f.session.Account.ID); err != nil {
		t.Fatal(err)
	}
	called := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() {
		_, err := f.store.critical(withLiveAuthorityAnchors(ctx, f.session.Account.ID), f.command(), func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
			select {
			case called <- struct{}{}:
			default:
			}
			return f.auth(ctx, tx)
		}, nil, func(context.Context, pgx.Tx) (any, error) { return true, nil })
		done <- err
	}()
	waiting := false
	until := time.Now().Add(2 * time.Second)
	for !waiting && time.Now().Before(until) {
		if err = lock.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE pg_backend_pid()=ANY(pg_blocking_pids(pid)))").Scan(&waiting); err != nil {
			t.Error(err)
			break
		}
		if !waiting {
			time.Sleep(5 * time.Millisecond)
		}
	}
	if !waiting {
		t.Error("critical operation did not reach held anchor")
	}
	select {
	case <-called:
		t.Error("domain authorization ran before requested authority anchor")
	default:
	}
	if err = lock.Rollback(ctx); err != nil {
		t.Error(err)
	}
	if err = <-done; err != nil {
		t.Fatal("critical operation after anchor release", err)
	}
}

func TestDisposableSourceCapacityRefusedAdmission(t *testing.T) {
	f := newLiveTestFixture(t)
	r := liveCapacityReservation{Version: 1, ID: uuid.NewString(), Domain: "attendance", OwnerID: uuid.NewString(), OperationID: uuid.NewString(), Epoch: 1, Operations: 2, Receipts: 4}
	command := liveCommand{ID: r.OperationID, Kind: "attendance_capacity", ActorID: f.session.Account.ID, ResourceKind: "attendance_task", ResourceID: r.OwnerID, Payload: r}
	if _, err := f.store.critical(f.ctx, command, f.auth, func(ctx context.Context, tx pgx.Tx) error { return liveReserveCapacityAt(ctx, tx, r) }, func(context.Context, pgx.Tx) (any, error) { return nil, live.ErrConflict }); err == nil {
		t.Fatal("reservation fixture was not refused")
	}
	command = f.command()
	command.Kind = "attendance_page"
	ctx := withLiveCapacityReservation(f.ctx, r.ID, r.Domain, r.OwnerID)
	if _, err := f.store.critical(ctx, command, f.auth, nil, func(context.Context, pgx.Tx) (any, error) { t.Error("refused reservation consumed"); return true, nil }); err == nil {
		t.Error("refused admission granted capacity authority")
	}
	var remaining int
	if err := f.owner.QueryRow(f.ctx, "SELECT operations-(SELECT count(*) FROM app.live_capacity_charges WHERE reservation_id=r.id) FROM app.live_capacity_reservations r WHERE id=$1", r.ID).Scan(&remaining); err != nil || remaining != 2 {
		t.Fatal("refused reservation obligation was released", remaining, err)
	}
}

func TestSourceCapacityClosedKinds(t *testing.T) {
	for _, pair := range [][2]string{{"media_ingest", "media_encoding"}, {"media_ingest", "media_probe_preparation"}, {"media_ingest", "media_source_future"}, {"attendance", "attendance_future"}, {"attendance", "attendance_capacity"}, {"attendance", "attendance_review"}} {
		if liveCapacityKind(pair[0], pair[1]) {
			t.Errorf("unreviewed capacity kind accepted: %s/%s", pair[0], pair[1])
		}
	}
	for _, kind := range []string{"attendance_episode", "attendance_restart", "attendance_page", "attendance_seal", "attendance_publish", "attendance_correction"} {
		if !liveCapacityKind("attendance", kind) {
			t.Errorf("reviewed attendance kind refused: %s", kind)
		}
	}
}
