package db

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/jackc/pgx/v5"
)

func (s *AttendanceStore) ProcessPage(ctx context.Context, msg jobs.Message, reports live.AttendanceReportReader) error {
	ctx, err := s.beginAttendanceDelivery(ctx, msg)
	if err != nil {
		return fmt.Errorf("attendance delivery: %w", err)
	}
	operation, err := s.pageOperation(ctx, msg.OperationKey)
	if err != nil {
		return fmt.Errorf("attendance page operation: %w", err)
	}
	own, err := s.pendingAttendanceWork(ctx, msg.OperationKey)
	if err != nil {
		return fmt.Errorf("attendance pending work: %w", err)
	}
	w, page, proof, err := s.loadWork(ctx, msg.OperationKey, own)
	if err != nil {
		return fmt.Errorf("attendance load work: %w", err)
	}
	ctx = withLiveCapacityReservation(ctx, w.Start.Episode.ReservationID, "attendance", w.Start.Episode.ID)
	if page == nil {
		if reports == nil {
			return attendance.ErrUnavailable
		}
		fetched, err := reports.ReadAttendanceReportPage(ctx, w.Start.Scan.Source, w.Cursor)
		if err != nil {
			return fmt.Errorf("attendance report fetch: %w", err)
		}
		frozen, err := s.freezePage(ctx, w, operation, fetched)
		if err != nil {
			return fmt.Errorf("attendance freeze page: %w", err)
		}
		page = &frozen
		_, _, proof, err = s.loadWork(ctx, msg.OperationKey, operation)
		if err != nil {
			return fmt.Errorf("attendance reload frozen page: %w", err)
		}
	}
	accepted, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (bool, error) {
		if err := s.check(ctx, tx, proof); err != nil {
			return false, err
		}
		var op string
		err := tx.QueryRow(ctx, "SELECT p.operation_id FROM app.attendance_pages p JOIN app.live_operations o ON o.id=p.operation_id AND o.state='confirmed' WHERE p.task_id=$1", w.Task.ID).Scan(&op)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		_, err = s.pageCommitAt(ctx, tx, op)
		return err == nil, err
	})
	if err != nil {
		return fmt.Errorf("attendance accepted page proof: %w", err)
	}
	if !accepted {
		if err = s.acceptPage(ctx, w, operation, *page, proof); err != nil {
			return fmt.Errorf("attendance accept page: %w", err)
		}
	}
	own, err = s.pendingAttendanceWork(ctx, msg.OperationKey)
	if err != nil {
		return fmt.Errorf("attendance continuation work: %w", err)
	}
	proof, err = s.proof(ctx, own, "")
	if err != nil {
		return fmt.Errorf("attendance continuation proof: %w", err)
	}
	body := attendancePageBody(w, *page)
	if body.Next != nil {
		_, err = withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (int64, error) {
			if err := s.check(ctx, tx, proof); err != nil {
				return 0, err
			}
			if _, err := s.workAuthority(ctx, tx, w, proof.Learning); err != nil {
				return 0, err
			}
			var queued int64
			err := tx.QueryRow(ctx, "SELECT app.enqueue_attendance_task($1)", body.Next.ID).Scan(&queued)
			return queued, err
		})
		return err
	}
	if err = s.sealAttendanceScan(ctx, w, proof); err != nil {
		return fmt.Errorf("attendance seal scan: %w", err)
	}
	if err = s.publishAttendanceScan(ctx, w); err != nil {
		return fmt.Errorf("attendance publish scan: %w", err)
	}
	return nil
}

func (s *AttendanceStore) sealAttendanceScan(ctx context.Context, w attendanceWork, proof liveViewProof) error {
	type prepared struct {
		operation string
		body      attendanceSeal
		authority live.Authority
	}
	input, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (prepared, error) {
		var out prepared
		if err := s.check(ctx, tx, proof); err != nil {
			return out, err
		}
		var err error
		out.authority, err = s.workAuthority(ctx, tx, w, proof.Learning)
		if err != nil {
			return out, err
		}
		var confirmed bool
		if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.attendance_seals s JOIN app.live_operations o ON o.id=s.operation_id AND o.state='confirmed' WHERE s.scan_id=$1)", w.Task.ScanID).Scan(&confirmed); err != nil {
			return out, err
		}
		if confirmed {
			_, _, err = s.sealedScanAt(ctx, tx, w.Task.ScanID)
			return out, err
		}
		scan, pages, err := s.scanPagesAt(ctx, tx, w)
		if err != nil {
			return out, err
		}
		now, err := scheduleClock(ctx, tx)
		if err != nil {
			return out, err
		}
		rows, err := attendance.ValidateReportChain(scan, pages, now)
		if err != nil {
			return out, err
		}
		out.body = attendanceSeal{Scan: scan, RawRows: len(rows)}
		for _, p := range pages {
			out.body.RawBytes += len(p.Raw)
		}
		out.operation, err = attendanceStepAt(ctx, tx, scheduleKey("attendance-seal", scan.ID, scan.ID), "attendance_seal", "attendance_scan", scan.ID)
		return out, err
	})
	if err != nil {
		return err
	}
	if input.operation == "" {
		return nil
	}
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		return s.workAuthority(ctx, tx, w, proof.Learning)
	}
	_, err = s.access.critical(ctx, liveCommand{ID: input.operation, Kind: "attendance_seal", ActorID: input.authority.AccountID, ResourceKind: "attendance_scan", ResourceID: w.Task.ScanID, Payload: input.body}, auth, nil, func(ctx context.Context, tx pgx.Tx) (any, error) {
		scan, pages, err := s.scanPagesAt(ctx, tx, w)
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(scheduleJSON(scan), scheduleJSON(input.body.Scan)) {
			return nil, live.ErrRecovery
		}
		now, err := scheduleClock(ctx, tx)
		if err != nil {
			return nil, err
		}
		if _, err = attendance.ValidateReportChain(scan, pages, now); err != nil {
			return nil, live.ErrUnavailable
		}
		raw := scheduleJSON(input.body)
		_, err = tx.Exec(ctx, `INSERT INTO app.attendance_seals(scan_id,operation_id,page_count,raw_rows,raw_bytes,body,body_sha256) VALUES($1,$2,$3,$4,$5,$6,$7)`, scan.ID, input.operation, len(scan.Pages), input.body.RawRows, input.body.RawBytes, raw, live.AttendanceDigest(raw))
		return input.body, err
	})
	return err
}

func (s *AttendanceStore) publishAttendanceScan(ctx context.Context, w attendanceWork) error {
	base := scheduleKey("attendance-publish", w.Task.ScanID, w.Task.ScanID)
	operation, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (string, error) {
		return attendanceStepAt(ctx, tx, base, "attendance_publish", "class", w.Start.Episode.Class.ClassID)
	})
	if err != nil {
		return err
	}
	proof, err := s.proof(ctx, operation, "")
	if err != nil {
		return err
	}
	type prepared struct {
		candidate attendancePublicationCandidate
		authority live.Authority
	}
	input, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (prepared, error) {
		var out prepared
		if err := s.check(ctx, tx, proof); err != nil {
			return out, err
		}
		var err error
		out.authority, err = s.workAuthority(ctx, tx, w, proof.Learning)
		if err != nil {
			return out, err
		}
		request := live.AttendanceDigest(scheduleJSON(w.Start))
		found, err := attendanceCandidateAt(ctx, tx, base, "attendance_publish", request, &out.candidate)
		if err != nil || found {
			return out, err
		}
		source, err := s.sourceAt(ctx, tx, w.Start.Episode.Class.ClassID, w.Start.Episode.SourceEpoch)
		if err != nil {
			return out, err
		}
		scan, pages, err := s.sealedScanAt(ctx, tx, w.Task.ScanID)
		if err != nil {
			return out, err
		}
		source.Scan = scan
		out.candidate, err = s.publicationCandidateAt(ctx, tx, source, pages)
		if err != nil {
			return out, err
		}
		err = freezeAttendanceCandidateAt(ctx, tx, base, "attendance_publish", request, out.candidate)
		return out, err
	})
	if err != nil {
		return err
	}
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		return s.workAuthority(ctx, tx, w, proof.Learning)
	}
	_, err = s.access.critical(ctx, liveCommand{ID: operation, Kind: "attendance_publish", ActorID: input.authority.AccountID, ResourceKind: "class", ResourceID: w.Start.Episode.Class.ClassID, Payload: input.candidate.Publication}, auth, nil, func(ctx context.Context, tx pgx.Tx) (any, error) {
		source, err := s.sourceAt(ctx, tx, w.Start.Episode.Class.ClassID, w.Start.Episode.SourceEpoch)
		if err != nil {
			return nil, err
		}
		scan, pages, err := s.sealedScanAt(ctx, tx, w.Task.ScanID)
		if err != nil {
			return nil, err
		}
		source.Scan = scan
		fresh, err := s.publicationCandidateAt(ctx, tx, source, pages)
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(scheduleJSON(fresh), scheduleJSON(input.candidate)) {
			return nil, live.ErrConflict
		}
		if err = s.publishAt(ctx, tx, operation, input.candidate); err != nil {
			return nil, err
		}
		return input.candidate.Publication, nil
	})
	return err
}

var _ attendance.WorkRepository = (*AttendanceStore)(nil)
