package db_test

import (
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/google/uuid"
)

func TestDisposableCourseworkPurchasedBatchNavigation(t *testing.T) {
	f := newFinanceFixture(t)
	f.captured(t)
	store := db.NewCourseworkStore(f.pool, f.accounts, f.store)
	page, err := store.Batches(f.ctx, f.session, "", 20)
	if err != nil || len(page.Batches) != 1 || page.Batches[0].ID != f.request.BatchID || page.Batches[0].AccessState != "active" || page.Batches[0].CanUpload {
		t.Fatal("current purchased scope", page, err)
	}
	foreign := f.actor(t, "student")
	page, err = store.Batches(f.ctx, foreign, "", 20)
	if err != nil || len(page.Batches) != 0 {
		t.Fatal("foreign purchase listed", page, err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.batches SET published=false WHERE id=$1", f.request.BatchID); err != nil {
		t.Fatal(err)
	}
	page, err = store.Batches(f.ctx, f.session, "", 20)
	if err != nil || len(page.Batches) != 1 || page.Batches[0].AccessState != "unavailable" {
		t.Fatal("hidden batch retained active navigation", page, err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.purchase_enrollments SET purchase_confirmed_at=clock_timestamp()-interval '6 years',access_expires_at=clock_timestamp()-interval '1 minute' WHERE student_id=$1", f.session.Account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Batches(f.ctx, f.session, "", 20); err == nil {
		t.Fatal("expired label bypassed purchase proof")
	}
}

func TestDisposableCourseworkAssignedBatchNavigation(t *testing.T) {
	f := exportFixture(t)
	actor := f.actor(t, "instructor")
	store := db.NewCourseworkStore(f.pool, f.accounts, f.store)
	page, err := store.Batches(f.ctx, actor, "", 20)
	if err != nil || len(page.Batches) != 0 {
		t.Fatal("unassigned scope", page, err)
	}
	var course string
	var revision uint64
	if err = f.pool.QueryRow(f.ctx, "SELECT c.id,c.revision FROM app.courses c JOIN app.batches b ON b.course_id=c.id WHERE b.id=$1", f.request.BatchID).Scan(&course, &revision); err != nil {
		t.Fatal(err)
	}
	operation := uuid.NewString()
	_, err = f.accounts.CatalogueChange(f.ctx, f.session, catalog.Change{OperationID: operation, Kind: "assignment_create", CourseID: course, ExpectedRevision: revision, Reason: "Batch navigation fixture", Assignment: catalog.InstructorAssignment{AccountID: actor.Account.ID, Scope: models.Scope{Kind: "batch", ID: f.request.BatchID}, StartsAt: time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)}})
	if err != nil {
		t.Fatal(err)
	}
	page, err = store.Batches(f.ctx, actor, "", 20)
	if err != nil || len(page.Batches) != 1 || page.Batches[0].ID != f.request.BatchID || page.Batches[0].AccessState != "assigned" || !page.Batches[0].CanUpload {
		t.Fatal("current assigned scope", page, err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.instructor_assignments SET revoked_at=clock_timestamp() WHERE id=$1", operation); err != nil {
		t.Fatal(err)
	}
	page, err = store.Batches(f.ctx, actor, "", 20)
	if err != nil || len(page.Batches) != 0 {
		t.Fatal("revoked assignment remained listed", page, err)
	}
}
