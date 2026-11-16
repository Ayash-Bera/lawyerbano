package db_test

import (
	"errors"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
)

func TestDisposableDisputeAccessMultipleHoldsAndRefundPrecedence(t *testing.T) {
	for _, refund := range []bool{false, true} {
		t.Run(map[bool]string{false: "release", true: "processed refund"}[refund], func(t *testing.T) {
			f, sa := reportFixture(t)
			order := f.captured(t)
			c := reportCollection()
			c.Disputes[0].PaymentID = "pay_local"
			c.Disputes[0].Total = payments.Money{AmountPaise: order.Order.Quote.TotalPaise, Currency: "INR"}
			second := c.Disputes[0]
			second.ID = "disp_second"
			c.Disputes = append(c.Disputes, second)
			if err := f.store.RecordReconciliation(f.ctx, requestReport(t, f, sa), c); err != nil {
				t.Fatal(err)
			}
			page, err := f.store.Disputes(f.ctx, sa, 10, "")
			if err != nil || len(page.Disputes) != 2 {
				t.Fatal(page, err)
			}
			before, err := f.store.Order(f.ctx, f.session, order.Order.ID)
			if err != nil {
				t.Fatal(err)
			}
			admin := f.actor(t, "admin")
			in := finance.DisputeAccessRequest{ExpectedRevision: 1, Decision: "suspend", Reason: "Local reviewed case"}
			if _, err = f.store.ChangeDisputeAccess(f.ctx, admin, page.Disputes[0].ID, uuid.NewString(), in); !errors.Is(err, identity.ErrForbidden) {
				t.Fatal("admin changed access", err)
			}
			for _, d := range page.Disputes {
				key := uuid.NewString()
				for range 2 {
					if op, err := f.store.ChangeDisputeAccess(f.ctx, sa, d.ID, key, in); err != nil || op.Status != "confirmed" {
						t.Fatal(op, err)
					}
				}
			}
			if err = f.store.Observe(f.ctx, order.Order.ID, capturedObservation(order)); err != nil {
				t.Fatal(err)
			}
			held, err := f.store.Order(f.ctx, f.session, order.Order.ID)
			if err != nil || !held.State.Access.DisputeSuspended || held.State.Access.EnrollmentState != "suspended" {
				t.Fatal(held.State, err)
			}
			if refund {
				v := capturedObservation(order)
				v.Payment.AmountRefundedPaise = v.Payment.Total.AmountPaise
				v.ProcessedRefundPaise = v.Payment.Total.AmountPaise
				v.Refunds = []payments.ProviderRefund{{ID: "rfnd_external_full", PaymentID: v.Payment.ID, Status: "processed", Total: v.Payment.Total}}
				if err = f.store.Observe(f.ctx, order.Order.ID, v); err != nil {
					t.Fatal(err)
				}
			}
			in.ExpectedRevision, in.Decision = 2, "release_suspension"
			for i, d := range page.Disputes {
				if _, err = f.store.ChangeDisputeAccess(f.ctx, sa, d.ID, uuid.NewString(), in); err != nil {
					t.Fatal(err)
				}
				got, err := f.store.Order(f.ctx, f.session, order.Order.ID)
				if err != nil {
					t.Fatal(err)
				}
				want := "active"
				if i == 0 {
					want = "suspended"
				}
				if refund {
					want = "revoked"
				}
				if string(got.State.Access.EnrollmentState) != want || got.State.Financial.PurchaseConfirmedAt != before.State.Financial.PurchaseConfirmedAt {
					t.Fatal("release changed unrelated facts", got.State, want)
				}
			}
			var count int
			if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.finance_dispute_access").Scan(&count); err != nil || count != 4 {
				t.Fatal(count, err)
			}
			if err = f.store.CheckHistory(f.ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDisposableDisputeAccessReceiptAndCurrentAuthority(t *testing.T) {
	for _, mode := range []string{"authority", "applied"} {
		t.Run(mode, func(t *testing.T) {
			f, sa := reportFixture(t)
			o := f.captured(t)
			c := reportCollection()
			c.Disputes[0].PaymentID = "pay_local"
			c.Disputes[0].Total = payments.Money{AmountPaise: o.Order.Quote.TotalPaise, Currency: "INR"}
			if err := f.store.RecordReconciliation(f.ctx, requestReport(t, f, sa), c); err != nil {
				t.Fatal(err)
			}
			page, err := f.store.Disputes(f.ctx, sa, 10, "")
			if err != nil || len(page.Disputes) != 1 {
				t.Fatal(page, err)
			}
			d := page.Disputes[0]
			if mode == "authority" {
				f.journal.hook = func(e recovery.Evidence) {
					if e.Kind == "dispute_access" && e.Stage == "intent" {
						f.journal.hook = nil
						if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET role='admin' WHERE id=$1", sa.Account.ID); err != nil {
							t.Fatal(err)
						}
					}
				}
			} else {
				f.journal.failStage = "applied"
			}
			_, err = f.store.ChangeDisputeAccess(f.ctx, sa, d.ID, uuid.NewString(), finance.DisputeAccessRequest{ExpectedRevision: d.Revision, Decision: "suspend", Reason: "Reviewed case"})
			var held bool
			var count int
			if e := f.pool.QueryRow(f.ctx, "SELECT access_suspended FROM app.finance_disputes WHERE id=$1", d.ID).Scan(&held); e != nil {
				t.Fatal(e)
			}
			if e := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.finance_dispute_access").Scan(&count); e != nil {
				t.Fatal(e)
			}
			if mode == "authority" {
				if err == nil || held || count != 0 {
					t.Fatal("late authority loss applied", err, held, count)
				}
				return
			}
			if !errors.Is(err, checkout.ErrPending) || !held || count != 1 {
				t.Fatal(err, held, count)
			}
			if err = f.store.CheckHistory(f.ctx); err == nil {
				t.Fatal("unconfirmed decision history accepted")
			}
			f.journal.failStage = ""
			if err = f.store.ReconcileFinancial(f.ctx); err != nil {
				t.Fatal(err)
			}
			if err = f.store.CheckHistory(f.ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}
