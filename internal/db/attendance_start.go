package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/jackc/pgx/v5"
)

const attendanceReservedOperations = 220

type attendanceStartCandidate struct {
	Start    attendanceScanStart
	Capacity liveCapacityReservation
	Canceled *attendancePublicationCandidate
}

func (s *AttendanceStore) Reconcile(ctx context.Context, session identity.Session, key, class string, in attendance.ReconcileRequest) (attendance.Receipt, error) {
	out := attendance.Receipt{OperationID: key, State: "pending", Revision: in.ExpectedClassRevision}
	if ctx == nil || !s.ready() {
		return out, attendance.ErrUnavailable
	}
	if !canonicalID(key) || !canonicalID(class) || !canonicalID(session.Account.ID) || in.Validate() != nil {
		return out, attendance.ErrValidation
	}
	ctx = withLiveAuthorityAnchors(ctx, session.Account.ID)
	requestSHA := live.AttendanceDigest(scheduleJSON(struct {
		Actor, Class string
		Request      attendance.ReconcileRequest
	}{session.Account.ID, class, in}))
	own, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (string, error) {
		var frozen attendanceStartCandidate
		found, err := attendanceCandidateAt(ctx, tx, key, "attendance_episode", requestSHA, &frozen)
		if err != nil || !found {
			return "", err
		}
		if frozen.Canceled != nil {
			return attendancePendingStepAt(ctx, tx, attendanceResumeStep{scheduleKey("attendance-canceled-publication", key, key), "attendance_publish", "class", class})
		}
		e := frozen.Start.Episode
		base, kind := attendanceScanOperation(frozen.Start)
		return attendancePendingStepAt(ctx, tx, attendanceResumeStep{frozen.Capacity.OperationID, "attendance_capacity", "attendance_episode", e.ID}, attendanceResumeStep{base, kind, "class", class})
	})
	if err != nil {
		return out, err
	}
	proof, err := s.proof(ctx, own, "")
	if err != nil {
		return out, err
	}
	candidate, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (attendanceStartCandidate, error) {
		var out attendanceStartCandidate
		if err := s.readStart(ctx, tx, session, proof); err != nil {
			return out, err
		}
		if _, _, err := s.access.browserActor(ctx, tx, session, "super_admin"); err != nil {
			return out, err
		}
		if err := scheduleLocks(ctx, tx, "class:"+class, "attendance-command:"+key); err != nil {
			return out, err
		}
		found, err := attendanceCandidateAt(ctx, tx, key, "attendance_episode", requestSHA, &out)
		if err != nil || found {
			return out, err
		}
		c, _, _, err := s.classChainAt(ctx, tx, class)
		if err != nil {
			return out, err
		}
		if c.Class.Revision != in.ExpectedClassRevision {
			return out, live.ErrConflict
		}
		source, err := s.sourceAt(ctx, tx, class, proof.Live.History.Epoch)
		if err != nil {
			return out, err
		}
		if source.Class.Disposition == attendance.DispositionCanceled && source.Class.Cancellation != nil {
			publication, err := s.publicationCandidateAt(ctx, tx, source, nil)
			if err != nil {
				return out, err
			}
			out.Canceled = &publication
			return out, freezeAttendanceCandidateAt(ctx, tx, key, "attendance_episode", requestSHA, out)
		}
		if source.Class.Disposition != attendance.DispositionHeld || source.Class.Occurrence.OccurrenceID == "" {
			return out, attendance.ErrUnavailable
		}
		digest, err := attendance.ManifestDigest(source)
		if err != nil {
			return out, err
		}
		id := scheduleKey("attendance-episode", class, struct {
			Revision          uint64
			Inventory, Policy string
		}{source.Class.ClassRevision, digest, attendance.PolicyVersion})
		var existing []byte
		err = tx.QueryRow(ctx, "SELECT body FROM app.attendance_scans WHERE episode_id=$1 ORDER BY generation DESC LIMIT 1", id).Scan(&existing)
		if err == nil {
			var prior attendanceScanStart
			if json.Unmarshal(existing, &prior) != nil {
				return out, live.ErrRecovery
			}
			w, err := s.workAt(ctx, tx, prior.Task.ID)
			if err != nil {
				return out, err
			}
			out.Start = w.Start
			var raw []byte
			if err = tx.QueryRow(ctx, "SELECT body FROM app.live_capacity_reservations WHERE id=$1", w.Start.Episode.ReservationID).Scan(&raw); err != nil {
				return out, err
			}
			if json.Unmarshal(raw, &out.Capacity) != nil {
				return out, live.ErrRecovery
			}
			now, err := scheduleClock(ctx, tx)
			if err != nil {
				return out, err
			}
			var held, published bool
			if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.attendance_task_state state JOIN app.attendance_tasks task ON task.id=state.task_id WHERE task.scan_id=$1 AND state.state='held')", w.Task.ScanID).Scan(&held); err != nil {
				return out, err
			}
			if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.attendance_manifests m JOIN app.attendance_publications p ON p.manifest_id=m.id JOIN app.live_operations o ON o.id=p.operation_id WHERE m.scan_id=$1 AND o.state='confirmed')", w.Task.ScanID).Scan(&published); err != nil {
				return out, err
			}
			if !published && (held || !now.Before(w.Start.Scan.StartedAt.Add(attendance.ScanTimeout))) {
				if w.Start.Scan.Generation >= attendance.MaxScanGenerations || !now.Before(w.Start.Episode.StartedAt.Add(attendance.EpisodeTimeout)) {
					return out, attendance.ErrUnavailable
				}
				out.Start.Scan = attendance.ReportScan{ID: scheduleKey("attendance-scan", id, w.Start.Scan.Generation+1), EpisodeID: id, Generation: w.Start.Scan.Generation + 1, StartedAt: now, EpisodeStartedAt: w.Start.Episode.StartedAt, Source: w.Start.Scan.Source}
				out.Start.Task = attendanceTask{EpisodeID: id, ScanID: out.Start.Scan.ID, Ordinal: 1, CursorSHA256: live.AttendanceDigest(nil)}
				out.Start.Task.ID = scheduleKey("attendance-task", out.Start.Scan.ID, out.Start.Task)
				out.Start.RestartReason = in.Reason
			}
		} else if errors.Is(err, pgx.ErrNoRows) {
			now, err := scheduleClock(ctx, tx)
			if err != nil {
				return out, err
			}
			rid := scheduleKey("attendance-capacity", id, id)
			e := attendanceEpisode{ID: id, InventorySHA256: digest, ReservationID: rid, Class: source.Class, SourceEpoch: source.SourceEpoch, StartedAt: now, Reason: in.Reason}
			err = tx.QueryRow(ctx, "SELECT id FROM app.attendance_episodes WHERE class_id=$1 ORDER BY started_at DESC,id DESC LIMIT 1", class).Scan(&e.PredecessorID)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return out, err
			}
			scan := attendance.ReportScan{ID: scheduleKey("attendance-scan", id, 1), EpisodeID: id, Generation: 1, StartedAt: now, EpisodeStartedAt: now, Source: source.Class.Occurrence}
			task := attendanceTask{EpisodeID: id, ScanID: scan.ID, Ordinal: 1, CursorSHA256: live.AttendanceDigest(nil)}
			task.ID = scheduleKey("attendance-task", scan.ID, task)
			out.Start = attendanceScanStart{Episode: e, Scan: scan, Task: task}
			out.Capacity = liveCapacityReservation{Version: 1, ID: rid, Domain: "attendance", OwnerID: id, OperationID: rid, Epoch: proof.Live.History.Epoch, Operations: attendanceReservedOperations, Receipts: 2 * attendanceReservedOperations}
		} else {
			return out, err
		}
		return out, freezeAttendanceCandidateAt(ctx, tx, key, "attendance_episode", requestSHA, out)
	})
	if err != nil {
		return out, attendanceError(err)
	}
	if candidate.Canceled != nil {
		return s.publishCanceledAttendance(ctx, session, key, class, in, *candidate.Canceled, proof)
	}
	e := candidate.Start.Episode
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		if err := s.checkLearning(ctx, tx, proof.Learning); err != nil {
			return live.Authority{}, err
		}
		_, a, err := s.access.browserActor(ctx, tx, session, "super_admin")
		if err != nil {
			return a, err
		}
		if err = scheduleLocks(ctx, tx, "class:"+class); err != nil {
			return a, err
		}
		c, _, _, err := s.classChainAt(ctx, tx, class)
		if err != nil {
			return a, err
		}
		if c.Class.Revision != in.ExpectedClassRevision {
			return a, live.ErrConflict
		}
		source, err := s.sourceAt(ctx, tx, class, e.SourceEpoch)
		if err != nil {
			return a, err
		}
		digest, err := attendance.ManifestDigest(source)
		if err != nil {
			return a, err
		}
		if digest != e.InventorySHA256 || !bytes.Equal(scheduleJSON(source.Class), scheduleJSON(e.Class)) {
			return a, live.ErrConflict
		}
		return a, nil
	}
	r := candidate.Capacity
	confirmed, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (bool, error) {
		if err := s.readStart(ctx, tx, session, proof); err != nil {
			return false, err
		}
		if _, err := auth(ctx, tx); err != nil {
			return false, err
		}
		op, err := scanLive(tx.QueryRow(ctx, "SELECT "+liveColumns+" FROM app.live_operations WHERE id=$1", r.OperationID))
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if op.State != "confirmed" {
			return false, nil
		}
		if op.Kind != "attendance_capacity" || op.ResourceID != e.ID || scheduleApplied(op, r) != nil {
			return false, live.ErrConflict
		}
		_, err = attendanceJournal(op)
		return err == nil, err
	})
	if err != nil {
		return out, err
	}
	if !confirmed {
		_, err = s.access.critical(ctx, liveCommand{ID: r.OperationID, Kind: "attendance_capacity", ActorID: session.Account.ID, ResourceKind: "attendance_episode", ResourceID: e.ID, Payload: r}, auth, func(ctx context.Context, tx pgx.Tx) error {
			if err := attendanceScanOpenAt(ctx, tx, candidate.Start); err != nil {
				return err
			}
			return liveReserveCapacityAt(ctx, tx, r)
		}, func(ctx context.Context, tx pgx.Tx) (any, error) {
			if err := attendanceScanOpenAt(ctx, tx, candidate.Start); err != nil {
				return nil, err
			}
			return r, nil
		})
	}
	if err != nil {
		return out, attendanceError(err)
	}
	ctx = withLiveCapacityReservation(ctx, r.ID, "attendance", e.ID)
	base, kind := attendanceScanOperation(candidate.Start)
	operation, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (string, error) {
		return attendanceStepAt(ctx, tx, base, kind, "class", class)
	})
	if err != nil {
		return out, err
	}
	workID := candidate.Start.Task.ID
	out.WorkID = &workID
	scanProof, err := s.proof(ctx, operation, "")
	if err != nil {
		return out, err
	}
	confirmed, err = withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (bool, error) {
		if err := s.readStart(ctx, tx, session, scanProof); err != nil {
			return false, err
		}
		p, err := liveHistoryAt(ctx, tx)
		if err != nil {
			return false, err
		}
		for _, op := range p.Operations {
			if op.ID == operation && op.State == "confirmed" {
				if _, err = auth(ctx, tx); err != nil {
					return false, err
				}
				w, err := s.workAt(ctx, tx, candidate.Start.Task.ID)
				if err != nil {
					return false, err
				}
				if !bytes.Equal(scheduleJSON(w.Start), scheduleJSON(candidate.Start)) {
					return false, live.ErrConflict
				}
				return true, nil
			}
		}
		return false, nil
	})
	if err != nil {
		return out, err
	}
	if !confirmed {
		_, err = s.access.critical(ctx, liveCommand{ID: operation, Kind: kind, ActorID: session.Account.ID, ResourceKind: "class", ResourceID: class, Payload: candidate.Start}, auth, nil, func(ctx context.Context, tx pgx.Tx) (any, error) {
			if err := attendanceScanOpenAt(ctx, tx, candidate.Start); err != nil {
				return nil, err
			}
			if err := s.insertAttendanceScanAt(ctx, tx, candidate.Start, operation, candidate.Start.Scan.Generation == 1); err != nil {
				return nil, err
			}
			return candidate.Start, nil
		})
	}
	if err != nil {
		return out, attendanceError(err)
	}
	proof, err = s.proof(ctx, "", "")
	if err != nil {
		return out, err
	}
	_, err = withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (int64, error) {
		if err := s.readStart(ctx, tx, session, proof); err != nil {
			return 0, err
		}
		if _, err := auth(ctx, tx); err != nil {
			return 0, err
		}
		if err := attendanceScanOpenAt(ctx, tx, candidate.Start); err != nil {
			if errors.Is(err, live.ErrUnavailable) {
				return 0, nil
			}
			return 0, err
		}
		var id int64
		if err := tx.QueryRow(ctx, "SELECT app.enqueue_attendance_task($1)", candidate.Start.Task.ID).Scan(&id); err != nil {
			return 0, err
		}
		if err := attendanceScanOpenAt(ctx, tx, candidate.Start); err != nil {
			return 0, err
		}
		_, _, err := s.access.browserActor(ctx, tx, session, "super_admin")
		return id, err
	})
	if err != nil {
		return out, err
	}
	out.State = "confirmed"
	return out, nil
}

func attendanceScanOpenAt(ctx context.Context, tx pgx.Tx, start attendanceScanStart) error {
	now, err := scheduleClock(ctx, tx)
	if err != nil {
		return err
	}
	if !now.Before(start.Episode.StartedAt.Add(attendance.EpisodeTimeout)) || !now.Before(start.Scan.StartedAt.Add(attendance.ScanTimeout)) {
		return live.ErrUnavailable
	}
	return nil
}

func attendanceScanOperation(start attendanceScanStart) (string, string) {
	if start.Scan.Generation == 1 {
		return scheduleKey("attendance-episode-operation", start.Episode.ID, start.Episode.ID), "attendance_episode"
	}
	return scheduleKey("attendance-restart-operation", start.Scan.ID, start.Scan.ID), "attendance_restart"
}

func (s *AttendanceStore) insertAttendanceScanAt(ctx context.Context, tx pgx.Tx, start attendanceScanStart, operation string, first bool) error {
	e, scan := start.Episode, start.Scan
	if !first {
		var generation int
		if err := tx.QueryRow(ctx, "SELECT max(generation) FROM app.attendance_scans WHERE episode_id=$1", e.ID).Scan(&generation); err != nil {
			return err
		}
		if generation+1 != scan.Generation || scan.Generation > attendance.MaxScanGenerations {
			return live.ErrConflict
		}
	}
	if first {
		raw := scheduleJSON(e)
		_, err := tx.Exec(ctx, `INSERT INTO app.attendance_episodes(id,class_id,batch_id,class_revision,operation_id,inventory_sha256,started_at,deadline,predecessor_id,reason,body,body_sha256) VALUES($1,$2,$3,$4,$5,$6,$7,$8,NULLIF($9,'')::uuid,$10,$11,$12)`, e.ID, e.Class.ClassID, e.Class.BatchID, e.Class.ClassRevision, operation, e.InventorySHA256, e.StartedAt, e.StartedAt.Add(attendance.EpisodeTimeout), e.PredecessorID, e.Reason, raw, live.AttendanceDigest(raw))
		if err != nil {
			return err
		}
	}
	raw := scheduleJSON(start)
	var predecessor string
	if scan.Generation > 1 {
		predecessor = scheduleKey("attendance-scan", e.ID, scan.Generation-1)
	}
	_, err := tx.Exec(ctx, `INSERT INTO app.attendance_scans(id,episode_id,generation,predecessor_id,started_at,deadline,operation_id,body,body_sha256) VALUES($1,$2,$3,NULLIF($4,'')::uuid,$5,$6,$7,$8,$9)`, scan.ID, e.ID, scan.Generation, predecessor, scan.StartedAt, scan.StartedAt.Add(attendance.ScanTimeout), operation, raw, live.AttendanceDigest(raw))
	if err != nil {
		return err
	}
	return s.insertTaskAt(ctx, tx, start.Task, "", operation)
}
