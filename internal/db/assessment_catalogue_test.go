package db_test

import (
	"reflect"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/db"
)

func TestAssessmentCatalogueVerifiedHistory(t *testing.T) {
	f := newAssessmentFixture(t)
	catalogue := db.NewAssessmentCatalogue(f.pool, f.api)
	want, err := f.api.Offers(f.ctx)
	if err != nil || len(want) != 2 {
		t.Fatal("published fixture", want, err)
	}
	got, err := catalogue.Offers(f.ctx)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatal("verified catalogue changed", got, err)
	}
	if _, err := db.NewAssessmentCatalogue(f.pool, nil).Offers(f.ctx); err == nil {
		t.Fatal("populated catalogue without proof accepted")
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=true"); err != nil {
		t.Fatal(err)
	}
	if _, err := catalogue.Offers(f.ctx); err == nil {
		t.Fatal("held catalogue accepted")
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=false"); err != nil {
		t.Fatal(err)
	}
	f.journal.mu.Lock()
	f.journal.records["unmatched-fixture"] = "{}"
	f.journal.mu.Unlock()
	if _, err := catalogue.Offers(f.ctx); err == nil {
		t.Fatal("unverified financial history accepted")
	}
}
