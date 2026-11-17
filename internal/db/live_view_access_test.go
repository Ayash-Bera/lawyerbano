package db_test

import (
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/google/uuid"
)

func TestDisposableLiveViewsPurchasedScope(t *testing.T) {
	f := newRegistrationFixture(t)
	r := db.NewLiveRepository(f.store)
	c, err := r.Class(f.ctx, f.session, f.class)
	if err != nil || c.ID != f.class || !c.AllowedActions.Join || c.AllowedActions.Start || c.AllowedActions.Teach || c.Capacity.EntitledStudents == nil || *c.Capacity.EntitledStudents != 1 || c.Capacity.Status != "ready" {
		t.Fatal("current purchased metadata/admission", c, err)
	}
	page, err := r.Classes(f.ctx, f.session, scheduling.ClassFilter{Limit: 20})
	if err != nil || len(page.Classes) != 1 || page.Classes[0].ID != f.class {
		t.Fatal("purchased list", page, err)
	}
	host, err := f.store.Host(f.ctx, f.sa, c.HostAccountID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.SetHostReadiness(f.ctx, f.sa, uuid.NewString(), host.ID, scheduling.HostReadiness{ExpectedRevision: host.Revision, PurchasedCapacity: 2, StorageAvailable: true, ObservedAt: time.Now().UTC(), ApprovalReference: "synthetic-approved", Reason: "Synthetic capacity warning"}); err != nil {
		t.Fatal(err)
	}
	if c, err = r.Class(f.ctx, f.session, f.class); err != nil || c.Capacity.EntitledStudents == nil || *c.Capacity.EntitledStudents != 1 || c.Capacity.Status != "insufficient" || !c.AllowedActions.Join {
		t.Fatal("capacity warning changed current admission", c, err)
	}
	foreign := f.actor(t, "student")
	if got, err := r.Class(f.ctx, foreign, f.class); !errors.Is(err, live.ErrNotFound) || got.ID != "" {
		t.Fatal("foreign class", got, err)
	}
	page, err = r.Classes(f.ctx, foreign, scheduling.ClassFilter{Limit: 20})
	if err != nil || page.Classes == nil || len(page.Classes) != 0 || page.NextCursor != nil {
		t.Fatal("foreign list", page, err)
	}
	if _, err = r.StaffClasses(f.ctx, f.session, scheduling.ClassFilter{Limit: 20}); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("student staff inventory", err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.batches SET published=false WHERE id=$1", f.request.BatchID); err != nil {
		t.Fatal(err)
	}
	if c, err = r.Class(f.ctx, f.session, f.class); !errors.Is(err, live.ErrNotFound) || c.ID != "" {
		t.Fatal("unpublished learning scope", c, err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", f.session.Account.ID); err != nil {
		t.Fatal(err)
	}
	if c, err = r.Class(f.ctx, f.session, f.class); err == nil || errors.Is(err, live.ErrNotFound) || c.ID != "" {
		t.Fatal("blocked authentication hidden as foreign", c, err)
	}
	if c, err = r.Class(f.ctx, f.session, uuid.NewString()); err == nil || errors.Is(err, live.ErrNotFound) || c.ID != "" {
		t.Fatal("unknown resource masked blocked authentication", c, err)
	}
	if c, err = r.Class(f.ctx, f.sa, f.class); err != nil || c.Capacity.EntitledStudents == nil || *c.Capacity.EntitledStudents != 1 {
		t.Fatal("potential turnout incorrectly depends on publication or current login", c, err)
	}
}

func TestDisposableLiveViewsPurchasedOutsideWindowAndRevoked(t *testing.T) {
	f := newRegistrationFixture(t)
	r := db.NewLiveRepository(f.store)
	current, err := r.Class(f.ctx, f.sa, f.class)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Truncate(time.Minute).Add(3 * time.Hour)
	change := scheduling.Change{OperationID: uuid.NewString(), Kind: "create", BatchID: f.request.BatchID, Reason: "Future purchased metadata", Proposal: scheduling.Proposal{Title: "Future class", StartsAt: start, EndsAt: start.Add(time.Hour), HostAccountID: current.HostAccountID, InstructorID: current.InstructorID}}
	if _, err = f.store.ScheduleChange(f.ctx, f.sa, change); err != nil {
		t.Fatal(err)
	}
	c, err := r.Class(f.ctx, f.session, change.OperationID)
	if err != nil || c.ID != change.OperationID || c.State != scheduling.Provisioning || c.AllowedActions != (scheduling.Actions{}) {
		t.Fatal("future non-admissible purchase metadata", c, err)
	}
	observation := capturedObservation(f.order)
	observation.Payment.Status = "refunded"
	observation.Payment.AmountRefundedPaise = f.order.Order.Quote.TotalPaise
	observation.ProcessedRefundPaise = f.order.Order.Quote.TotalPaise
	observation.Refunds = []payments.ProviderRefund{{ID: "rfnd_view_full", PaymentID: observation.Payment.ID, Status: "processed", Total: payments.Money{AmountPaise: f.order.Order.Quote.TotalPaise, Currency: "INR"}, CreatedAt: time.Now().UTC()}}
	if err = f.financeFixture.store.Observe(f.ctx, f.order.Order.ID, observation); err != nil {
		t.Fatal("processed full refund", err)
	}
	if c, err = r.Class(f.ctx, f.session, f.class); !errors.Is(err, live.ErrNotFound) || c.ID != "" {
		t.Fatal("revoked purchase metadata", c, err)
	}
	page, err := r.Classes(f.ctx, f.session, scheduling.ClassFilter{Limit: 20})
	if err != nil || page.Classes == nil || len(page.Classes) != 0 {
		t.Fatal("revoked purchase list", page, err)
	}
	if c, err = r.Class(f.ctx, f.sa, f.class); err != nil || c.Capacity.EntitledStudents == nil || *c.Capacity.EntitledStudents != 0 {
		t.Fatal("revoked purchase remained in potential turnout", c, err)
	}
}

func TestDisposableLiveViewsCorruptPurchaseHolds(t *testing.T) {
	f := newRegistrationFixture(t)
	r := db.NewLiveRepository(f.store)
	f.financeFixture.journal.mu.Lock()
	for key := range f.financeFixture.journal.records {
		delete(f.financeFixture.journal.records, key)
		break
	}
	f.financeFixture.journal.mu.Unlock()
	if c, err := r.Class(f.ctx, f.session, f.class); !errors.Is(err, live.ErrRecovery) || c.ID != "" {
		t.Fatal("unproved financial scope", c, err)
	}
	if page, err := r.Classes(f.ctx, f.session, scheduling.ClassFilter{Limit: 20}); !errors.Is(err, live.ErrRecovery) || len(page.Classes) != 0 || page.NextCursor != nil {
		t.Fatal("partial scoped page on corrupt evidence", page, err)
	}
	c, err := r.Class(f.ctx, f.sa, f.class)
	if err != nil || c.ID != f.class || c.AllowedActions != (scheduling.Actions{}) || c.Capacity.EntitledStudents != nil || c.Capacity.Status != "unknown" {
		t.Fatal("current staff recovery metadata", c, err)
	}
}
