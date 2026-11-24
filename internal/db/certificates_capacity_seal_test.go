package db

import (
	"bytes"
	"context"
	"errors"
	"sort"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type certificateSealFixture struct {
	capacityFixture
	cert   *CertificateStore
	change certificates.Change
}

func newCertificateSealFixture(t *testing.T) certificateSealFixture {
	t.Helper()
	f := newCapacityFixture(t)
	return certificateSealFixture{
		capacityFixture: f,
		cert:            NewCertificateStore(f.store.pool, f.store.accounts, f.pay, nil, nil, CertificateOptions{}),
		change:          certificates.Change{Key: uuid.NewString(), Kind: "finalize", BatchID: f.batch, CurriculumSHA256: strings.Repeat("a", 64), CompletionDate: "2026-01-01"},
	}
}

func (f certificateSealFixture) cut(t *testing.T) *certificateEnrollmentCut {
	t.Helper()
	cut, err := f.cert.prepareCertificateEnrollmentCut(f.ctx, f.session.Account.ID, f.change)
	if err != nil {
		t.Fatal("prepare original financial inventory", err)
	}
	return cut
}

func (f certificateSealFixture) graph(cut *certificateEnrollmentCut) (certificateCapacityGraph, error) {
	return withCertificateTx(f.ctx, f.store.pool, func(ctx context.Context, tx pgx.Tx) (certificateCapacityGraph, error) {
		if err := f.store.accounts.lockGuard(ctx, tx); err != nil {
			return certificateCapacityGraph{}, err
		}
		anchors, err := cut.AnchorIDsTx(ctx, tx)
		if err != nil {
			return certificateCapacityGraph{}, err
		}
		if err = lockAnchors(ctx, tx, false, anchors...); err != nil {
			return certificateCapacityGraph{}, err
		}
		epoch, _, err := f.pay.lock(ctx, tx)
		if err != nil {
			return certificateCapacityGraph{}, err
		}
		return cut.GraphAt(ctx, tx, epoch, 1)
	})
}

func TestDisposableCertificateEnrollmentSealCompleteOriginals(t *testing.T) {
	f := newCertificateSealFixture(t)
	empty := f.cut(t)
	if g, err := f.graph(empty); err != nil || g.SealedEnrollmentCount != 0 || g.TotalOperations != 4 || g.Enrollments == nil {
		t.Fatal("complete empty inventory", g, err)
	}
	first := f.purchase(t, f.student)
	if g, err := f.graph(empty); err == nil || len(g.Nodes) != 0 {
		t.Fatal("new purchase accepted against old empty cut", g, err)
	}
	one := f.cut(t)
	if g, err := f.graph(one); err != nil || len(g.Enrollments) != 1 || g.Enrollments[0].ID != first.Order.ID || g.TotalOperations != 7 {
		t.Fatal("original capture inventory", g, err)
	}
	secondStudent := scheduleSession(t, f.scheduleFixture, "student")
	var second checkout.StoredOrder
	reached := false
	f.evidence.mu.Lock()
	f.evidence.verify = func() {
		f.evidence.mu.Lock()
		f.evidence.verify = nil
		f.evidence.mu.Unlock()
		reached = true
		second = f.purchase(t, secondStudent)
	}
	f.evidence.mu.Unlock()
	if changed, err := f.cert.prepareCertificateEnrollmentCut(f.ctx, f.session.Account.ID, f.change); err == nil || changed != nil || !reached || second.Order.ID == "" {
		t.Fatal("capture during independent verification accepted", changed, reached, err)
	}
	if g, err := f.graph(one); err == nil || len(g.Nodes) != 0 {
		t.Fatal("added original did not invalidate retained cut", g, err)
	}
	two := f.cut(t)
	g, err := f.graph(two)
	if err != nil || len(g.Enrollments) != 2 || g.TotalOperations != 10 {
		t.Fatal("complete refreshed inventory", g, err)
	}
	orders := []string{first.Order.ID, second.Order.ID}
	sort.Strings(orders)
	for i := range orders {
		if g.Enrollments[i].ID != orders[i] {
			t.Fatal("noncanonical original order vector", g.Enrollments)
		}
	}
	wantAnchors := []string{f.session.Account.ID, f.student.Account.ID, secondStudent.Account.ID}
	sort.Strings(wantAnchors)
	if !bytes.Equal(certificateJSON(two.anchors), certificateJSON(wantAnchors)) {
		t.Fatal("complete sorted account union", two.anchors)
	}
	_, err = withCertificateTx(f.ctx, f.store.pool, func(ctx context.Context, tx pgx.Tx) (struct{}, error) {
		if err := f.store.accounts.lockGuard(ctx, tx); err != nil {
			return struct{}{}, err
		}
		anchors, err := two.AnchorIDsTx(ctx, tx)
		if err != nil {
			return struct{}{}, err
		}
		anchors[0] = uuid.NewString()
		again, err := two.AnchorIDsTx(ctx, tx)
		if err != nil || !bytes.Equal(certificateJSON(again), certificateJSON(wantAnchors)) {
			t.Fatal("returned anchors alias retained cut", again, err)
		}
		return struct{}{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	original := certificateJSON(g)
	g.Enrollments[0].StudentID = uuid.NewString()
	f.change.Key = uuid.NewString()
	if restored, err := f.graph(two); err != nil || !bytes.Equal(original, certificateJSON(restored)) {
		t.Fatal("returned graph or caller change mutated original cut", restored, err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.purchase_enrollments SET state='expired' WHERE order_id=$1", first.Order.ID); err != nil {
		t.Fatal(err)
	}
	if restored, err := f.graph(two); err != nil || !bytes.Equal(original, certificateJSON(restored)) {
		t.Fatal("learning state changed historical membership", restored, err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.purchase_enrollments SET state='active' WHERE order_id=$1", first.Order.ID); err != nil {
		t.Fatal(err)
	}
	if restored, err := f.graph(two); err != nil || !bytes.Equal(original, certificateJSON(restored)) {
		t.Fatal("restored original inventory", restored, err)
	}
}

func TestDisposableCertificateEnrollmentSealProjectionAndProofRefusals(t *testing.T) {
	f := newCertificateSealFixture(t)
	order := f.purchase(t, f.student)
	cut := f.cut(t)
	original, err := f.graph(cut)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, sql string }{
		{"missing enrollment", "DELETE FROM app.purchase_enrollments WHERE order_id=$1"},
		{"missing invoice", "DELETE FROM app.purchase_outbox WHERE order_id=$1 AND kind='invoice'"},
		{"altered invoice bytes", "UPDATE app.purchase_outbox SET payload=convert_to('{}','UTF8') WHERE order_id=$1 AND kind='invoice'"},
		{"altered invoice operation", "UPDATE app.purchase_outbox SET operation_id=$1 WHERE order_id=$1 AND kind='invoice'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := f.owner.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(f.ctx)
			if tag, err := tx.Exec(f.ctx, tc.sql, order.Order.ID); err != nil || tag.RowsAffected() != 1 {
				t.Fatal("projection change not reached", tag, err)
			}
			if g, err := cut.GraphAt(f.ctx, tx, cut.finance.Epoch, 1); err == nil || len(g.Nodes) != 0 {
				t.Fatal("incomplete or altered projection accepted", g, err)
			}
			if anchors, err := cut.AnchorIDsTx(f.ctx, tx); err == nil || anchors != nil {
				t.Fatal("altered inventory supplied anchors", anchors, err)
			}
			if err = tx.Rollback(f.ctx); err != nil {
				t.Fatal(err)
			}
			if g, err := f.graph(cut); err != nil || !bytes.Equal(certificateJSON(original), certificateJSON(g)) {
				t.Fatal("restored original after projection refusal", g, err)
			}
		})
	}
	_, err = withCertificateTx(f.ctx, f.store.pool, func(ctx context.Context, tx pgx.Tx) (struct{}, error) {
		g, err := cut.GraphAt(ctx, tx, cut.finance.Epoch+1, 1)
		if !errors.Is(err, certificates.ErrRecovery) || len(g.Nodes) != 0 {
			t.Fatal("rewritten source epoch accepted", g, err)
		}
		return struct{}{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	key := cut.origins[0].Operation + "applied"
	f.evidence.mu.Lock()
	receipt := f.evidence.records[key]
	delete(f.evidence.records, key)
	f.evidence.mu.Unlock()
	if pending, err := f.cert.prepareCertificateEnrollmentCut(f.ctx, f.session.Account.ID, f.change); err == nil || pending != nil {
		t.Fatal("missing independent original receipt accepted", pending, err)
	}
	f.evidence.mu.Lock()
	f.evidence.records[key] = receipt
	f.evidence.mu.Unlock()
	if restored, err := f.graph(f.cut(t)); err != nil || !bytes.Equal(certificateJSON(original), certificateJSON(restored)) {
		t.Fatal("restored independent receipt", restored, err)
	}
	foreign := f.change
	foreign.BatchID = uuid.NewString()
	if cut, err := f.cert.prepareCertificateEnrollmentCut(f.ctx, f.session.Account.ID, foreign); err == nil || cut != nil {
		t.Fatal("unknown batch treated as proven empty", cut, err)
	}
}
