package db

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type certificateChild struct {
	ID, Kind string
	Body     certificateTask
}
type certificateEvaluation struct {
	FinalizationID                                             string
	Acceptance                                                 *certificates.Acceptance
	FamilyID, IssueID, PreviousID, Serial, PublicID, OldStatus string
	ExpectedRevision, Revision, NameRevision                   uint64
	Snapshot                                                   certificates.DocumentSnapshot
	Approval                                                   certificates.Approval
	Tasks                                                      []certificateChild
}

func (s *CertificateStore) taskRecord(ctx context.Context, m jobs.Message) (certificateTaskRecord, error) {
	return withCertificateTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (certificateTaskRecord, error) {
		return loadCertificateTask(ctx, tx, m.OperationKey)
	})
}
func certificatePurchaseAt(ctx context.Context, tx pgx.Tx, order, batch string) (certificates.Enrollment, error) {
	var e certificates.Enrollment
	var outbox string
	err := tx.QueryRow(ctx, `SELECT e.order_id,e.student_id,e.batch_id,p.id FROM app.purchase_enrollments e JOIN app.purchase_outbox p ON p.order_id=e.order_id AND p.kind='invoice' WHERE e.order_id=$1 AND e.batch_id=$2`, order, batch).Scan(&e.ID, &e.StudentID, &e.BatchID, &outbox)
	if err != nil {
		return e, err
	}
	source, err := documentSourceAt(ctx, tx, outbox, false)
	if err != nil {
		return e, err
	}
	if source.Kind != "invoice" || source.OrderID != order || source.ActorID != e.StudentID || source.Order.Snapshot.Quote.BatchID != batch {
		return e, certificates.ErrRecovery
	}
	original, err := scanFinancial(tx.QueryRow(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE id=$1", order))
	if err != nil {
		return e, err
	}
	if err = learningOriginalPurchase(original, source.Order); err != nil {
		return e, err
	}
	e.OrderID = order
	e.CaptureSHA256 = hex.EncodeToString(source.Hash)
	return e, nil
}
func (s *CertificateStore) EvaluateTask(parent context.Context, m jobs.Message) error {
	if s.attendance == nil || s.payments == nil || s.payments.journal == nil || m.Kind != "certificate_evaluate" {
		return certificates.ErrUnavailable
	}
	ctx := certificateWorkContext(parent, m)
	task, err := s.taskRecord(ctx, m)
	if err != nil {
		return err
	}
	operation := certificateTaskID(task.ID, "operation", "evaluate")
	var f certificates.FinalizationSnapshot
	var refs []attendance.FinalAttendanceRef
	var fence attendance.CurrentFence
	var check func(context.Context, pgx.Tx) error
	var finance financialHistory
	refresh := func(ctx context.Context) error {
		var existing certificateEvaluation
		old, readErr := withCertificateTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (certificateOperation, error) {
			return scanCertificateOperation(tx.QueryRow(ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", operation))
		})
		if readErr == nil {
			var in certificateIntent
			if certificateDecode(old.Intent, &in) != nil || certificateDecode(in.Candidate, &existing) != nil || existing.FinalizationID != task.Body.FinalizationID || (task.Body.EnrollmentID != "" && (existing.Acceptance == nil || existing.Acceptance.Enrollment.ID != task.Body.EnrollmentID)) {
				return certificates.ErrRecovery
			}
		} else if !errors.Is(readErr, pgx.ErrNoRows) {
			return readErr
		}
		var err error
		finance, err = s.payments.verifiedHistory(ctx)
		if err != nil {
			return err
		}
		f, err = withCertificateTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (certificates.FinalizationSnapshot, error) {
			return loadCertificateFinalization(ctx, tx, task.Body.FinalizationID)
		})
		if err != nil {
			return err
		}
		if task.Body.EnrollmentID == "" {
			fence = f.Fence
		} else if existing.Acceptance != nil {
			refs = existing.Acceptance.Refs
			fence = existing.Acceptance.Fence
		} else {
			refs, fence, err = s.attendance.ProofEnrollment(ctx, task.BatchID, task.Body.EnrollmentID)
			if err != nil {
				return err
			}
			fence.CurriculumRevision = f.Revision
			fence.CurriculumSHA256 = f.CurriculumSHA256
		}
		for _, ref := range refs {
			resolved, err := s.attendance.ResolveFinalAttendance(ctx, ref)
			if err != nil {
				return err
			}
			if resolved != ref {
				return certificates.ErrRecovery
			}
		}
		check, err = s.attendance.PrepareCertificateFence(ctx, fence)
		if err == nil && check == nil {
			return certificates.ErrRecovery
		}
		return err
	}
	baseAuth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		source, err := scanCertificateOperation(tx.QueryRow(ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", task.Source))
		if err != nil {
			return live.Authority{}, err
		}
		in, err := certificateConfirmedCandidate(source)
		if err != nil {
			return live.Authority{}, certificates.ErrRecovery
		}
		return in.Authority, s.background(ctx, tx, in.Authority)
	}
	authorize := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		a, err := baseAuth(ctx, tx)
		if err != nil {
			return a, err
		}
		if err = learningFinanceCurrent(ctx, tx, finance); err != nil {
			return a, err
		}
		if check == nil {
			return a, certificates.ErrRecovery
		}
		if err = check(ctx, tx); err != nil {
			return a, err
		}
		original, err := scanCertificateOperation(tx.QueryRow(ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", operation))
		if err == nil {
			var intent certificateIntent
			var allocation certificateEvaluation
			if certificateDecode(original.Intent, &intent) != nil || certificateDecode(intent.Candidate, &allocation) != nil {
				return a, certificates.ErrRecovery
			}
			if err = certificateIdentityCurrent(ctx, tx, allocation); err != nil {
				return a, err
			}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return a, err
		}
		return a, checkCertificateCurriculum(ctx, tx, f)
	}
	build := func(ctx context.Context, tx pgx.Tx) (any, error) {
		v := certificateEvaluation{FinalizationID: f.ID, Tasks: []certificateChild{}}
		if task.Body.EnrollmentID == "" {
			rows, err := tx.Query(ctx, "SELECT order_id FROM app.purchase_enrollments WHERE batch_id=$1 AND ($2='' OR order_id>nullif($2,'')::uuid) ORDER BY order_id LIMIT 21", task.BatchID, task.Body.After)
			if err != nil {
				return nil, err
			}
			var orders []string
			for rows.Next() {
				var id string
				if err = rows.Scan(&id); err != nil {
					rows.Close()
					return nil, err
				}
				orders = append(orders, id)
			}
			err = rows.Err()
			rows.Close()
			if err != nil {
				return nil, err
			}
			more := len(orders) > 20
			if more {
				orders = orders[:20]
			}
			for _, order := range orders {
				if _, err = certificatePurchaseAt(ctx, tx, order, task.BatchID); err != nil {
					return nil, err
				}
				v.Tasks = append(v.Tasks, certificateChild{ID: certificateTaskID(f.ID, "enrollment", order), Kind: "certificate_evaluate", Body: certificateTask{FinalizationID: f.ID, EnrollmentID: order}})
			}
			if more {
				after := orders[len(orders)-1]
				v.Tasks = append(v.Tasks, certificateChild{ID: certificateTaskID(f.ID, "page", after), Kind: "certificate_evaluate", Body: certificateTask{FinalizationID: f.ID, After: after}})
			}
			return v, nil
		}
		e, err := certificatePurchaseAt(ctx, tx, task.Body.EnrollmentID, task.BatchID)
		if err != nil {
			return nil, err
		}
		acceptance, err := certificates.Accept(operation, e, f, refs, fence)
		if err != nil {
			return nil, err
		}
		v.Acceptance = &acceptance
		v.FamilyID = certificateTaskID(e.ID, "family", certificates.CertificateType)
		if task.Body.FamilyID != "" && task.Body.FamilyID != v.FamilyID {
			return nil, certificates.ErrConflict
		}
		_, err = tx.Exec(ctx, "INSERT INTO app.certificate_families(id,student_id,batch_id,order_id,kind) VALUES($1,$2,$3,$4,$5) ON CONFLICT(id) DO NOTHING", v.FamilyID, e.StudentID, e.BatchID, e.OrderID, certificates.CertificateType)
		if err != nil {
			return nil, err
		}
		var pending *string
		err = tx.QueryRow(ctx, `SELECT f.revision,coalesce(f.head_id::text,''),f.pending_operation,coalesce(s.status,'') FROM app.certificate_families f LEFT JOIN app.certificate_status s ON s.issue_id=f.head_id WHERE f.id=$1 AND f.student_id=$2 AND f.batch_id=$3 AND f.order_id=$4 FOR UPDATE OF f`, v.FamilyID, e.StudentID, e.BatchID, e.OrderID).Scan(&v.ExpectedRevision, &v.PreviousID, &pending, &v.OldStatus)
		if err != nil {
			return nil, err
		}
		if pending != nil || task.Body.FamilyID != "" && task.Body.ExpectedRevision != v.ExpectedRevision {
			return nil, certificates.ErrConflict
		}
		v.Revision = v.ExpectedRevision + 1
		if acceptance.Outcome.Status != certificates.Qualifying || v.PreviousID != "" && task.Body.FamilyID == "" {
			return v, nil
		}
		if v.OldStatus == "valid" || v.OldStatus == "pending" {
			return nil, certificates.ErrConflict
		}
		now, err := certificateTime(ctx, tx)
		if err != nil {
			return nil, err
		}
		if err = f.Approval.Validate(now); err != nil {
			return nil, err
		}
		student, err := currentAccount(ctx, tx, e.StudentID)
		if err != nil {
			return nil, err
		}
		name := student.Name
		if task.Body.Name != "" {
			name = task.Body.Name
		}
		if !certificates.Text(name, 200) {
			return nil, certificates.ErrUnavailable
		}
		v.IssueID = uuid.NewString()
		v.NameRevision = student.Revision
		v.Approval = f.Approval
		serial := make([]byte, 16)
		public := make([]byte, 32)
		if _, err = rand.Read(serial); err != nil {
			return nil, err
		}
		if _, err = rand.Read(public); err != nil {
			return nil, err
		}
		v.Serial = "LB-C-" + strings.ToUpper(hex.EncodeToString(serial))
		v.PublicID = base64.RawURLEncoding.EncodeToString(public)
		var collision bool
		if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.certificate_issues WHERE id=$1 OR serial=$2 OR public_id=$3)", v.IssueID, v.Serial, v.PublicID).Scan(&collision); err != nil {
			return nil, err
		}
		if collision {
			return nil, certificates.ErrConflict
		}
		v.Snapshot = certificates.DocumentSnapshot{SchemaVersion: 1, Kind: "certificate", DocumentID: v.IssueID, TemplateID: "lawyerbano-certificate-v1", TemplateVersion: 1, Locale: "en-IN", Serial: v.Serial, IssuedAt: now, Name: name, Course: f.CourseTitle, Batch: f.BatchTitle, CompletionDate: f.CompletionDate, AttendanceBasis: f.Approval.AttendanceBasis, Operator: f.Approval.Operator, Signatory: f.Approval.Signatory, ContentVersion: f.Approval.Version}
		v.Tasks = append(v.Tasks, certificateChild{ID: certificateTaskID(operation, "render", v.IssueID), Kind: "certificate_render", Body: certificateTask{FinalizationID: f.ID, EnrollmentID: e.ID, FamilyID: v.FamilyID, IssueID: v.IssueID, ExpectedRevision: v.Revision}})
		return v, nil
	}
	reserve := func(ctx context.Context, tx pgx.Tx, o certificateOperation, in certificateIntent) (certificateResult, error) {
		var v certificateEvaluation
		if certificateDecode(in.Candidate, &v) != nil {
			return certificateResult{}, certificates.ErrRecovery
		}
		if v.Acceptance == nil {
			return certificateResult{}, nil
		}
		tag, err := tx.Exec(ctx, "UPDATE app.certificate_families SET pending_operation=$2 WHERE id=$1 AND revision=$3 AND pending_operation IS NULL", v.FamilyID, o.ID, v.ExpectedRevision)
		if err == nil && tag.RowsAffected() != 1 {
			err = certificates.ErrConflict
		}
		return certificateResult{}, err
	}
	apply := func(ctx context.Context, tx pgx.Tx, o certificateOperation, in certificateIntent) (certificateResult, error) {
		var v certificateEvaluation
		if certificateDecode(in.Candidate, &v) != nil {
			return certificateResult{}, certificates.ErrRecovery
		}
		if v.Acceptance != nil {
			a := v.Acceptance
			e := a.Enrollment
			body := certificateJSON(a)
			if _, err := tx.Exec(ctx, "INSERT INTO app.certificate_acceptances(id,family_id,student_id,batch_id,order_id,finalization_id,outcome,body,body_hash) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)", o.ID, v.FamilyID, e.StudentID, e.BatchID, e.OrderID, f.ID, a.Outcome.Status, body, hashBytes(body)); err != nil {
				return certificateResult{}, err
			}
			if v.IssueID != "" {
				raw := certificateJSON(v.Snapshot)
				_, err := tx.Exec(ctx, `INSERT INTO app.certificate_issues(id,family_id,revision,acceptance_id,operation_id,previous_id,serial,public_id,snapshot,snapshot_hash,issued_at,record_until,document_until,public_until,retention_policy) VALUES($1,$2,$3,$4,$4,nullif($5,'')::uuid,$6,$7,$8,$9,$10,$11,$12,$13,$14)`, v.IssueID, v.FamilyID, v.Revision, o.ID, v.PreviousID, v.Serial, v.PublicID, raw, hashBytes(raw), v.Snapshot.IssuedAt, v.Approval.RecordUntil, v.Approval.DocumentUntil, v.Approval.PublicUntil, v.Approval.RetentionPolicy)
				if err != nil {
					return certificateResult{}, err
				}
				if err = certificateSetStatus(ctx, tx, v.IssueID, v.FamilyID, o.ID, "pending", "", f.ID); err != nil {
					return certificateResult{}, err
				}
			}
		}
		return certificateResult{Receipt: certificates.Receipt{OperationID: o.ID, ResourceID: v.FamilyID, Revision: v.Revision, State: "confirmed"}, Data: in.Candidate}, nil
	}
	confirm := func(ctx context.Context, tx pgx.Tx, o certificateOperation, in certificateIntent) (certificateResult, error) {
		var v certificateEvaluation
		if certificateDecode(in.Candidate, &v) != nil {
			return certificateResult{}, certificates.ErrRecovery
		}
		if v.Acceptance != nil {
			if v.Acceptance.Outcome.Status == certificates.NotQualifying && v.OldStatus == "valid" {
				if err := certificateSetStatus(ctx, tx, v.PreviousID, v.FamilyID, o.ID, "revoked", "eligibility_changed", f.ID); err != nil {
					return certificateResult{}, err
				}
				if err := certificateNotification(ctx, tx, v.PreviousID, o.ID, v.Acceptance.Enrollment.StudentID, "revoked"); err != nil {
					return certificateResult{}, err
				}
			}
			head := v.PreviousID
			if v.IssueID != "" {
				head = v.IssueID
			}
			tag, err := tx.Exec(ctx, "UPDATE app.certificate_families SET revision=$2,head_id=nullif($3,'')::uuid,pending_operation=NULL WHERE id=$1 AND revision=$4 AND pending_operation=$5", v.FamilyID, v.Revision, head, v.ExpectedRevision, o.ID)
			if err != nil {
				return certificateResult{}, err
			}
			if tag.RowsAffected() != 1 {
				return certificateResult{}, certificates.ErrConflict
			}
		}
		for _, child := range v.Tasks {
			if err := insertCertificateTask(ctx, tx, child.ID, o.ID, o.ActorID, o.BatchID, child.Kind, child.Body); err != nil {
				return certificateResult{}, err
			}
		}
		return certificateResult{}, nil
	}
	ctx = certificateFenceContext(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if check == nil {
			return certificates.ErrRecovery
		}
		return check(ctx, tx)
	})
	var anchors []string
	if task.Body.EnrollmentID != "" {
		var student string
		err = withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
			return tx.QueryRow(ctx, "SELECT student_id FROM app.purchase_enrollments WHERE order_id=$1 AND batch_id=$2", task.Body.EnrollmentID, task.BatchID).Scan(&student)
		})
		if err != nil {
			return err
		}
		anchors = append(anchors, student)
	}
	_, err = s.critical(ctx, certificateCommand{ID: operation, Kind: "evaluate", ActorID: task.ActorID, BatchID: task.BatchID, TaskID: task.ID, Anchors: anchors, Request: task.Body, Refresh: refresh, Replay: baseAuth}, authorize, build, reserve, apply, confirm)
	if err != nil {
		return err
	}
	if err = s.scheduleTasks(ctx, operation); err != nil {
		return err
	}
	return s.completeTask(ctx, m)
}
func certificateIdentityCurrent(ctx context.Context, tx pgx.Tx, v certificateEvaluation) error {
	if v.IssueID == "" {
		return nil
	}
	if v.Acceptance == nil || v.NameRevision == 0 {
		return certificates.ErrRecovery
	}
	a, err := currentAccount(ctx, tx, v.Acceptance.Enrollment.StudentID)
	if err != nil {
		return err
	}
	if a.Revision != v.NameRevision || a.Blocked || !a.EmailVerified || !a.ProfileComplete {
		return certificates.ErrStale
	}
	_, err = liveAuthorityAt(ctx, tx, a.ID)
	return err
}
func (s *CertificateStore) completeTask(ctx context.Context, m jobs.Message) error {
	task, err := s.taskRecord(ctx, m)
	if err != nil {
		return err
	}
	ctx, f, student, err := s.prepareTaskFence(ctx, task)
	if err != nil {
		return err
	}
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return err
	}
	return withCertificateTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		t, err := loadCertificateTask(ctx, tx, m.OperationKey)
		if err != nil {
			return err
		}
		if err = s.lockProof(ctx, tx, p, append([]string{t.ActorID}, certificateOptionalAnchor(student)...)...); err != nil {
			return err
		}
		if err = s.taskAuthority(ctx, tx, t); err != nil {
			return err
		}
		if err = s.checkProof(ctx, tx, p); err != nil {
			return err
		}
		if err = checkCertificateCurriculum(ctx, tx, f); err != nil {
			return err
		}
		var ok bool
		if err = tx.QueryRow(ctx, "SELECT app.complete_certificate_delivery($1,$2,$3,$4)", m.ID, m.ReadCount, m.Kind, m.OperationKey).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return certificates.ErrStale
		}
		return nil
	})
}
