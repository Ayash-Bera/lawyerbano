package db

import (
	"context"
	"errors"
	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/jackc/pgx/v5"
)

type certificateCorrection struct {
	FamilyID, IssueID, FinalizationID, StudentID string
	Revision                                     uint64
	Status                                       string
}

func (s *CertificateStore) correct(ctx context.Context, session identity.Session, c certificates.Change) (certificates.Receipt, error) {
	authorize := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) { return s.actor(ctx, tx, session, true) }
	build := func(ctx context.Context, tx pgx.Tx) (any, error) {
		v := certificateCorrection{FamilyID: c.FamilyID}
		var pending *string
		err := tx.QueryRow(ctx, `SELECT f.student_id,f.revision,coalesce(f.head_id::text,''),f.pending_operation,coalesce(s.status,''),coalesce(c.head_id::text,'')
   FROM app.certificate_families f LEFT JOIN app.certificate_status s ON s.issue_id=f.head_id
   JOIN app.certificate_curricula c ON c.batch_id=f.batch_id WHERE f.id=$1 AND f.batch_id=$2 FOR UPDATE OF f`, c.FamilyID, c.BatchID).Scan(&v.StudentID, &v.Revision, &v.IssueID, &pending, &v.Status, &v.FinalizationID)
		if err != nil {
			return nil, err
		}
		if v.Revision != c.ExpectedRevision || pending != nil || v.IssueID == "" || v.FinalizationID == "" {
			return nil, certificates.ErrConflict
		}
		if c.Kind == "revoke" && v.Status != "valid" && v.Status != "pending" {
			return nil, certificates.ErrConflict
		}
		if c.Kind == "reissue" && v.Status != "revoked" && v.Status != "held" {
			return nil, certificates.ErrConflict
		}
		if c.Kind == "correct_name" && v.Status != "valid" && v.Status != "pending" && v.Status != "revoked" && v.Status != "held" {
			return nil, certificates.ErrConflict
		}
		return v, nil
	}
	reserve := func(ctx context.Context, tx pgx.Tx, o certificateOperation, _ certificateIntent) (certificateResult, error) {
		tag, err := tx.Exec(ctx, "UPDATE app.certificate_families SET pending_operation=$2 WHERE id=$1 AND batch_id=$3 AND revision=$4 AND pending_operation IS NULL", c.FamilyID, o.ID, c.BatchID, c.ExpectedRevision)
		if err == nil && tag.RowsAffected() != 1 {
			err = certificates.ErrConflict
		}
		return certificateResult{}, err
	}
	apply := func(ctx context.Context, tx pgx.Tx, o certificateOperation, i certificateIntent) (certificateResult, error) {
		var v certificateCorrection
		if err := certificateDecode(i.Candidate, &v); err != nil {
			return certificateResult{}, err
		}
		var head, pending string
		var rev uint64
		if err := tx.QueryRow(ctx, "SELECT coalesce(head_id::text,''),coalesce(pending_operation::text,''),revision FROM app.certificate_families WHERE id=$1 FOR UPDATE", v.FamilyID).Scan(&head, &pending, &rev); err != nil {
			return certificateResult{}, err
		}
		if head != v.IssueID || pending != o.ID || rev != v.Revision {
			return certificateResult{}, certificates.ErrConflict
		}
		if v.Status == "valid" || v.Status == "pending" {
			if err := certificateSetStatus(ctx, tx, v.IssueID, v.FamilyID, o.ID, "revoked", c.Reason, c.SourceRef); err != nil {
				return certificateResult{}, err
			}
		}
		return certificateResult{Receipt: certificates.Receipt{OperationID: o.ID, ResourceID: v.FamilyID, Revision: v.Revision + 1, State: "confirmed"}, Data: certificateJSON(v)}, nil
	}
	confirm := func(ctx context.Context, tx pgx.Tx, o certificateOperation, i certificateIntent) (certificateResult, error) {
		var v certificateCorrection
		if err := certificateDecode(i.Candidate, &v); err != nil {
			return certificateResult{}, err
		}
		tag, err := tx.Exec(ctx, "UPDATE app.certificate_families SET revision=revision+1,pending_operation=NULL WHERE id=$1 AND revision=$2 AND pending_operation=$3", v.FamilyID, v.Revision, o.ID)
		if err == nil && tag.RowsAffected() != 1 {
			err = certificates.ErrConflict
		}
		if err != nil {
			return certificateResult{}, err
		}
		if v.Status == "valid" || v.Status == "pending" {
			if err = certificateNotification(ctx, tx, v.IssueID, o.ID, v.StudentID, "revoked"); err != nil {
				return certificateResult{}, err
			}
		}
		if c.Kind != "revoke" {
			var order string
			if err = tx.QueryRow(ctx, "SELECT order_id FROM app.certificate_families WHERE id=$1", v.FamilyID).Scan(&order); err != nil {
				return certificateResult{}, err
			}
			err = insertCertificateTask(ctx, tx, certificateTaskID(o.ID, "replacement", v.FamilyID), o.ID, o.ActorID, o.BatchID, "certificate_evaluate", certificateTask{FinalizationID: v.FinalizationID, EnrollmentID: order, FamilyID: v.FamilyID, Name: c.Name, ExpectedRevision: v.Revision + 1})
		}
		return certificateResult{}, err
	}
	r, err := s.critical(ctx, certificateCommand{ID: c.Key, Kind: c.Kind, ActorID: session.Account.ID, BatchID: c.BatchID, Request: c}, authorize, build, reserve, apply, confirm)
	if err != nil {
		return r, err
	}
	return r, s.scheduleTasks(ctx, c.Key)
}
func certificateSetStatus(ctx context.Context, tx pgx.Tx, issue, family, operation, status, reason, source string) error {
	id := certificateTaskID(operation, "status", issue)
	current := certificateRecord{View: certificates.Certificate{ID: issue, FamilyID: family}}
	err := tx.QueryRow(ctx, "SELECT history_id,status,revision FROM app.certificate_status WHERE issue_id=$1 AND family_id=$2", issue, family).Scan(&current.HistoryID, &current.View.Status, &current.StatusRevision)
	if err == nil {
		if err = certificateCurrentStatusProof(ctx, tx, current); err != nil {
			return err
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	revision := current.StatusRevision + 1
	if _, err := tx.Exec(ctx, "INSERT INTO app.certificate_status_history(id,issue_id,operation_id,status,reason,source_ref,revision,previous_id) VALUES($1,$2,$3,$4,$5,$6,$7,nullif($8,'')::uuid)", id, issue, operation, status, reason, source, revision, current.HistoryID); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, "INSERT INTO app.certificate_status(issue_id,family_id,history_id,status,revision) VALUES($1,$2,$3,$4,$5) ON CONFLICT(issue_id) DO UPDATE SET history_id=EXCLUDED.history_id,status=EXCLUDED.status,revision=EXCLUDED.revision WHERE app.certificate_status.family_id=EXCLUDED.family_id AND app.certificate_status.revision=EXCLUDED.revision-1", issue, family, id, status, revision)
	if err == nil && tag.RowsAffected() != 1 {
		return certificates.ErrConflict
	}
	return err
}
func certificateNotification(ctx context.Context, tx pgx.Tx, issue, op, student, kind string) error {
	_, err := tx.Exec(ctx, "INSERT INTO app.certificate_notifications(id,issue_id,operation_id,student_id,kind) VALUES($1,$2,$3,$4,$5) ON CONFLICT(issue_id,operation_id,kind) DO NOTHING", certificateTaskID(op, "notification:"+kind, issue), issue, op, student, kind)
	return err
}
