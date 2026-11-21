package db_test

import (
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/announcements"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/discussions"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
)

func TestDisposableDiscussionsRevocationRaceAndAnnouncementDelivery(t *testing.T) {
	f := newFinanceFixture(t)
	super, o, refund, _ := f.approvedRefund(t, payments.RefundRevoke)
	s := db.NewDiscussionStore(f.pool, f.accounts, f.store)
	a := db.NewAnnouncementStore(f.pool, f.accounts, f.store)
	ask := discussions.Change{Kind: "ask", Key: uuid.NewString(), BatchID: f.request.BatchID, Title: "Question", Body: "Before revocation"}
	q, err := s.Change(f.ctx, f.session, ask)
	if err != nil {
		t.Fatal(err)
	}
	scope := announcements.Scope{Kind: "batch", ID: f.request.BatchID}
	draft, err := a.Change(f.ctx, super, announcements.Change{Kind: "create", Key: uuid.NewString(), Scope: scope, Title: "Notice", Body: "Before revocation"})
	if err != nil {
		t.Fatal(err)
	}
	p, err := a.Change(f.ctx, super, announcements.Change{Kind: "publish", Category: "operational", Key: uuid.NewString(), ID: draft.ID, Scope: scope, ExpectedRevision: 1})
	if err != nil {
		t.Fatal(err)
	}
	journal := &learningBlockedJournal{EvidenceJournal: f.journal, entered: make(chan struct{}), release: make(chan struct{})}
	pending := db.NewDiscussionStore(f.pool, f.accounts, db.NewPaymentStore(f.pool, f.accounts, journal, db.PaymentOptions{MerchantContext: "acc_test:test"}))
	done := make(chan error, 1)
	go func() { _, e := pending.Change(f.ctx, f.session, ask); done <- e }()
	select {
	case <-journal.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("verification wait not reached")
	}
	func() {
		defer close(journal.release)
		claim := uuid.NewString()
		if _, e := f.store.ClaimRefundDispatch(f.ctx, super, refund, claim, finance.RevisionRequest{ExpectedRevision: 2}); e != nil {
			t.Fatal(e)
		}
		d, e := f.store.AuthorizeRefundDispatch(f.ctx, super, refund, claim)
		if e != nil {
			t.Fatal(e)
		}
		detail := payments.RefundDetails{Refund: payments.ProviderRefund{ID: "rfnd_local_t10", PaymentID: d.Request.PaymentID, Status: "processed", Total: d.Request.Total}, Receipt: refund, MerchantContext: d.MerchantContext}
		v := capturedObservation(o)
		v.Refunds = []payments.ProviderRefund{detail.Refund}
		v.ProcessedRefundPaise = d.Request.Total.AmountPaise
		v.Payment.AmountRefundedPaise = v.ProcessedRefundPaise
		if e = f.store.ObserveRefunds(f.ctx, o.Order.ID, v, []payments.RefundDetails{detail}); e != nil {
			t.Fatal(e)
		}
	}()
	if err = <-done; err == nil {
		t.Fatal("successful replay overrode concurrent revocation")
	}
	if v, e := s.Question(f.ctx, f.session, f.request.BatchID, q.QuestionID); e == nil || v.Body != "" {
		t.Fatal("revoked question read", v, e)
	}
	if v, e := a.Notice(f.ctx, f.session, p.Publication.EventID); e == nil || v.Body != "" {
		t.Fatal("revoked notice read", v, e)
	}
	if v, e := a.AuthorizeDelivery(f.ctx, p.Publication.EventID, f.session.Account.ID); e == nil || v.Body != "" {
		t.Fatal("revoked outbox projection", v, e)
	}
}
