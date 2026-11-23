package db_test

import (
	"errors"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
)

func TestDisposableAttendanceHistoricalReads(t *testing.T) {
	f := newRegistrationFixture(t)
	s := db.NewAttendanceStore(f.pool, f.accounts, f.financeFixture.store, f.store, nil)
	row, err := s.GetOwnClass(f.ctx, f.session, f.class)
	if err != nil || row.Status != attendance.PendingReview || row.Final || row.EvaluationID != nil || row.EnrollmentID != f.order.Order.ID || row.StudentName != "" {
		t.Fatal("own unreconciled historical attendance", row, err)
	}
	page, err := s.GetOwnBatch(f.ctx, f.session, f.request.BatchID, attendance.Query{Limit: 20})
	if err != nil || len(page.Items) != 1 || page.Items[0].ClassID != f.class {
		t.Fatal("own historical batch", page, err)
	}
	if _, err = s.GetOwnClass(f.ctx, f.actor(t, "student"), f.class); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("foreign purchase admitted", err)
	}
	if _, err = s.GetStaffClass(f.ctx, f.actor(t, "instructor"), f.class, attendance.Query{Limit: 20}); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("unassigned roster admitted", err)
	}
	for _, actor := range []identity.Session{f.sa, f.actor(t, "admin")} {
		staff, err := s.GetStaffClass(f.ctx, actor, f.class, attendance.Query{Limit: 20})
		if err != nil || len(staff.Items) != 1 || staff.Items[0].StudentName == "" {
			t.Fatal("authorized roster", staff, err)
		}
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.purchase_enrollments SET state='revoked' WHERE student_id=$1 AND batch_id=$2", f.session.Account.ID, f.request.BatchID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.GetOwnClass(f.ctx, f.session, f.class); err != nil {
		t.Fatal("current access projection erased original purchase", err)
	}
	if _, err = f.owner.Exec(f.ctx, "DELETE FROM app.purchase_enrollments WHERE order_id=$1", f.order.Order.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.GetOwnClass(f.ctx, f.session, f.class); !errors.Is(err, live.ErrRecovery) {
		t.Fatal("missing captured enrollment was treated as a complete roster", err)
	}
	if _, err = s.GetOwnBatches(f.ctx, f.session, attendance.Query{Limit: 20}); !errors.Is(err, live.ErrRecovery) {
		t.Fatal("historical chooser silently omitted a captured batch", err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET revoked=true WHERE id=$1", f.session.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.GetOwnClass(f.ctx, f.session, f.class); err == nil {
		t.Fatal("revoked session read private attendance")
	}
}
