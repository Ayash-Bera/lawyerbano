package db

import (
	"context"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func insertCertificateCapacityFixture(ctx context.Context, tx pgx.Tx, actor, batch string, n int) error {
	_, err := tx.Exec(ctx, `WITH instant AS MATERIALIZED (SELECT clock_timestamp() value)
 INSERT INTO app.certificate_operations(id,kind,actor_id,batch_id,request_hash,intent,source_epoch,state,result,created_at,admitted_at,admission_until,prepared_until)
 SELECT gen_random_uuid(),'evaluate',$1,$2,$3,convert_to('{}','UTF8'),1,'confirmed',convert_to('{}','UTF8'),value,value,value+interval '30 minutes',value+interval '2 minutes' FROM generate_series(1,$4) CROSS JOIN instant`, actor, batch, hashBytes([]byte("TEST ONLY capacity rows")), n)
	return err
}

func TestDisposableCertificateCountedConcurrentCeiling(t *testing.T) {
	for _, isolation := range []pgx.TxIsoLevel{pgx.ReadCommitted, pgx.RepeatableRead, pgx.Serializable} {
		t.Run(string(isolation), func(t *testing.T) {
			testCertificateCountedConcurrentCeiling(t, isolation)
		})
	}
}

func testCertificateCountedConcurrentCeiling(t *testing.T, isolation pgx.TxIsoLevel) {
	t.Helper()
	f, s, c, _ := newCertificateCountedFixture(t)
	tx, err := s.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	// These rows exercise the SQL ceiling only; no operation proof accepts them.
	if err = insertCertificateCapacityFixture(f.ctx, tx, f.session.Account.ID, c.Change.BatchID, 499); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	out := make(chan error, 2)
	var wg sync.WaitGroup
	for n := 0; n < 2; n++ {
		tx, err := s.pool.BeginTx(f.ctx, pgx.TxOptions{IsoLevel: isolation})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background())
		if err = insertCertificateCapacityFixture(f.ctx, tx, f.session.Account.ID, c.Change.BatchID, 1); err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			out <- tx.Commit(f.ctx)
		}()
	}
	close(start)
	wg.Wait()
	close(out)
	succeeded, failed := 0, 0
	for err := range out {
		if err == nil {
			succeeded++
		} else {
			failed++
		}
	}
	if succeeded != 1 || failed != 1 {
		t.Fatal("competing final slot", succeeded, failed)
	}
	var count int
	if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.certificate_operations").Scan(&count); err != nil || count != 500 {
		t.Fatal("capacity oversubscribed", count, err)
	}
}

func TestDisposableCertificateCountedReservationCeilingAndProtection(t *testing.T) {
	f, s, c, _ := newCertificateCountedFixture(t)
	if _, err := s.ChangeCommand(f.ctx, f.session, c); err != nil {
		t.Fatal(err)
	}
	tx, err := s.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = insertCertificateCapacityFixture(f.ctx, tx, f.session.Account.ID, c.Change.BatchID, 496); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(f.ctx); err != nil {
		t.Fatal("exact admitted plus reserved ceiling", err)
	}
	tx, err = s.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if err = insertCertificateCapacityFixture(f.ctx, tx, f.session.Account.ID, c.Change.BatchID, 1); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(f.ctx); err == nil {
		t.Fatal("unused reservation overwritten by another original")
	}
	for _, statement := range []string{
		"UPDATE app.certificate_capacity_charges SET receipt_slots=2",
		"DELETE FROM app.certificate_capacity_reservations",
		"UPDATE app.certificate_capacity_reservations SET graph_hash=graph_hash",
	} {
		if _, err = s.pool.Exec(f.ctx, statement); err == nil {
			t.Fatal("runtime changed protected counted identity", statement)
		}
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.certificate_capacity_charges SET intent_hash=intent_hash"); err == nil {
		t.Fatal("owner rewrote immutable charge")
	}
	down, err := migrations.ReadFile("migrations/000050_certificate_counted.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.owner.Exec(f.ctx, string(down)); err == nil {
		t.Fatal("data-bearing counted downgrade allowed")
	}
	var root string
	if err = f.owner.QueryRow(f.ctx, "SELECT root_operation_id FROM app.certificate_capacity_reservations").Scan(&root); err != nil || root != c.Change.Key {
		t.Fatal("failed downgrade removed reservation", err)
	}
}

func TestDisposableCertificateCountedConcurrentChannel(t *testing.T) {
	f, s, c, _ := newCertificateCountedFixture(t)
	second := c
	second.Change.Key = uuid.NewString()
	start := make(chan struct{})
	out := make(chan error, 2)
	for _, request := range []struct{ second bool }{{false}, {true}} {
		use := c
		if request.second {
			use = second
		}
		go func() { <-start; _, err := s.ChangeCommand(f.ctx, f.session, use); out <- err }()
	}
	close(start)
	first, last := <-out, <-out
	if (first == nil) == (last == nil) {
		t.Fatal("one channel generation admitted twice", first, last)
	}
	var count int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.certificate_capacity_reservations").Scan(&count); err != nil || count != 1 {
		t.Fatal("conflicting reservation persisted", count, err)
	}
}
