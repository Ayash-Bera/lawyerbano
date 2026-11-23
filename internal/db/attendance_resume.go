package db

import (
	"context"
	"errors"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/jackc/pgx/v5"
)

type attendanceResumeStep struct{ base, kind, resourceKind, resource string }

// Routing may inspect unverified rows; the selected operation still undergoes full history verification.
func attendancePendingStepAt(ctx context.Context, tx pgx.Tx, steps ...attendanceResumeStep) (string, error) {
	var id string
	err := tx.QueryRow(ctx, "SELECT id FROM app.live_operations WHERE state<>'confirmed' ORDER BY id LIMIT 1").Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	for _, step := range steps {
		current, err := attendanceStepAt(ctx, tx, step.base, step.kind, step.resourceKind, step.resource)
		if err != nil {
			return "", err
		}
		if current == id {
			return id, nil
		}
	}
	return "", live.ErrRecovery
}

func (s *AttendanceStore) pendingAttendanceWork(ctx context.Context, task string) (string, error) {
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (string, error) {
		var scan, class string
		if err := tx.QueryRow(ctx, "SELECT t.scan_id,e.class_id FROM app.attendance_tasks t JOIN app.attendance_episodes e ON e.id=t.episode_id WHERE t.id=$1", task).Scan(&scan, &class); err != nil {
			return "", err
		}
		return attendancePendingStepAt(ctx, tx,
			attendanceResumeStep{scheduleKey("attendance-page", task, task), "attendance_page", "attendance_task", task},
			attendanceResumeStep{scheduleKey("attendance-seal", scan, scan), "attendance_seal", "attendance_scan", scan},
			attendanceResumeStep{scheduleKey("attendance-publish", scan, scan), "attendance_publish", "class", class})
	})
}
