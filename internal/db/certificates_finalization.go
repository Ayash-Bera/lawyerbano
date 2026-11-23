package db

import (
	"bytes"
	"context"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type certificateTask struct {
	FinalizationID   string `json:"finalization_id"`
	EnrollmentID     string `json:"enrollment_id,omitempty"`
	After            string `json:"after,omitempty"`
	IssueID          string `json:"issue_id,omitempty"`
	FamilyID         string `json:"family_id,omitempty"`
	Name             string `json:"name,omitempty"`
	ExpectedRevision uint64 `json:"expected_revision,omitempty"`
}

func (s *CertificateStore) Change(ctx context.Context, session identity.Session, c certificates.Change) (certificates.Receipt, error) {
	if err := c.Validate(); err != nil {
		return certificates.Receipt{}, err
	}
	if err := s.ready(); err != nil {
		return certificates.Receipt{}, err
	}
	if c.Kind != "finalize" {
		return s.correct(ctx, session, c)
	}
	if s.attendance == nil {
		return certificates.Receipt{}, certificates.ErrUnavailable
	}
	var f certificates.FinalizationSnapshot
	old, readErr := withCertificateTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (certificateOperation, error) {
		return scanCertificateOperation(tx.QueryRow(ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", c.Key))
	})
	if readErr == nil {
		var intent certificateIntent
		if certificateDecode(old.Intent, &intent) != nil || certificateDecode(intent.Candidate, &f) != nil {
			return certificates.Receipt{}, certificates.ErrRecovery
		}
	} else if !errors.Is(readErr, pgx.ErrNoRows) {
		return certificates.Receipt{}, readErr
	} else {
		classes, fence, err := s.attendance.ProofFinalization(ctx, c.BatchID)
		if err != nil {
			return certificates.Receipt{}, err
		}
		h, err := certificates.CurriculumHash(c.BatchID, classes)
		if err != nil || h != c.CurriculumSHA256 {
			return certificates.Receipt{}, certificates.ErrConflict
		}
		for i := range fence.Classes {
			fence.Classes[i].Heads = nil
		}
		fence.CurriculumRevision = c.ExpectedRevision + 1
		fence.CurriculumSHA256 = h
		f = certificates.FinalizationSnapshot{ID: c.Key, BatchID: c.BatchID, Revision: c.ExpectedRevision + 1, CurriculumSHA256: h, Classes: classes, Fence: fence, ActorID: session.Account.ID, CompletionDate: c.CompletionDate, Approval: s.options.Approval}
	}
	var check func(context.Context, pgx.Tx) error
	refresh := func(ctx context.Context) error {
		var err error
		check, err = s.attendance.PrepareCertificateFence(ctx, f.Fence)
		if err == nil && check == nil {
			return certificates.ErrRecovery
		}
		return err
	}
	authorize := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		a, err := s.actor(ctx, tx, session, true)
		if err != nil {
			return a, err
		}
		if check == nil {
			return a, certificates.ErrRecovery
		}
		return a, check(ctx, tx)
	}
	build := func(ctx context.Context, tx pgx.Tx) (any, error) {
		var revision uint64
		var head, pending *string
		if _, err := tx.Exec(ctx, "INSERT INTO app.certificate_curricula(batch_id) VALUES($1) ON CONFLICT DO NOTHING", c.BatchID); err != nil {
			return nil, err
		}
		if err := tx.QueryRow(ctx, "SELECT revision,head_id,pending_operation FROM app.certificate_curricula WHERE batch_id=$1 FOR UPDATE", c.BatchID).Scan(&revision, &head, &pending); err != nil {
			return nil, err
		}
		if revision != c.ExpectedRevision || pending != nil {
			return nil, certificates.ErrConflict
		}
		if head != nil {
			f.ParentID = *head
		}
		if err := tx.QueryRow(ctx, "SELECT b.course_id,c.title,b.title FROM app.batches b JOIN app.courses c ON c.id=b.course_id WHERE b.id=$1 FOR SHARE OF b,c", c.BatchID).Scan(&f.CourseID, &f.CourseTitle, &f.BatchTitle); err != nil {
			return nil, err
		}
		now, err := certificateTime(ctx, tx)
		if err != nil {
			return nil, err
		}
		if err = f.Approval.Validate(now); err != nil {
			return nil, err
		}
		date, err := time.Parse("2006-01-02", c.CompletionDate)
		if err != nil || date.Format("2006-01-02") > now.In(time.FixedZone("IST", 19800)).Format("2006-01-02") {
			return nil, certificates.ErrValidation
		}
		f.FinalizedAt = now
		account, err := currentAccount(ctx, tx, session.Account.ID)
		if err != nil {
			return nil, err
		}
		f.AuthorityRevision = account.Revision
		return f, nil
	}
	reserve := func(ctx context.Context, tx pgx.Tx, o certificateOperation, _ certificateIntent) (certificateResult, error) {
		tag, err := tx.Exec(ctx, "UPDATE app.certificate_curricula SET pending_operation=$2 WHERE batch_id=$1 AND revision=$3 AND pending_operation IS NULL", c.BatchID, o.ID, c.ExpectedRevision)
		if err == nil && tag.RowsAffected() != 1 {
			err = certificates.ErrConflict
		}
		return certificateResult{}, err
	}
	apply := func(ctx context.Context, tx pgx.Tx, o certificateOperation, i certificateIntent) (certificateResult, error) {
		var snap certificates.FinalizationSnapshot
		if err := certificateDecode(i.Candidate, &snap); err != nil {
			return certificateResult{}, err
		}
		var pending string
		var revision uint64
		if err := tx.QueryRow(ctx, "SELECT coalesce(pending_operation::text,''),revision FROM app.certificate_curricula WHERE batch_id=$1 FOR UPDATE", c.BatchID).Scan(&pending, &revision); err != nil {
			return certificateResult{}, err
		}
		if pending != o.ID || revision != c.ExpectedRevision {
			return certificateResult{}, certificates.ErrConflict
		}
		body := certificateJSON(snap)
		classes := certificateJSON(struct {
			BatchID string                        `json:"batch_id"`
			Classes []attendance.ClassDisposition `json:"classes"`
		}{snap.BatchID, snap.Classes})
		_, err := tx.Exec(ctx, "INSERT INTO app.certificate_finalizations(id,batch_id,course_id,revision,parent_id,curriculum_hash,snapshot,snapshot_hash) VALUES($1,$2,$3,$4,nullif($5,'')::uuid,$6,$7,$8)", o.ID, snap.BatchID, snap.CourseID, snap.Revision, snap.ParentID, hashBytes(classes), body, hashBytes(body))
		if err != nil {
			return certificateResult{}, err
		}
		return certificateResult{Receipt: certificates.Receipt{OperationID: o.ID, ResourceID: o.ID, Revision: snap.Revision, State: "confirmed"}, Data: i.Candidate}, nil
	}
	confirm := func(ctx context.Context, tx pgx.Tx, o certificateOperation, i certificateIntent) (certificateResult, error) {
		var snap certificates.FinalizationSnapshot
		if err := certificateDecode(i.Candidate, &snap); err != nil {
			return certificateResult{}, err
		}
		tag, err := tx.Exec(ctx, "UPDATE app.certificate_curricula SET head_id=$2,revision=$3,pending_operation=NULL WHERE batch_id=$1 AND pending_operation=$2 AND revision=$4", c.BatchID, o.ID, snap.Revision, c.ExpectedRevision)
		if err == nil && tag.RowsAffected() != 1 {
			err = certificates.ErrConflict
		}
		if err != nil {
			return certificateResult{}, err
		}
		return certificateResult{}, insertCertificateTask(ctx, tx, o.ID, o.ID, o.ActorID, o.BatchID, "certificate_evaluate", certificateTask{FinalizationID: o.ID})
	}
	ctx = certificateFenceContext(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if check == nil {
			return certificates.ErrRecovery
		}
		return check(ctx, tx)
	})
	r, err := s.critical(ctx, certificateCommand{ID: c.Key, Kind: c.Kind, ActorID: session.Account.ID, BatchID: c.BatchID, Request: c, Refresh: refresh, Replay: func(ctx context.Context, tx pgx.Tx) (live.Authority, error) { return s.actor(ctx, tx, session, true) }}, authorize, build, reserve, apply, confirm)
	if err != nil {
		return r, err
	}
	return r, s.scheduleTasks(ctx, c.Key)
}

func insertCertificateTask(ctx context.Context, tx pgx.Tx, id, source, actor, batch, kind string, body certificateTask) error {
	raw := certificateJSON(body)
	o, err := scanCertificateOperation(tx.QueryRow(ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", source))
	if err != nil {
		return err
	}
	if o.ActorID != actor || o.BatchID != batch {
		return certificates.ErrRecovery
	}
	_, err = tx.Exec(ctx, "INSERT INTO app.certificate_tasks(id,source_operation,actor_id,batch_id,kind,body,body_hash,admitted_at,admission_until,state) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,CASE WHEN $9>clock_timestamp() THEN 'pending' ELSE 'exhausted' END) ON CONFLICT(id) DO NOTHING", id, source, actor, batch, kind, raw, hashBytes(raw), o.AdmittedAt, o.AdmissionUntil)
	if err != nil {
		return err
	}
	var got []byte
	var op, k, owner, scope string
	var admitted, until time.Time
	if err = tx.QueryRow(ctx, "SELECT body,source_operation,kind,actor_id,batch_id,admitted_at,admission_until FROM app.certificate_tasks WHERE id=$1", id).Scan(&got, &op, &k, &owner, &scope, &admitted, &until); err != nil {
		return err
	}
	if !bytes.Equal(got, raw) || op != source || k != kind || owner != actor || scope != batch || !admitted.Equal(o.AdmittedAt) || !until.Equal(o.AdmissionUntil) {
		return certificates.ErrConflict
	}
	return nil
}
func (s *CertificateStore) scheduleTasks(ctx context.Context, source string) error {
	ctx = context.WithValue(ctx, certificateFenceKey{}, false)
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return err
	}
	return withCertificateTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.lockProof(ctx, tx, p); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, "SELECT id FROM app.certificate_tasks WHERE source_operation=$1 AND msg_id IS NULL AND state='pending' ORDER BY id LIMIT 101", source)
		if err != nil {
			return err
		}
		var ids []string
		for rows.Next() {
			var id string
			if err = rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		if len(ids) > 100 {
			return certificates.ErrUnavailable
		}
		for _, id := range ids {
			var msg int64
			if err = tx.QueryRow(ctx, "SELECT app.enqueue_certificate_task($1)", id).Scan(&msg); err != nil {
				return err
			}
		}
		return s.checkProof(ctx, tx, p)
	})
}
func certificateTaskID(parent, kind, value string) string {
	return uuid.NewSHA1(uuid.MustParse(parent), []byte(kind+":"+value)).String()
}
func loadCertificateFinalization(ctx context.Context, tx pgx.Tx, id string) (certificates.FinalizationSnapshot, error) {
	var f certificates.FinalizationSnapshot
	var raw, hash []byte
	if err := tx.QueryRow(ctx, "SELECT snapshot,snapshot_hash FROM app.certificate_finalizations WHERE id=$1", id).Scan(&raw, &hash); err != nil {
		return f, err
	}
	if !bytes.Equal(hashBytes(raw), hash) || certificateDecode(raw, &f) != nil || f.ID != id {
		return f, certificates.ErrRecovery
	}
	o, err := scanCertificateOperation(tx.QueryRow(ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", id))
	if err != nil {
		return f, err
	}
	i, err := certificateConfirmedCandidate(o)
	if err != nil || o.Kind != "finalize" || !bytes.Equal(i.Candidate, raw) {
		return f, certificates.ErrRecovery
	}
	f.Journal = attendance.JournalRef{OperationID: o.ID, IntentSHA256: certificateHash(o.Intent), ReceiptSHA256: certificateHash(certificateReceipt(o)), SourceEpoch: o.Epoch}
	return f, nil
}
func checkCertificateCurriculum(ctx context.Context, tx pgx.Tx, f certificates.FinalizationSnapshot) error {
	var head string
	var revision uint64
	var pending *string
	if err := tx.QueryRow(ctx, "SELECT coalesce(head_id::text,''),revision,pending_operation FROM app.certificate_curricula WHERE batch_id=$1 FOR SHARE", f.BatchID).Scan(&head, &revision, &pending); err != nil {
		return err
	}
	if head != f.ID || revision != f.Revision || pending != nil {
		return certificates.ErrStale
	}
	return nil
}
