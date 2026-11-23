package db

import (
	"context"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/jackc/pgx/v5"
)

func (s *AttendanceStore) GetOwnBatches(ctx context.Context, session identity.Session, q attendance.Query) (attendance.HistoricalBatches, error) {
	if !canonicalID(session.Account.ID) || q.Validate() != nil {
		return attendance.HistoricalBatches{}, attendance.ErrValidation
	}
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return attendance.HistoricalBatches{}, err
	}
	out, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (attendance.HistoricalBatches, error) {
		out := attendance.HistoricalBatches{Items: []attendance.HistoricalBatch{}}
		if err := s.readStart(ctx, tx, session, p); err != nil {
			return out, err
		}
		a, _, err := s.access.browserActor(ctx, tx, session, "student")
		if err != nil {
			return out, err
		}
		inventory, err := attendanceCapturedRosterAt(ctx, tx, "", a.ID)
		if err != nil {
			return out, err
		}
		roster, err := tx.Query(ctx, "SELECT order_id,batch_id,payment_id,purchase_confirmed_at FROM app.purchase_enrollments WHERE student_id=$1 ORDER BY order_id LIMIT 501", a.ID)
		if err != nil {
			return out, err
		}
		count := 0
		for roster.Next() {
			var actual attendance.EnrollmentRef
			if err = roster.Scan(&actual.OrderID, &actual.BatchID, &actual.CaptureID, &actual.PurchasedAt); err != nil {
				roster.Close()
				return out, err
			}
			expected, found := inventory[actual.OrderID]
			if !found || expected.BatchID != actual.BatchID || expected.CaptureID != actual.CaptureID || !expected.PurchasedAt.Equal(actual.PurchasedAt) {
				roster.Close()
				return out, live.ErrRecovery
			}
			count++
		}
		err = roster.Err()
		roster.Close()
		if err != nil {
			return out, err
		}
		if count != len(inventory) {
			return out, live.ErrRecovery
		}
		rows, err := tx.Query(ctx, `SELECT b.id,c.title,b.title FROM app.purchase_enrollments e
 JOIN app.batches b ON b.id=e.batch_id JOIN app.courses c ON c.id=b.course_id
 WHERE e.student_id=$1 AND ($2='' OR b.id>NULLIF($2,'')::uuid) ORDER BY b.id LIMIT $3`, a.ID, q.After, q.Limit+1)
		if err != nil {
			return out, err
		}
		for rows.Next() {
			var b attendance.HistoricalBatch
			if err = rows.Scan(&b.BatchID, &b.CourseTitle, &b.BatchTitle); err != nil {
				rows.Close()
				return out, err
			}
			out.Items = append(out.Items, b)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return out, err
		}
		if len(out.Items) > q.Limit {
			next := out.Items[q.Limit-1].BatchID
			out.NextCursor = &next
			out.Items = out.Items[:q.Limit]
		}
		for _, batch := range out.Items {
			es, err := s.historicalEnrollmentsAt(ctx, tx, batch.BatchID, a.ID)
			if err != nil {
				return out, err
			}
			if len(es) != 1 {
				return out, live.ErrRecovery
			}
		}
		_, _, err = s.access.browserActor(ctx, tx, session, "student")
		return out, err
	})
	return out, attendanceError(err)
}
