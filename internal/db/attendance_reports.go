package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/jackc/pgx/v5"
)

type attendanceEpisode struct {
	ID, InventorySHA256, ReservationID, PredecessorID, Reason string
	Class                                                     attendance.ClassSourceRef
	SourceEpoch                                               int64
	StartedAt                                                 time.Time
}
type attendanceTask struct {
	ID, EpisodeID, ScanID, PreviousSHA256, CursorSHA256 string
	Ordinal                                             int
}
type attendanceScanStart struct {
	Episode       attendanceEpisode
	Scan          attendance.ReportScan
	Task          attendanceTask
	RestartReason string
}
type attendancePageCommit struct {
	Task                        attendanceTask
	RawSHA256, NextCursorSHA256 string
	RawLength, RawRows          int
	TotalRecords, PageCount     *int
	RequestedAt, ReceivedAt     time.Time
	Next                        *attendanceTask
}
type attendanceSeal struct {
	Scan              attendance.ReportScan
	RawRows, RawBytes int
}
type attendanceWork struct {
	Start  attendanceScanStart
	Task   attendanceTask
	Cursor string
}

func (s *AttendanceStore) workAt(ctx context.Context, tx pgx.Tx, id string) (attendanceWork, error) {
	var w attendanceWork
	var episodeRaw, scanRaw, cursorCipher []byte
	var episodeSHA, scanSHA, episodeOp, scanOp, taskOp string
	var episodeDeadline, scanDeadline time.Time
	var sourceRevision uint64
	var class, batch string
	err := tx.QueryRow(ctx, `SELECT t.id,t.episode_id,t.scan_id,t.ordinal,t.predecessor_sha256,t.cursor_sha256,t.cursor_ciphertext,t.operation_id,
 e.body,e.body_sha256,e.operation_id,e.deadline,e.class_id,e.batch_id,e.class_revision,s.body,s.body_sha256,s.operation_id,s.deadline
 FROM app.attendance_tasks t JOIN app.attendance_scans s ON s.id=t.scan_id AND s.episode_id=t.episode_id
 JOIN app.attendance_episodes e ON e.id=t.episode_id WHERE t.id=$1`, id).Scan(&w.Task.ID, &w.Task.EpisodeID, &w.Task.ScanID, &w.Task.Ordinal, &w.Task.PreviousSHA256, &w.Task.CursorSHA256, &cursorCipher, &taskOp,
		&episodeRaw, &episodeSHA, &episodeOp, &episodeDeadline, &class, &batch, &sourceRevision, &scanRaw, &scanSHA, &scanOp, &scanDeadline)
	if err != nil {
		return w, err
	}
	if json.Unmarshal(scanRaw, &w.Start) != nil || !bytes.Equal(scanRaw, scheduleJSON(w.Start)) || live.AttendanceDigest(scanRaw) != scanSHA || !bytes.Equal(episodeRaw, scheduleJSON(w.Start.Episode)) || live.AttendanceDigest(episodeRaw) != episodeSHA {
		return w, live.ErrRecovery
	}
	e, scan := w.Start.Episode, w.Start.Scan
	if scan.Generation < 1 || scan.Generation > attendance.MaxScanGenerations || scan.Generation == 1 && w.Start.RestartReason != "" || scan.Generation > 1 && !attendance.PlainText(w.Start.RestartReason, 1000) {
		return w, live.ErrRecovery
	}
	if e.ID != w.Task.EpisodeID || scan.ID != w.Task.ScanID || scan.EpisodeID != e.ID || e.Class.ClassID != class || e.Class.BatchID != batch || e.Class.ClassRevision != sourceRevision || scan.Source != e.Class.Occurrence || !episodeDeadline.Equal(e.StartedAt.Add(attendance.EpisodeTimeout)) || !scanDeadline.Equal(scan.StartedAt.Add(attendance.ScanTimeout)) || !scan.EpisodeStartedAt.Equal(e.StartedAt) {
		return w, live.ErrRecovery
	}
	root, _, err := scheduleOperation(ctx, tx, episodeOp, "attendance_episode", "class", class, nil)
	if err != nil {
		return w, err
	}
	var in liveIntent
	var original attendanceScanStart
	if json.Unmarshal(root.Intent, &in) != nil || json.Unmarshal(in.Request, &original) != nil || !bytes.Equal(scheduleJSON(original.Episode), episodeRaw) || scheduleApplied(root, original) != nil {
		return w, live.ErrRecovery
	}
	if _, err = attendanceJournal(root); err != nil {
		return w, err
	}
	kind := "attendance_restart"
	if scan.Generation == 1 {
		kind = "attendance_episode"
	}
	op, _, err := scheduleOperation(ctx, tx, scanOp, kind, "class", class, w.Start)
	if err != nil || scheduleApplied(op, w.Start) != nil {
		return w, live.ErrRecovery
	}
	if _, err = attendanceJournal(op); err != nil {
		return w, err
	}
	if w.Task.Ordinal == 1 {
		if taskOp != scanOp || w.Task != w.Start.Task {
			return w, live.ErrRecovery
		}
	} else {
		previous, err := s.pageCommitAt(ctx, tx, taskOp)
		if err != nil {
			return w, err
		}
		if previous.Next == nil || *previous.Next != w.Task || previous.Task.ScanID != w.Task.ScanID || previous.Task.Ordinal+1 != w.Task.Ordinal || previous.RawSHA256 != w.Task.PreviousSHA256 || previous.NextCursorSHA256 != w.Task.CursorSHA256 {
			return w, live.ErrRecovery
		}
	}
	if len(cursorCipher) > 0 {
		if s.cipher == nil {
			return w, attendance.ErrUnavailable
		}
		w.Cursor, err = s.cipher.Open(cursorCipher, "attendance-cursor:"+id)
		if err != nil {
			return w, live.ErrRecovery
		}
	}
	if live.AttendanceDigest([]byte(w.Cursor)) != w.Task.CursorSHA256 || (w.Task.Ordinal == 1) != (w.Cursor == "") {
		return w, live.ErrRecovery
	}
	return w, nil
}

func (s *AttendanceStore) pageCommitAt(ctx context.Context, tx pgx.Tx, operation string) (attendancePageCommit, error) {
	var p attendancePageCommit
	o, err := scanLive(tx.QueryRow(ctx, "SELECT "+liveColumns+" FROM app.live_operations WHERE id=$1", operation))
	if err != nil {
		return p, err
	}
	var in liveIntent
	if json.Unmarshal(o.Intent, &in) != nil || json.Unmarshal(in.Request, &p) != nil || !bytes.Equal(in.Request, scheduleJSON(p)) || o.Kind != "attendance_page" || o.ResourceKind != "attendance_task" || o.ResourceID != p.Task.ID || scheduleApplied(o, p) != nil {
		return p, live.ErrRecovery
	}
	if _, err = attendanceJournal(o); err != nil {
		return p, err
	}
	var task, scan, rawSHA, previous, cursor, next string
	var ordinal, length, rows int
	var total, pageCount *int
	var terminal bool
	if err = tx.QueryRow(ctx, `SELECT task_id,scan_id,ordinal,raw_sha256,raw_length,raw_rows,predecessor_sha256,cursor_sha256,next_cursor_sha256,terminal,total_records,page_count FROM app.attendance_pages WHERE operation_id=$1`, operation).Scan(&task, &scan, &ordinal, &rawSHA, &length, &rows, &previous, &cursor, &next, &terminal, &total, &pageCount); err != nil {
		return p, err
	}
	if task != p.Task.ID || scan != p.Task.ScanID || ordinal != p.Task.Ordinal || previous != p.Task.PreviousSHA256 || cursor != p.Task.CursorSHA256 || rawSHA != p.RawSHA256 || length != p.RawLength || rows != p.RawRows || next != p.NextCursorSHA256 || terminal != (p.Next == nil) || !bytes.Equal(scheduleJSON(total), scheduleJSON(p.TotalRecords)) || !bytes.Equal(scheduleJSON(pageCount), scheduleJSON(p.PageCount)) {
		return p, live.ErrRecovery
	}
	return p, nil
}

func (s *AttendanceStore) candidateAt(ctx context.Context, tx pgx.Tx, w attendanceWork) (*live.AttendanceReportPage, error) {
	var cipher []byte
	var cipherSHA, rawSHA string
	var length, rows int
	var requested, received time.Time
	err := tx.QueryRow(ctx, `SELECT raw_ciphertext,cipher_sha256,raw_sha256,raw_length,raw_rows,requested_at,received_at FROM app.attendance_page_candidates WHERE task_id=$1 AND scan_id=$2 AND ordinal=$3`, w.Task.ID, w.Task.ScanID, w.Task.Ordinal).Scan(&cipher, &cipherSHA, &rawSHA, &length, &rows, &requested, &received)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if s.cipher == nil {
		return nil, attendance.ErrUnavailable
	}
	if live.AttendanceDigest(cipher) != cipherSHA {
		return nil, live.ErrRecovery
	}
	raw, err := s.cipher.Open(cipher, "attendance-page:"+w.Task.ID)
	if err != nil {
		return nil, live.ErrRecovery
	}
	if len(raw) != length || live.AttendanceDigest([]byte(raw)) != rawSHA {
		return nil, live.ErrRecovery
	}
	page, err := live.DecodeAttendanceReport([]byte(raw), w.Start.Scan.Source, w.Cursor)
	if err != nil {
		return nil, live.ErrRecovery
	}
	page.RequestedAt, page.ReceivedAt = requested, received
	if len(page.Rows) != rows || requested.Before(w.Start.Scan.StartedAt) || received.Before(requested) || !received.Before(w.Start.Scan.StartedAt.Add(attendance.ScanTimeout)) || !received.Before(w.Start.Episode.StartedAt.Add(attendance.EpisodeTimeout)) {
		return nil, live.ErrRecovery
	}
	return &page, nil
}

func attendancePageBody(w attendanceWork, p live.AttendanceReportPage) attendancePageCommit {
	out := attendancePageCommit{Task: w.Task, RawSHA256: p.SHA256, RawLength: len(p.Raw), RawRows: len(p.Rows), TotalRecords: p.TotalRecords, PageCount: p.PageCount, RequestedAt: p.RequestedAt.UTC(), ReceivedAt: p.ReceivedAt.UTC(), NextCursorSHA256: live.AttendanceDigest([]byte(p.NextPageToken))}
	if p.NextPageToken != "" {
		next := attendanceTask{EpisodeID: w.Task.EpisodeID, ScanID: w.Task.ScanID, Ordinal: w.Task.Ordinal + 1, PreviousSHA256: p.SHA256, CursorSHA256: out.NextCursorSHA256}
		next.ID = scheduleKey("attendance-task", next.ScanID, next)
		out.Next = &next
	}
	return out
}

func (s *AttendanceStore) scanPagesAt(ctx context.Context, tx pgx.Tx, w attendanceWork) (attendance.ReportScan, []live.AttendanceReportPage, error) {
	scan := w.Start.Scan
	scan.Pages = []attendance.ReportPageRef{}
	rows, err := tx.Query(ctx, "SELECT task_id,operation_id FROM app.attendance_pages WHERE scan_id=$1 ORDER BY ordinal", scan.ID)
	if err != nil {
		return scan, nil, err
	}
	type item struct{ task, operation string }
	items := []item{}
	for rows.Next() {
		var v item
		if err = rows.Scan(&v.task, &v.operation); err != nil {
			rows.Close()
			return scan, nil, err
		}
		items = append(items, v)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return scan, nil, err
	}
	pages := []live.AttendanceReportPage{}
	for _, v := range items {
		body, err := s.pageCommitAt(ctx, tx, v.operation)
		if err != nil {
			return scan, nil, err
		}
		work, err := s.workAt(ctx, tx, v.task)
		if err != nil {
			return scan, nil, err
		}
		page, err := s.candidateAt(ctx, tx, work)
		if err != nil || page == nil {
			return scan, nil, live.ErrRecovery
		}
		if !bytes.Equal(scheduleJSON(body), scheduleJSON(attendancePageBody(work, *page))) {
			return scan, nil, live.ErrRecovery
		}
		scan.Pages = append(scan.Pages, attendance.ReportPageRef{ScanID: scan.ID, OperationID: v.operation, SHA256: page.SHA256, PreviousSHA256: work.Task.PreviousSHA256, CursorSHA256: work.Task.CursorSHA256, Ordinal: work.Task.Ordinal, Length: len(page.Raw), RawRows: len(page.Rows)})
		pages = append(pages, *page)
	}
	return scan, pages, nil
}

func (s *AttendanceStore) sealedScanAt(ctx context.Context, tx pgx.Tx, id string) (attendance.ReportScan, []live.AttendanceReportPage, error) {
	var scan attendance.ReportScan
	var raw, startRaw []byte
	var hash, operation string
	var count, total, length int
	if err := tx.QueryRow(ctx, `SELECT sealed.body,sealed.body_sha256,sealed.operation_id,sealed.page_count,sealed.raw_rows,sealed.raw_bytes,scan.body
 FROM app.attendance_seals sealed JOIN app.attendance_scans scan ON scan.id=sealed.scan_id WHERE sealed.scan_id=$1`, id).Scan(&raw, &hash, &operation, &count, &total, &length, &startRaw); err != nil {
		return scan, nil, err
	}
	var sealed attendanceSeal
	var start attendanceScanStart
	if json.Unmarshal(raw, &sealed) != nil || json.Unmarshal(startRaw, &start) != nil || !bytes.Equal(raw, scheduleJSON(sealed)) || live.AttendanceDigest(raw) != hash || sealed.Scan.ID != id || len(sealed.Scan.Pages) != count || sealed.RawRows != total || sealed.RawBytes != length {
		return scan, nil, live.ErrRecovery
	}
	op, _, err := scheduleOperation(ctx, tx, operation, "attendance_seal", "attendance_scan", id, sealed)
	if err != nil || scheduleApplied(op, sealed) != nil {
		return scan, nil, live.ErrRecovery
	}
	if _, err = attendanceJournal(op); err != nil {
		return scan, nil, err
	}
	w, err := s.workAt(ctx, tx, start.Task.ID)
	if err != nil {
		return scan, nil, err
	}
	scan, pages, err := s.scanPagesAt(ctx, tx, w)
	if err != nil {
		return scan, nil, err
	}
	if !bytes.Equal(scheduleJSON(scan), scheduleJSON(sealed.Scan)) {
		return scan, nil, live.ErrRecovery
	}
	now, err := scheduleClock(ctx, tx)
	if err != nil {
		return scan, nil, err
	}
	rows, err := attendance.ValidateReportChain(scan, pages, now)
	if err != nil {
		return scan, nil, live.ErrRecovery
	}
	actualBytes := 0
	for _, page := range pages {
		actualBytes += len(page.Raw)
	}
	if len(rows) != total || actualBytes != length {
		return scan, nil, live.ErrRecovery
	}
	return scan, pages, nil
}
