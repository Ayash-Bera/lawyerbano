package db

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/jackc/pgx/v5"
)

type AttendanceQueue struct{ store *AttendanceStore }

func NewAttendanceQueue(store *AttendanceStore) *AttendanceQueue { return &AttendanceQueue{store} }

func (q *AttendanceQueue) Next(ctx context.Context) (*jobs.Message, error) {
	if ctx == nil || q == nil || !q.store.ready() {
		return nil, attendance.ErrUnavailable
	}
	var id int64
	var count int
	var raw []byte
	err := q.store.pool.QueryRow(ctx, "SELECT msg_id,read_count,message FROM app.read_attendance_job()").Scan(&id, &count, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	msg := jobs.Message{ID: id, ReadCount: count}
	var body map[string]json.RawMessage
	if json.Unmarshal(raw, &body) != nil || len(body) != 2 || json.Unmarshal(body["kind"], &msg.Kind) != nil || json.Unmarshal(body["operation_key"], &msg.OperationKey) != nil || msg.Kind != attendance.WorkKind || !canonicalID(msg.OperationKey) {
		return &msg, jobs.ErrInvalidContract
	}
	return &msg, nil
}
func (q *AttendanceQueue) Archive(ctx context.Context, msg jobs.Message) error {
	return q.finish(ctx, msg, "", true)
}
func (q *AttendanceQueue) Fail(ctx context.Context, msg jobs.Message, reason string, terminal bool) error {
	if reason == "" || len(reason) > 100 {
		return jobs.ErrInvalidContract
	}
	return q.finish(ctx, msg, reason, terminal)
}
func (q *AttendanceQueue) finish(ctx context.Context, msg jobs.Message, reason string, terminal bool) error {
	if ctx == nil || q == nil || !q.store.ready() || msg.Kind != attendance.WorkKind || !canonicalID(msg.OperationKey) {
		return jobs.ErrInvalidContract
	}
	p, err := q.store.proof(ctx, "", "")
	if err != nil {
		return err
	}
	return withTxErr(ctx, q.store.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := q.store.check(ctx, tx, p); err != nil {
			return err
		}
		w, err := q.store.workAt(ctx, tx, msg.OperationKey)
		if err != nil {
			return err
		}
		if reason == "" {
			var operation string
			if err = tx.QueryRow(ctx, "SELECT operation_id FROM app.attendance_pages WHERE task_id=$1", w.Task.ID).Scan(&operation); err != nil {
				return err
			}
			page, err := q.store.pageCommitAt(ctx, tx, operation)
			if err != nil {
				return err
			}
			if page.Task != w.Task {
				return attendance.ErrConflict
			}
			if page.Next != nil {
				if _, err = q.store.workAt(ctx, tx, page.Next.ID); err != nil {
					return err
				}
				var dispatched bool
				if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.attendance_task_state WHERE task_id=$1 AND message_id IS NOT NULL)", page.Next.ID).Scan(&dispatched); err != nil {
					return err
				}
				if !dispatched {
					return attendance.ErrIncomplete
				}
			} else {
				if _, _, err = q.store.sealedScanAt(ctx, tx, w.Task.ScanID); err != nil {
					return err
				}
				operation, err = attendanceStepAt(ctx, tx, scheduleKey("attendance-publish", w.Task.ScanID, w.Task.ScanID), "attendance_publish", "class", w.Start.Episode.Class.ClassID)
				if err != nil {
					return err
				}
				publication, _, err := q.store.publicationAt(ctx, tx, operation)
				if err != nil {
					return err
				}
				source, _, err := q.store.manifestAt(ctx, tx, publication.ManifestID)
				if err != nil {
					return err
				}
				if source.Scan.ID != w.Task.ScanID {
					return attendance.ErrConflict
				}
			}
		}
		var ok bool
		if err = tx.QueryRow(ctx, "SELECT app.finish_attendance_delivery($1,$2,$3,$4,$5)", msg.ID, msg.ReadCount, msg.OperationKey, terminal, reason).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return ErrStaleAttempt
		}
		return nil
	})
}

type attendanceDeliveryKey struct{}
type attendanceDelivery struct {
	message  jobs.Message
	deadline time.Time
}

func (s *AttendanceStore) DeliveryDeadline(ctx context.Context, msg jobs.Message) (time.Time, error) {
	if ctx == nil || !s.ready() || msg.Kind != attendance.WorkKind || msg.ID < 1 || msg.ReadCount < 1 || msg.ReadCount > attendance.MaxPageDeliveries || !canonicalID(msg.OperationKey) {
		return time.Time{}, jobs.ErrInvalidContract
	}
	var deadline *time.Time
	if err := s.pool.QueryRow(ctx, "SELECT app.attendance_delivery_deadline($1,$2,$3)", msg.ID, msg.ReadCount, msg.OperationKey).Scan(&deadline); err != nil {
		return time.Time{}, err
	}
	if deadline == nil || !deadline.After(time.Now()) {
		return time.Time{}, ErrStaleAttempt
	}
	return deadline.UTC(), nil
}

func (s *AttendanceStore) beginAttendanceDelivery(ctx context.Context, msg jobs.Message) (context.Context, error) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return nil, ErrStaleAttempt
	}
	original, err := s.DeliveryDeadline(ctx, msg)
	if err != nil {
		return nil, err
	}
	if deadline.After(original) {
		return nil, ErrStaleAttempt
	}
	var lease *time.Time
	if err = s.pool.QueryRow(ctx, "SELECT app.claim_attendance_delivery($1,$2,$3)", msg.ID, msg.ReadCount, msg.OperationKey).Scan(&lease); err != nil {
		return nil, err
	}
	if lease == nil || deadline.After(*lease) {
		return nil, ErrStaleAttempt
	}
	return context.WithValue(ctx, attendanceDeliveryKey{}, attendanceDelivery{msg, original}), nil
}
func checkAttendanceDelivery(ctx context.Context, tx pgx.Tx, task string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	d, ok := ctx.Value(attendanceDeliveryKey{}).(attendanceDelivery)
	deadline, bounded := ctx.Deadline()
	if !ok || !bounded || d.message.OperationKey != task || d.message.Kind != attendance.WorkKind || deadline.After(d.deadline) || !time.Now().Before(d.deadline) {
		return ErrStaleAttempt
	}
	var valid bool
	if err := tx.QueryRow(ctx, "SELECT app.check_attendance_delivery($1,$2,$3)", d.message.ID, d.message.ReadCount, task).Scan(&valid); err != nil {
		return err
	}
	if !valid {
		return ErrStaleAttempt
	}
	return nil
}
