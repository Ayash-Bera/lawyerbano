package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/jackc/pgx/v5"
)

type attendanceEvaluationBody struct {
	ID, ParentID, ManifestID                     string
	Revision, ReviewRevision, CorrectionRevision uint64
	Class                                        attendance.ClassSourceRef
	Enrollment                                   attendance.EnrollmentRef
	SourceManifestSHA256                         string
	Evaluation                                   attendance.Evaluation
	ReviewHold                                   bool
}

type attendancePublication struct {
	ClassID, LogicalClassID, BatchID, ManifestID, ManifestSHA256, EvaluationRoot string
	EvaluationCount                                                              int
	ExpectedHeadsSHA256                                                          string
	CorrectionID                                                                 string
	EventRoot                                                                    string
	Revision                                                                     uint64
	Disposition                                                                  string
}

type AttendanceFenceProof struct {
	proof       liveViewProof
	fenceSHA256 string
}

func (s *AttendanceStore) manifestAt(ctx context.Context, tx pgx.Tx, id string) (attendance.SourceManifestV1, string, error) {
	var source attendance.SourceManifestV1
	var raw []byte
	var digest, class, batch, logical, operation string
	var revision uint64
	if err := tx.QueryRow(ctx, "SELECT body,body_sha256,class_id,batch_id,logical_class_id,class_revision,operation_id FROM app.attendance_manifests WHERE id=$1", id).Scan(&raw, &digest, &class, &batch, &logical, &revision, &operation); err != nil {
		return source, "", err
	}
	if json.Unmarshal(raw, &source) != nil || !bytes.Equal(raw, scheduleJSON(source)) || live.AttendanceDigest(raw) != digest || source.Class.ClassID != class || source.Class.BatchID != batch || source.Class.LogicalClassID != logical || source.Class.ClassRevision != revision {
		return source, "", live.ErrRecovery
	}
	if _, err := attendanceJournalAt(ctx, tx, operation); err != nil {
		return source, "", err
	}
	for _, correction := range source.Corrections {
		record, ref, err := s.correctionAt(ctx, tx, correction.Journal.OperationID)
		if err != nil {
			return source, "", err
		}
		if record.ClassID != class || record.BatchID != batch || record.LogicalClassID != logical || correction.Journal != ref || correction.Source != record.Source || correction.EnrollmentID != record.EnrollmentID || !bytes.Equal(scheduleJSON(correction.Change), scheduleJSON(record.Request.Change)) {
			return source, "", live.ErrRecovery
		}
	}
	return source, digest, nil
}

func (s *AttendanceStore) publicationAt(ctx context.Context, tx pgx.Tx, operation string) (attendancePublication, attendance.JournalRef, error) {
	var p attendancePublication
	var raw []byte
	var digest, manifest, root string
	var count int
	var revision uint64
	var logical string
	if err := tx.QueryRow(ctx, "SELECT body,body_sha256,manifest_id,evaluation_count,evaluation_root,revision,logical_class_id FROM app.attendance_publications WHERE operation_id=$1", operation).Scan(&raw, &digest, &manifest, &count, &root, &revision, &logical); err != nil {
		return p, attendance.JournalRef{}, err
	}
	if json.Unmarshal(raw, &p) != nil || !bytes.Equal(raw, scheduleJSON(p)) || live.AttendanceDigest(raw) != digest || p.ManifestID != manifest || p.EvaluationCount != count || p.EvaluationRoot != root || p.Revision != revision || p.LogicalClassID != logical {
		return p, attendance.JournalRef{}, live.ErrRecovery
	}
	o, _, err := scheduleOperation(ctx, tx, operation, "attendance_publish", "class", p.ClassID, p)
	if err != nil || scheduleApplied(o, p) != nil {
		return p, attendance.JournalRef{}, live.ErrRecovery
	}
	ref, err := attendanceJournal(o)
	if err != nil {
		return p, ref, err
	}
	rows, err := tx.Query(ctx, "SELECT id,body,body_sha256 FROM app.attendance_evaluations WHERE operation_id=$1 ORDER BY id", operation)
	if err != nil {
		return p, ref, err
	}
	h := sha256.New()
	actual := 0
	for rows.Next() {
		var id, digest string
		var body []byte
		if err = rows.Scan(&id, &body, &digest); err != nil {
			rows.Close()
			return p, ref, err
		}
		if live.AttendanceDigest(body) != digest {
			rows.Close()
			return p, ref, live.ErrRecovery
		}
		_, _ = h.Write([]byte(id + ":" + digest + "\n"))
		actual++
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return p, ref, err
	}
	if actual != p.EvaluationCount || hex.EncodeToString(h.Sum(nil)) != p.EvaluationRoot {
		return p, ref, live.ErrRecovery
	}
	rows, err = tx.Query(ctx, "SELECT id,body,body_sha256 FROM app.attendance_outbox WHERE operation_id=$1 ORDER BY id", operation)
	if err != nil {
		return p, ref, err
	}
	h = sha256.New()
	actual = 0
	for rows.Next() {
		var id, digest string
		var body []byte
		if err = rows.Scan(&id, &body, &digest); err != nil {
			rows.Close()
			return p, ref, err
		}
		if live.AttendanceDigest(body) != digest {
			rows.Close()
			return p, ref, live.ErrRecovery
		}
		_, _ = h.Write([]byte(id + ":" + digest + "\n"))
		actual++
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return p, ref, err
	}
	if actual != p.EvaluationCount || hex.EncodeToString(h.Sum(nil)) != p.EventRoot {
		return p, ref, live.ErrRecovery
	}
	return p, ref, nil
}

func (s *AttendanceStore) evaluationAt(ctx context.Context, tx pgx.Tx, id string) (attendance.FinalAttendanceRef, attendanceEvaluationBody, error) {
	var out attendance.FinalAttendanceRef
	var body attendanceEvaluationBody
	var raw []byte
	var operation, manifest, digest string
	var final bool
	if err := tx.QueryRow(ctx, `SELECT body,body_sha256,operation_id,manifest_id,final,batch_id,logical_class_id,class_id,class_revision,
 enrollment_id,student_id,revision,status,attended_ms,teaching_ms,required_ms,review_revision,correction_revision
 FROM app.attendance_evaluations WHERE id=$1`, id).Scan(&raw, &digest, &operation, &manifest, &final, &out.BatchID, &out.LogicalClassID, &out.ClassID, &out.ClassRevision, &out.EnrollmentID, &out.StudentID, &out.Revision, &out.Status, &out.AttendedMS, &out.TeachingMS, &out.RequiredMS, &out.ReviewRevision, &out.CorrectionRevision); err != nil {
		return out, body, err
	}
	if json.Unmarshal(raw, &body) != nil || !bytes.Equal(raw, scheduleJSON(body)) || live.AttendanceDigest(raw) != digest || body.ID != id || body.ManifestID != manifest || body.Class.BatchID != out.BatchID || body.Class.ClassID != out.ClassID || body.Class.ClassRevision != out.ClassRevision || body.Class.LogicalClassID != out.LogicalClassID || body.Enrollment.EnrollmentID != out.EnrollmentID || body.Enrollment.StudentID != out.StudentID || body.Revision != out.Revision || body.ReviewRevision != out.ReviewRevision || body.CorrectionRevision != out.CorrectionRevision || body.Evaluation.Result.Status != out.Status || body.Evaluation.Result.AttendedMS != out.AttendedMS || body.Evaluation.Result.TeachingMS != out.TeachingMS || body.Evaluation.RequiredMS != out.RequiredMS || body.Evaluation.Final != final {
		return out, body, live.ErrRecovery
	}
	p, ref, err := s.publicationAt(ctx, tx, operation)
	if err != nil {
		return out, body, err
	}
	source, sourceDigest, err := s.manifestAt(ctx, tx, manifest)
	if err != nil {
		return out, body, err
	}
	if p.ManifestID != manifest || sourceDigest != body.SourceManifestSHA256 || p.ManifestSHA256 != sourceDigest || source.Class.ClassID != out.ClassID || source.Policy != attendance.PolicyVersion {
		return out, body, live.ErrRecovery
	}
	var pages []live.AttendanceReportPage
	if source.Scan.ID != "" {
		scan, loaded, err := s.sealedScanAt(ctx, tx, source.Scan.ID)
		if err != nil || !bytes.Equal(scheduleJSON(scan), scheduleJSON(source.Scan)) {
			return out, body, live.ErrRecovery
		}
		pages = loaded
	}
	now, err := scheduleClock(ctx, tx)
	if err != nil {
		return out, body, err
	}
	computed := attendance.ReconcileSource(source, pages, now)
	matched := false
	for _, value := range computed {
		if value.EnrollmentID == out.EnrollmentID {
			if body.ReviewHold {
				if body.ParentID == "" || body.Revision > 500 {
					return out, body, live.ErrRecovery
				}
				_, previous, err := s.evaluationAt(ctx, tx, body.ParentID)
				if err != nil || !previous.Evaluation.Final || bytes.Equal(scheduleJSON(previous.Evaluation), scheduleJSON(value)) {
					return out, body, live.ErrRecovery
				}
				value = attendanceHeldSuccessor(value)
			}
			matched = bytes.Equal(scheduleJSON(value), scheduleJSON(body.Evaluation))
		}
	}
	if !matched {
		return out, body, live.ErrRecovery
	}
	out.EvaluationID, out.EvaluationSHA256, out.PolicyVersion, out.SourceManifestSHA256, out.Journal = id, digest, source.Policy, sourceDigest, ref
	return out, body, nil
}

func (s *AttendanceStore) ResolveFinalAttendance(ctx context.Context, want attendance.FinalAttendanceRef) (attendance.FinalAttendanceRef, error) {
	if !canonicalID(want.EvaluationID) {
		return attendance.FinalAttendanceRef{}, attendance.ErrValidation
	}
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return attendance.FinalAttendanceRef{}, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (attendance.FinalAttendanceRef, error) {
		if err := s.check(ctx, tx, p); err != nil {
			return attendance.FinalAttendanceRef{}, err
		}
		got, body, err := s.evaluationAt(ctx, tx, want.EvaluationID)
		if err != nil {
			return got, err
		}
		if !body.Evaluation.Final || (got.Status != attendance.Present && got.Status != attendance.Absent) || !bytes.Equal(scheduleJSON(want), scheduleJSON(got)) {
			return attendance.FinalAttendanceRef{}, attendance.ErrConflict
		}
		return got, nil
	})
}

func (s *AttendanceStore) finalizationAt(ctx context.Context, tx pgx.Tx, batch string, epoch int64) ([]attendance.ClassDisposition, attendance.CurrentFence, error) {
	fence := attendance.CurrentFence{BatchID: batch, VerificationEpoch: epoch, Classes: []attendance.ClassFence{}}
	rows, err := tx.Query(ctx, "SELECT id FROM app.classes WHERE batch_id=$1 ORDER BY id", batch)
	if err != nil {
		return nil, fence, err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return nil, fence, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, fence, err
	}
	classes := []attendance.ClassDisposition{}
	seen := map[string]bool{}
	for _, id := range ids {
		c, root, replacements, err := s.classChainAt(ctx, tx, id)
		if err != nil {
			return nil, fence, err
		}
		if c.Class.ReplacementID != nil {
			continue
		}
		if seen[root] {
			return nil, fence, live.ErrRecovery
		}
		seen[root] = true
		var manifest, operation, currentClass, kind string
		var revision, review, publicationRevision uint64
		if err = tx.QueryRow(ctx, "SELECT manifest_id,operation_id,class_id,class_revision,disposition,review_revision,publication_revision FROM app.attendance_class_heads WHERE logical_class_id=$1 AND batch_id=$2", root, batch).Scan(&manifest, &operation, &currentClass, &revision, &kind, &review, &publicationRevision); err != nil {
			return nil, fence, attendance.ErrIncomplete
		}
		if currentClass != id || c.Class.Revision != revision || kind != "held" && kind != "canceled" {
			return nil, fence, attendance.ErrIncomplete
		}
		source, digest, err := s.manifestAt(ctx, tx, manifest)
		if err != nil {
			return nil, fence, err
		}
		fresh, err := s.sourceAt(ctx, tx, id, source.SourceEpoch)
		if err != nil {
			return nil, fence, err
		}
		if !sameAttendanceSource(source, fresh) {
			return nil, fence, attendance.ErrConflict
		}
		p, ref, err := s.publicationAt(ctx, tx, operation)
		if err != nil {
			return nil, fence, err
		}
		if p.ManifestID != manifest || p.ManifestSHA256 != digest {
			return nil, fence, live.ErrRecovery
		}
		var latest, count, actualReview uint64
		if err = tx.QueryRow(ctx, `SELECT max(revision),count(*),count(*) FILTER(WHERE prior_manifest IS NOT NULL AND prior_manifest<>manifest_id)
 FROM (SELECT revision,manifest_id,lag(manifest_id) OVER(ORDER BY revision) AS prior_manifest
 FROM app.attendance_publications WHERE logical_class_id=$1) publications`, root).Scan(&latest, &count, &actualReview); err != nil {
			return nil, fence, err
		}
		if p.Revision != latest || p.Revision != publicationRevision || p.Disposition != kind || count != latest || review != actualReview {
			return nil, fence, live.ErrRecovery
		}
		classes = append(classes, attendance.ClassDisposition{Kind: attendance.DispositionKind(kind), BatchID: batch, LogicalClassID: root, ClassID: id, ClassRevision: revision, SourceManifestSHA256: digest, Journal: ref, ReplacementClassIDs: replacements})
		fence.Classes = append(fence.Classes, attendance.ClassFence{LogicalClassID: root, ClassID: id, ClassRevision: revision, ReviewRevision: review, SourceManifestSHA256: digest, Disposition: attendance.DispositionKind(kind)})
	}
	sort.Slice(classes, func(i, j int) bool { return classes[i].LogicalClassID < classes[j].LogicalClassID })
	sort.Slice(fence.Classes, func(i, j int) bool { return fence.Classes[i].LogicalClassID < fence.Classes[j].LogicalClassID })
	return classes, fence, nil
}

func (s *AttendanceStore) ProofFinalization(ctx context.Context, batch string) ([]attendance.ClassDisposition, attendance.CurrentFence, error) {
	if !canonicalID(batch) {
		return nil, attendance.CurrentFence{}, attendance.ErrValidation
	}
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return nil, attendance.CurrentFence{}, err
	}
	type result struct {
		classes []attendance.ClassDisposition
		fence   attendance.CurrentFence
	}
	out, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (result, error) {
		if err := s.check(ctx, tx, p); err != nil {
			return result{}, err
		}
		classes, fence, err := s.finalizationAt(ctx, tx, batch, p.Live.History.Epoch)
		return result{classes, fence}, err
	})
	return out.classes, out.fence, err
}

func (s *AttendanceStore) compareFenceAt(ctx context.Context, tx pgx.Tx, want attendance.CurrentFence, p liveViewProof) error {
	if err := s.check(ctx, tx, p); err != nil {
		return err
	}
	_, got, err := s.finalizationAt(ctx, tx, want.BatchID, p.Live.History.Epoch)
	if err != nil {
		return err
	}
	if got.VerificationEpoch != want.VerificationEpoch || len(got.Classes) != len(want.Classes) {
		return attendance.ErrConflict
	}
	for i, c := range want.Classes {
		if i > 0 && want.Classes[i-1].LogicalClassID >= c.LogicalClassID {
			return attendance.ErrValidation
		}
		base := c
		base.Heads = nil
		if !bytes.Equal(scheduleJSON(base), scheduleJSON(got.Classes[i])) {
			return attendance.ErrConflict
		}
		for j, head := range c.Heads {
			if j > 0 && c.Heads[j-1].EnrollmentID >= head.EnrollmentID {
				return attendance.ErrValidation
			}
			var actual attendance.HeadFence
			if err = tx.QueryRow(ctx, `SELECT h.enrollment_id,h.evaluation_id,e.body_sha256,h.revision,h.review_revision,h.pending_review
 FROM app.attendance_heads h JOIN app.attendance_evaluations e ON e.id=h.evaluation_id
 WHERE h.batch_id=$1 AND h.logical_class_id=$2 AND h.enrollment_id=$3 FOR SHARE OF h`, want.BatchID, c.LogicalClassID, head.EnrollmentID).Scan(&actual.EnrollmentID, &actual.EvaluationID, &actual.EvaluationSHA256, &actual.Revision, &actual.ReviewRevision, &actual.PendingReview); err != nil {
				return err
			}
			if actual != head || actual.PendingReview {
				return attendance.ErrConflict
			}
			if err = s.checkAttendanceHeadAt(ctx, tx, c.LogicalClassID, actual.EnrollmentID, actual.EvaluationID, actual.Revision, actual.ReviewRevision, actual.PendingReview); err != nil {
				return err
			}
			ref, body, err := s.evaluationAt(ctx, tx, actual.EvaluationID)
			if err != nil {
				return err
			}
			if !body.Evaluation.Final || ref.SourceManifestSHA256 != c.SourceManifestSHA256 || ref.ClassID != c.ClassID || (ref.Status != attendance.Present && ref.Status != attendance.Absent) {
				return attendance.ErrConflict
			}
		}
	}
	return nil
}

func (s *AttendanceStore) PrepareAttendanceFence(ctx context.Context, fence attendance.CurrentFence) (*AttendanceFenceProof, error) {
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return nil, err
	}
	err = withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error { return s.compareFenceAt(ctx, tx, fence, p) })
	if err != nil {
		return nil, err
	}
	return &AttendanceFenceProof{proof: p, fenceSHA256: live.AttendanceDigest(scheduleJSON(fence))}, nil
}

func (s *AttendanceStore) CheckAttendanceFenceAt(ctx context.Context, tx pgx.Tx, fence attendance.CurrentFence, proof *AttendanceFenceProof) error {
	if ctx == nil || tx == nil || proof == nil || live.AttendanceDigest(scheduleJSON(fence)) != proof.fenceSHA256 {
		return attendance.ErrConflict
	}
	return s.compareFenceAt(ctx, tx, fence, proof.proof)
}

func (s *AttendanceStore) PrepareCertificateFence(ctx context.Context, fence attendance.CurrentFence) (func(context.Context, pgx.Tx) error, error) {
	var frozen attendance.CurrentFence
	if err := json.Unmarshal(scheduleJSON(fence), &frozen); err != nil {
		return nil, attendance.ErrValidation
	}
	proof, err := s.PrepareAttendanceFence(ctx, frozen)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, tx pgx.Tx) error { return s.CheckAttendanceFenceAt(ctx, tx, frozen, proof) }, nil
}

func (s *AttendanceStore) ProofEnrollment(ctx context.Context, batch, enrollment string) ([]attendance.FinalAttendanceRef, attendance.CurrentFence, error) {
	if !canonicalID(batch) || !canonicalID(enrollment) {
		return nil, attendance.CurrentFence{}, attendance.ErrValidation
	}
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return nil, attendance.CurrentFence{}, err
	}
	type result struct {
		refs  []attendance.FinalAttendanceRef
		fence attendance.CurrentFence
	}
	out, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (result, error) {
		var out result
		if err := s.check(ctx, tx, p); err != nil {
			return out, err
		}
		enrollments, err := s.historicalEnrollmentsAt(ctx, tx, batch, "")
		if err != nil {
			return out, err
		}
		found := false
		for _, e := range enrollments {
			if e.EnrollmentID == enrollment {
				found = true
			}
		}
		if !found {
			return out, attendance.ErrNotFound
		}
		_, out.fence, err = s.finalizationAt(ctx, tx, batch, p.Live.History.Epoch)
		if err != nil {
			return out, err
		}
		out.refs = []attendance.FinalAttendanceRef{}
		for i := range out.fence.Classes {
			c := &out.fence.Classes[i]
			if c.Disposition == attendance.DispositionCanceled {
				continue
			}
			var head attendance.HeadFence
			if err = tx.QueryRow(ctx, `SELECT h.enrollment_id,h.evaluation_id,e.body_sha256,h.revision,h.review_revision,h.pending_review
 FROM app.attendance_heads h JOIN app.attendance_evaluations e ON e.id=h.evaluation_id
 WHERE h.batch_id=$1 AND h.logical_class_id=$2 AND h.enrollment_id=$3`, batch, c.LogicalClassID, enrollment).Scan(&head.EnrollmentID, &head.EvaluationID, &head.EvaluationSHA256, &head.Revision, &head.ReviewRevision, &head.PendingReview); err != nil {
				return out, err
			}
			if head.PendingReview {
				return out, attendance.ErrIncomplete
			}
			if err = s.checkAttendanceHeadAt(ctx, tx, c.LogicalClassID, head.EnrollmentID, head.EvaluationID, head.Revision, head.ReviewRevision, head.PendingReview); err != nil {
				return out, err
			}
			ref, body, err := s.evaluationAt(ctx, tx, head.EvaluationID)
			if err != nil {
				return out, err
			}
			if !body.Evaluation.Final || ref.SourceManifestSHA256 != c.SourceManifestSHA256 || ref.ClassID != c.ClassID || ref.Revision != head.Revision || (ref.Status != attendance.Present && ref.Status != attendance.Absent) {
				return out, attendance.ErrIncomplete
			}
			c.Heads = []attendance.HeadFence{head}
			out.refs = append(out.refs, ref)
		}
		return out, nil
	})
	return out.refs, out.fence, err
}
