package db_test

import (
	"errors"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
	"testing"
)

func TestDisposableReportStaffProjectionAndReview(t *testing.T) {
	f, sa := reportFixture(t)
	admin := f.actor(t, "admin")
	instructor := f.actor(t, "instructor")
	id := requestReport(t, f, sa)
	c := reportCollection()
	if err := f.store.RecordReconciliation(f.ctx, id, c); err != nil {
		t.Fatal(err)
	}
	for _, actor := range []identity.Session{sa, admin} {
		page, err := f.store.Disputes(f.ctx, actor, 10, "")
		if err != nil || len(page.Disputes) != 1 {
			t.Fatal(page, err)
		}
		d := page.Disputes[0]
		if d.AmountPaise != "9223372036854775807" || d.Currency != "USD" || d.OrderID != nil || d.Evidence.PurchaseConsent || len(d.Evidence.DocumentIDs) != 0 || d.AccessSuspended || d.AllowedActions.Suspend || d.AllowedActions.ReleaseSuspension || d.AllowedActions.Reconcile {
			t.Fatal("invented evidence/action", d)
		}
		if d.AllowedActions.Review != (actor.ID == sa.ID) {
			t.Fatal("read-only role", d)
		}
		settlements, err := f.store.Settlements(f.ctx, actor, 10, "")
		if err != nil || len(settlements.Settlements) != 1 {
			t.Fatal(settlements, err)
		}
		s := settlements.Settlements[0]
		if s.Currency != nil || s.GrossPaise != nil || s.NetPaise != nil || s.SettledAt != nil || s.BankReference != nil || s.FeesPaise == nil || *s.FeesPaise != "12" || s.FeeTaxPaise == nil || *s.FeeTaxPaise != "3" || s.ReconciliationStatus != "held" {
			t.Fatal("invented settlement facts", s)
		}
	}
	for _, actor := range []identity.Session{f.session, instructor} {
		if _, err := f.store.Disputes(f.ctx, actor, 10, ""); !errors.Is(err, identity.ErrForbidden) {
			t.Fatal("finance list allowed", err)
		}
		if _, err := f.store.Settlements(f.ctx, actor, 10, ""); !errors.Is(err, identity.ErrForbidden) {
			t.Fatal("settlements allowed", err)
		}
	}
	page, _ := f.store.Disputes(f.ctx, sa, 10, "")
	d := page.Disputes[0]
	key := uuid.NewString()
	input := finance.ReasonRequest{ExpectedRevision: d.Revision, Reason: "Reviewed source evidence. No access change."}
	if _, err := f.store.ReviewDispute(f.ctx, admin, d.ID, key, input); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("admin write", err)
	}
	for range 2 {
		op, err := f.store.ReviewDispute(f.ctx, sa, d.ID, key, input)
		if err != nil || op.Status != "confirmed" || op.ResourceID == nil || *op.ResourceID != d.ID {
			t.Fatal("review/replay", op, err)
		}
	}
	current, err := f.store.Dispute(f.ctx, sa, d.ID)
	if err != nil || current.ReviewStatus != "reviewed" || current.ReviewReason == nil || *current.ReviewReason != input.Reason || current.Revision != d.Revision+1 || current.ProviderStatus != d.ProviderStatus || current.AccessSuspended {
		t.Fatal("local review conflated provider state", current, err)
	}
	if _, err = f.store.ReviewDispute(f.ctx, sa, d.ID, uuid.NewString(), input); !errors.Is(err, checkout.ErrConflict) {
		t.Fatal("stale revision", err)
	}
}

func TestDisposableReportPendingProjectionNeverPublicEvidence(t *testing.T) {
	f, sa := reportFixture(t)
	id := requestReport(t, f, sa)
	f.journal.failStage = "applied"
	if err := f.store.RecordReconciliation(f.ctx, id, reportCollection()); !errors.Is(err, checkout.ErrPending) {
		t.Fatal(err)
	}
	ds, err := f.store.Disputes(f.ctx, sa, 10, "")
	if err != nil || len(ds.Disputes) != 0 {
		t.Fatal("unconfirmed source exposed", ds, err)
	}
	ss, err := f.store.Settlements(f.ctx, sa, 10, "")
	if err != nil || len(ss.Settlements) != 0 {
		t.Fatal("unconfirmed header exposed", ss, err)
	}
}
