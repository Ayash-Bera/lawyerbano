package db

import (
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
)

func TestDisposableCourseworkExpiredPurchaseNavigation(t *testing.T) {
	f := newCapacityFixture(t)
	order := f.purchase(t, f.student)
	f.historicalPurchase(t, order.Order.ID, time.Now().UTC().AddDate(-6, 0, 0).Truncate(time.Microsecond))
	store := NewCourseworkStore(f.store.pool, f.store.accounts, f.pay)
	page, err := store.Batches(f.ctx, f.student, "", 20)
	if err != nil || len(page.Batches) != 1 || page.Batches[0].ID != f.batch || page.Batches[0].AccessState != "expired" || page.Batches[0].CanUpload {
		t.Fatal("verified expired purchase navigation", page, err)
	}
	if _, err = store.Materials(f.ctx, f.student, f.batch, "", 20); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("listing granted expired resource access", err)
	}
}
