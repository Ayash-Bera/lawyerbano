package db

import (
	"bytes"
	"context"
	"fmt"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/jackc/pgx/v5"
)

func attendanceStepAt(ctx context.Context, tx pgx.Tx, base, kind, resourceKind, resource string) (string, error) {
	chain, err := liveEvidenceChainAt(ctx, tx, base, kind, resourceKind, resource)
	if err != nil {
		return "", err
	}
	if len(chain.Operations) > 2 || len(chain.Operations) == 2 && chain.Operations[1].ID != chain.ID {
		return "", attendance.ErrUnavailable
	}
	return chain.ID, nil
}

func (s *AttendanceStore) workAuthority(ctx context.Context, tx pgx.Tx, w attendanceWork, learning learningProof) (live.Authority, error) {
	if err := s.checkLearning(ctx, tx, learning); err != nil {
		return live.Authority{}, fmt.Errorf("attendance work learning authority: %w", err)
	}
	fresh, err := s.workAt(ctx, tx, w.Task.ID)
	if err != nil {
		return live.Authority{}, fmt.Errorf("attendance retained work: %w", err)
	}
	if !bytes.Equal(scheduleJSON(fresh), scheduleJSON(w)) {
		return live.Authority{}, live.ErrRecovery
	}
	e := w.Start.Episode
	var generation int
	if err = tx.QueryRow(ctx, "SELECT max(generation) FROM app.attendance_scans WHERE episode_id=$1", e.ID).Scan(&generation); err != nil {
		return live.Authority{}, err
	}
	if generation != w.Start.Scan.Generation {
		return live.Authority{}, attendance.ErrConflict
	}
	if s.access.options.ProviderAccountID == "" || s.access.options.ProviderAccountID != e.Class.Occurrence.AccountID {
		return live.Authority{}, attendance.ErrUnavailable
	}
	r, err := scheduleRequestAt(ctx, tx, e.Class.Schedule.OperationID)
	if err != nil {
		return live.Authority{}, err
	}
	if err = scheduleLocks(ctx, tx, "class:"+e.Class.ClassID, "attendance-task:"+w.Task.ID); err != nil {
		return live.Authority{}, err
	}
	if err = checkAttendanceDelivery(ctx, tx, w.Task.ID); err != nil {
		return live.Authority{}, err
	}
	source, err := s.sourceAt(ctx, tx, e.Class.ClassID, e.SourceEpoch)
	if err != nil {
		return live.Authority{}, fmt.Errorf("attendance current source: %w", err)
	}
	digest, err := attendance.ManifestDigest(source)
	if err != nil {
		return live.Authority{}, err
	}
	if digest != e.InventorySHA256 || !bytes.Equal(scheduleJSON(source.Class), scheduleJSON(e.Class)) {
		return live.Authority{}, live.ErrConflict
	}
	now, err := scheduleClock(ctx, tx)
	if err != nil {
		return live.Authority{}, err
	}
	if !now.Before(e.StartedAt.Add(attendance.EpisodeTimeout)) || !now.Before(w.Start.Scan.StartedAt.Add(attendance.ScanTimeout)) {
		return live.Authority{}, attendance.ErrIncomplete
	}
	return r.Mutation.Work.Authority, nil
}

func (s *AttendanceStore) freezePage(ctx context.Context, w attendanceWork, operation string, got live.AttendanceReportPage) (live.AttendanceReportPage, error) {
	if s.cipher == nil {
		return got, attendance.ErrUnavailable
	}
	got.RequestedAt = got.RequestedAt.UTC().Truncate(time.Microsecond)
	got.ReceivedAt = got.ReceivedAt.UTC().Truncate(time.Microsecond)
	decoded, err := live.DecodeAttendanceReport(got.Raw, w.Start.Scan.Source, w.Cursor)
	if err != nil || got.Source != w.Start.Scan.Source || got.SHA256 != decoded.SHA256 || got.RequestedCursorSHA256 != w.Task.CursorSHA256 {
		return got, live.ErrRecovery
	}
	decoded.RequestedAt, decoded.ReceivedAt = got.RequestedAt, got.ReceivedAt
	if got.RequestedAt.Before(w.Start.Scan.StartedAt) || got.ReceivedAt.Before(got.RequestedAt) || !got.ReceivedAt.Before(w.Start.Scan.StartedAt.Add(attendance.ScanTimeout)) {
		return got, attendance.ErrIncomplete
	}
	cipher, err := s.cipher.Seal(string(got.Raw), "attendance-page:"+w.Task.ID)
	if err != nil {
		return got, err
	}
	p, err := s.proof(ctx, operation, "")
	if err != nil {
		return got, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (live.AttendanceReportPage, error) {
		if err := s.check(ctx, tx, p); err != nil {
			return got, err
		}
		if _, err = s.workAuthority(ctx, tx, w, p.Learning); err != nil {
			return got, err
		}
		old, err := s.candidateAt(ctx, tx, w)
		if err != nil {
			return got, err
		}
		if old != nil {
			if old.SHA256 != decoded.SHA256 || !bytes.Equal(old.Raw, decoded.Raw) {
				return got, live.ErrConflict
			}
			return *old, nil
		}
		_, err = tx.Exec(ctx, `INSERT INTO app.attendance_page_candidates(task_id,scan_id,ordinal,raw_ciphertext,cipher_sha256,raw_sha256,raw_length,raw_rows,requested_at,received_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, w.Task.ID, w.Task.ScanID, w.Task.Ordinal, cipher, live.AttendanceDigest(cipher), decoded.SHA256, len(decoded.Raw), len(decoded.Rows), decoded.RequestedAt, decoded.ReceivedAt)
		return decoded, err
	})
}

func (s *AttendanceStore) insertTaskAt(ctx context.Context, tx pgx.Tx, t attendanceTask, cursor, operation string) error {
	var encrypted []byte
	if cursor != "" {
		if s.cipher == nil {
			return attendance.ErrUnavailable
		}
		var err error
		encrypted, err = s.cipher.Seal(cursor, "attendance-cursor:"+t.ID)
		if err != nil {
			return err
		}
	}
	if live.AttendanceDigest([]byte(cursor)) != t.CursorSHA256 {
		return live.ErrRecovery
	}
	_, err := tx.Exec(ctx, `INSERT INTO app.attendance_tasks(id,episode_id,scan_id,ordinal,predecessor_sha256,cursor_sha256,cursor_ciphertext,operation_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, t.ID, t.EpisodeID, t.ScanID, t.Ordinal, t.PreviousSHA256, t.CursorSHA256, encrypted, operation)
	return err
}

func (s *AttendanceStore) acceptPage(ctx context.Context, w attendanceWork, operation string, page live.AttendanceReportPage, p liveViewProof) error {
	body := attendancePageBody(w, page)
	if body.Next != nil && body.Next.Ordinal > attendance.MaxReportPages {
		return attendance.ErrIncomplete
	}
	r, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		if err := s.check(ctx, tx, p); err != nil {
			return live.Authority{}, err
		}
		return s.workAuthority(ctx, tx, w, p.Learning)
	})
	if err != nil {
		return err
	}
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		return s.workAuthority(ctx, tx, w, p.Learning)
	}
	_, err = s.access.critical(ctx, liveCommand{ID: operation, Kind: "attendance_page", ActorID: r.AccountID, ResourceKind: "attendance_task", ResourceID: w.Task.ID, Payload: body}, auth, nil, func(ctx context.Context, tx pgx.Tx) (any, error) {
		frozen, err := s.candidateAt(ctx, tx, w)
		if err != nil || frozen == nil {
			return nil, live.ErrRecovery
		}
		if !bytes.Equal(scheduleJSON(body), scheduleJSON(attendancePageBody(w, *frozen))) {
			return nil, live.ErrRecovery
		}
		var count, rawRows, rawBytes int
		if err = tx.QueryRow(ctx, "SELECT count(*),coalesce(sum(raw_rows),0),coalesce(sum(raw_length),0) FROM app.attendance_pages WHERE scan_id=$1", w.Task.ScanID).Scan(&count, &rawRows, &rawBytes); err != nil {
			return nil, err
		}
		if count != w.Task.Ordinal-1 || rawRows+body.RawRows > attendance.MaxReportRows || rawBytes+body.RawLength > attendance.MaxReportBytes {
			return nil, attendance.ErrIncomplete
		}
		if _, err = tx.Exec(ctx, `INSERT INTO app.attendance_pages(task_id,scan_id,ordinal,operation_id,raw_sha256,raw_length,raw_rows,predecessor_sha256,cursor_sha256,next_cursor_sha256,terminal,total_records,page_count)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`, w.Task.ID, w.Task.ScanID, w.Task.Ordinal, operation, body.RawSHA256, body.RawLength, body.RawRows, w.Task.PreviousSHA256, w.Task.CursorSHA256, body.NextCursorSHA256, body.Next == nil, body.TotalRecords, body.PageCount); err != nil {
			return nil, err
		}
		if body.Next != nil {
			if err = s.insertTaskAt(ctx, tx, *body.Next, page.NextPageToken, operation); err != nil {
				return nil, err
			}
		}
		return body, nil
	})
	return err
}

func (s *AttendanceStore) pageOperation(ctx context.Context, task string) (string, error) {
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (string, error) {
		return attendanceStepAt(ctx, tx, scheduleKey("attendance-page", task, task), "attendance_page", "attendance_task", task)
	})
}

func (s *AttendanceStore) enqueueTask(ctx context.Context, id string) error {
	var queued int64
	return s.pool.QueryRow(ctx, "SELECT app.enqueue_attendance_task($1)", id).Scan(&queued)
}

func (s *AttendanceStore) loadWork(ctx context.Context, id, own string) (attendanceWork, *live.AttendanceReportPage, liveViewProof, error) {
	p, err := s.proof(ctx, own, "")
	if err != nil {
		return attendanceWork{}, nil, p, fmt.Errorf("attendance load proof: %w", err)
	}
	type result struct {
		work attendanceWork
		page *live.AttendanceReportPage
	}
	out, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (result, error) {
		var out result
		if err := s.check(ctx, tx, p); err != nil {
			return out, err
		}
		out.work, err = s.workAt(ctx, tx, id)
		if err != nil {
			return out, fmt.Errorf("attendance load original task: %w", err)
		}
		if _, err = s.workAuthority(ctx, tx, out.work, p.Learning); err != nil {
			return out, err
		}
		out.page, err = s.candidateAt(ctx, tx, out.work)
		return out, err
	})
	return out.work, out.page, p, err
}
