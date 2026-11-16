package db_test

import (
	"encoding/json"
	"errors"
	"math"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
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
		if d.AmountPaise != "9223372036854775807" || d.Currency != "USD" || d.OrderID != nil || d.Evidence.PurchaseConsent || len(d.Evidence.DocumentIDs) != 0 || d.AccessSuspended || d.AllowedActions.Suspend || d.AllowedActions.ReleaseSuspension || d.AllowedActions.Reconcile != (actor.ID == sa.ID) {
			t.Fatal("invented evidence/action", d)
		}
		if d.AllowedActions.Review != (actor.ID == sa.ID) {
			t.Fatal("read-only role", d)
		}
		if d.ReviewStatus != "open" {
			t.Fatal("initial dispute is incompatible with the wire contract", d.ReviewStatus)
		}
		settlements, err := f.store.Settlements(f.ctx, actor, 10, "")
		if err != nil || len(settlements.Settlements) != 1 {
			t.Fatal(settlements, err)
		}
		s := settlements.Settlements[0]
		if s.Currency != nil || s.GrossPaise != nil || s.NetPaise != nil || s.SettledAt != nil || s.BankReference != nil || s.FeesPaise == nil || *s.FeesPaise != "12" || s.FeeTaxPaise == nil || *s.FeeTaxPaise != "3" || s.ReconciliationStatus != "pending" {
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

func TestDisposableReportDisputeWireStatusWaitsForReceipt(t *testing.T) {
	f, sa := reportFixture(t)
	id := requestReport(t, f, sa)
	if err := f.store.RecordReconciliation(f.ctx, id, reportCollection()); err != nil {
		t.Fatal(err)
	}
	page, err := f.store.Disputes(f.ctx, sa, 10, "")
	if err != nil || len(page.Disputes) != 1 {
		t.Fatal(page, err)
	}
	d := page.Disputes[0]
	check := func(wantStatus, wantReason, wantOperation string) {
		t.Helper()
		page, err := f.store.Disputes(f.ctx, sa, 10, "")
		if err != nil || len(page.Disputes) != 1 {
			t.Fatal(page, err)
		}
		detail, err := f.store.Dispute(f.ctx, sa, d.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, current := range []finance.Dispute{page.Disputes[0], detail} {
			raw, err := json.Marshal(current)
			if err != nil {
				t.Fatal(err)
			}
			var wire map[string]json.RawMessage
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatal(err)
			}
			for key, want := range map[string]string{"review_status": wantStatus, "review_reason": wantReason, "operation_status": wantOperation, "amount_paise": `"9223372036854775807"`, "currency": `"USD"`, "order_id": "null"} {
				if string(wire[key]) != want {
					t.Errorf("wire %s = %s, want %s", key, wire[key], want)
				}
			}
		}
	}
	check(`"open"`, "null", `"confirmed"`)
	key := uuid.NewString()
	in := finance.ReasonRequest{ExpectedRevision: d.Revision, Reason: "Source reviewed."}
	f.journal.failStage = "applied"
	if _, err := f.store.ReviewDispute(f.ctx, sa, d.ID, key, in); !errors.Is(err, checkout.ErrPending) {
		t.Fatal("review receipt was not held", err)
	}
	check(`"open"`, "null", `"pending"`)
	f.journal.failStage = ""
	if _, err := f.store.ReviewDispute(f.ctx, sa, d.ID, key, in); err != nil {
		t.Fatal(err)
	}
	check(`"reviewed"`, `"Source reviewed."`, `"confirmed"`)
}

func TestDisposableReportSettlementWirePreservesPendingAndExactUnknowns(t *testing.T) {
	f, sa := reportFixture(t)
	id := requestReport(t, f, sa)
	c := reportCollection()
	c.Settlements[0].FeesPaise = math.MaxInt64
	c.Settlements[0].FeeTaxPaise = math.MaxInt64
	if err := f.store.RecordReconciliation(f.ctx, id, c); err != nil {
		t.Fatal(err)
	}
	page, err := f.store.Settlements(f.ctx, sa, 10, "")
	if err != nil || len(page.Settlements) != 1 {
		t.Fatal(page, err)
	}
	raw, err := json.Marshal(page)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Settlements []map[string]json.RawMessage `json:"settlements"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil || len(wire.Settlements) != 1 {
		t.Fatal("invalid settlement page", err)
	}
	for key, want := range map[string]string{"reconciliation_status": `"pending"`, "fees_paise": `"9223372036854775807"`, "fee_tax_paise": `"9223372036854775807"`, "currency": "null", "gross_paise": "null", "net_paise": "null", "bank_reference": "null", "settled_at": "null"} {
		if got := string(wire.Settlements[0][key]); got != want {
			t.Errorf("wire %s = %s, want %s", key, got, want)
		}
	}
	report, err := f.store.Reconciliation(f.ctx, sa, c.Date)
	if err != nil || report.Status != "held" {
		t.Fatal("window uncertainty lost", report, err)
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
