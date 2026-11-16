package db_test

import (
	"errors"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/google/uuid"
)

func TestDisposableDocumentReadAuthorization(t *testing.T) {
	f := newFinanceFixture(t)
	other := f.actor(t, "student")
	admin := f.actor(t, "admin")
	sa := f.actor(t, "super_admin")
	o := f.captured(t)
	d := f.invoiceDocument(t, o.Order.ID)
	for _, read := range []func() error{
		func() error { _, e := f.store.Document(f.ctx, other, d.ID); return e },
		func() error { _, e := f.store.Documents(f.ctx, other, o.Order.ID, 10, ""); return e },
	} {
		if err := read(); !errors.Is(err, checkout.ErrNotFound) {
			t.Fatal("foreign read", err)
		}
	}
	if page, err := f.store.StaffDocuments(f.ctx, admin, 10, ""); err != nil || len(page.Documents) != 1 {
		t.Fatal(page, err)
	}
	if _, err := f.store.StaffDocuments(f.ctx, other, 10, ""); err == nil {
		t.Fatal("student staff list")
	}
	if _, err := f.store.RequestDocumentRender(f.ctx, admin, d.ID, uuid.NewString(), finance.RevisionRequest{ExpectedRevision: 1}); err == nil {
		t.Fatal("admin rendered")
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET role='instructor' WHERE id=$1", f.session.Account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Document(f.ctx, f.session, d.ID); err != nil {
		t.Fatal("owner role change", err)
	}
	for _, cursor := range []string{"bad", "00000000-0000-0000-0000-000000000000", "AAAAAAAA-BBBB-4CCC-8DDD-EEEEEEEEEEEE"} {
		if _, err := f.store.StaffDocuments(f.ctx, sa, 10, cursor); !errors.Is(err, checkout.ErrValidation) {
			t.Fatal(cursor, err)
		}
	}
	page, err := f.store.Documents(f.ctx, f.session, o.Order.ID, 10, "ffffffff-ffff-4fff-bfff-ffffffffffff")
	if err != nil || page.Documents == nil || len(page.Documents) != 0 {
		t.Fatal(page, err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", f.session.Account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.Document(f.ctx, f.session, d.ID); err == nil {
		t.Fatal("blocked owner")
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.identity_security SET checked_at=clock_timestamp()-interval '6 minutes' WHERE subject=$1", admin.Key.Subject); err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.StaffDocuments(f.ctx, admin, 10, ""); err == nil {
		t.Fatal("stale staff")
	}
}
