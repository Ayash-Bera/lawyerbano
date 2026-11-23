package db

import (
	"context"
	"encoding/json"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/jackc/pgx/v5"
)

type attendanceReviewCommand struct {
	ClassID string
	Request attendance.ReviewRequest
}

func (s *AttendanceStore) RequestReview(ctx context.Context, session identity.Session, key, class string, in attendance.ReviewRequest) (attendance.Receipt, error) {
	var out attendance.Receipt
	if !canonicalID(key) || !canonicalID(class) || !canonicalID(session.Account.ID) || in.Validate() != nil {
		return out, attendance.ErrValidation
	}
	p, err := s.proof(ctx, key, "")
	if err != nil {
		return out, err
	}
	ctx = withLiveAuthorityAnchors(ctx, session.Account.ID)
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		if err := s.checkLearning(ctx, tx, p.Learning); err != nil {
			return live.Authority{}, err
		}
		c, _, _, err := s.classChainAt(ctx, tx, class)
		if err != nil {
			return live.Authority{}, err
		}
		if _, err = s.reader(ctx, tx, session, c.Class, false); err != nil {
			return live.Authority{}, err
		}
		_, authority, err := s.access.browserActor(ctx, tx, session, "student")
		return authority, err
	}
	body := attendanceReviewCommand{class, in}
	raw, err := s.access.critical(ctx, liveCommand{ID: key, Kind: "attendance_review", ActorID: session.Account.ID, ResourceKind: "class", ResourceID: class, Payload: body}, auth, nil, func(ctx context.Context, tx pgx.Tx) (any, error) {
		c, root, _, err := s.classChainAt(ctx, tx, class)
		if err != nil {
			return nil, err
		}
		es, err := s.historicalEnrollmentsAt(ctx, tx, c.Class.BatchID, session.Account.ID)
		if err != nil {
			return nil, err
		}
		if len(es) != 1 {
			return nil, identity.ErrForbidden
		}
		e := es[0]
		var evaluation, manifest string
		var revision, review uint64
		if err = tx.QueryRow(ctx, `SELECT h.evaluation_id,h.revision,h.review_revision,m.body_sha256 FROM app.attendance_heads h
 JOIN app.attendance_evaluations e ON e.id=h.evaluation_id JOIN app.attendance_manifests m ON m.id=e.manifest_id
 WHERE h.logical_class_id=$1 AND h.enrollment_id=$2 FOR UPDATE OF h`, root, e.EnrollmentID).Scan(&evaluation, &revision, &review, &manifest); err != nil {
			return nil, err
		}
		if revision != in.Revision || review != in.ReviewRevision || manifest != in.SourceManifestSHA256 || review >= 1<<53-1 {
			return nil, live.ErrConflict
		}
		if _, _, err = s.evaluationAt(ctx, tx, evaluation); err != nil {
			return nil, err
		}
		review++
		encoded := scheduleJSON(body)
		if _, err = tx.Exec(ctx, `INSERT INTO app.attendance_reviews(id,batch_id,logical_class_id,enrollment_id,student_id,evaluation_id,revision,actor_id,operation_id,kind,reason,source_ref,body,body_sha256)
 VALUES($1,$2,$3,$4,$5,$6,$7,$5,$1,'request',$8,'',$9,$10)`, key, c.Class.BatchID, root, e.EnrollmentID, e.StudentID, evaluation, review, in.Reason, encoded, live.AttendanceDigest(encoded)); err != nil {
			return nil, err
		}
		if _, err = tx.Exec(ctx, "UPDATE app.attendance_heads SET pending_review=true,review_revision=$3 WHERE logical_class_id=$1 AND enrollment_id=$2", root, e.EnrollmentID, review); err != nil {
			return nil, err
		}
		return attendance.Receipt{OperationID: key, State: "confirmed", Revision: revision, ReviewRevision: review}, nil
	})
	if err == nil && json.Unmarshal(raw, &out) != nil {
		return out, live.ErrRecovery
	}
	return out, attendanceError(err)
}
