package db

import (
	"bytes"
	"context"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/jackc/pgx/v5"
)

func (s *AttendanceStore) publishCanceledAttendance(ctx context.Context, session identity.Session, key, class string, in attendance.ReconcileRequest, candidate attendancePublicationCandidate, proof liveViewProof) (attendance.Receipt, error) {
	out := attendance.Receipt{OperationID: key, State: "pending", Revision: in.ExpectedClassRevision}
	if candidate.Disposition != "canceled" || candidate.Source.Class.Cancellation == nil || len(candidate.Evaluations) != 0 {
		return out, live.ErrRecovery
	}
	base := scheduleKey("attendance-canceled-publication", key, key)
	op, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (string, error) {
		return attendanceStepAt(ctx, tx, base, "attendance_publish", "class", class)
	})
	if err != nil {
		return out, err
	}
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
		fresh, err := s.sourceAt(ctx, tx, class, candidate.Source.SourceEpoch)
		if err != nil {
			return a, err
		}
		if !sameAttendanceSource(fresh, candidate.Source) {
			return a, live.ErrConflict
		}
		return a, nil
	}
	_, err = s.access.critical(ctx, liveCommand{ID: op, Kind: "attendance_publish", ActorID: session.Account.ID, ResourceKind: "class", ResourceID: class, Payload: candidate.Publication}, auth, nil, func(ctx context.Context, tx pgx.Tx) (any, error) {
		fresh, err := s.publicationCandidateAt(ctx, tx, candidate.Source, nil)
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(scheduleJSON(fresh), scheduleJSON(candidate)) {
			return nil, live.ErrConflict
		}
		if err = s.publishAt(ctx, tx, op, candidate); err != nil {
			return nil, err
		}
		return candidate.Publication, nil
	})
	if err != nil {
		return out, attendanceError(err)
	}
	out.State = "confirmed"
	return out, nil
}
