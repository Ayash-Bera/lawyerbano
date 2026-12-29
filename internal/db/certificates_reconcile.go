package db

import (
	"bytes"
	"context"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/jackc/pgx/v5"
)

// Applied effects retain their original result while confirmation is recovered.
func (s *CertificateStore) ReconcileCertificates(parent context.Context) error {
	if err := s.ready(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	for n := 0; n < 20; n++ {
		var id, state, kind string
		err := s.pool.QueryRow(ctx, `SELECT id,state,kind FROM app.certificate_operations
 WHERE (state='prepared' AND prepared_until<=clock_timestamp())
 OR state='applied'
 ORDER BY created_at,id LIMIT 1`).Scan(&id, &state, &kind)
		if errors.Is(err, pgx.ErrNoRows) {
			if err = s.reconcileCertificateScheduling(ctx); err != nil {
				return err
			}
			return s.closeCertificateCommands(ctx)
		}
		if err != nil {
			return err
		}
		if kind == "command_close" || kind == "command_fence" {
			var rootID string
			err = s.pool.QueryRow(ctx, "SELECT root_operation_id FROM app.certificate_capacity_charges WHERE operation_id=$1", id).Scan(&rootID)
			if err != nil {
				return err
			}
			root, readErr := withCertificateTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (certificateOperation, error) {
				return scanCertificateOperation(tx.QueryRow(ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", rootID))
			})
			if readErr != nil {
				return readErr
			}
			err = s.finishCertificateCommand(ctx, root, kind)
		} else if state == "applied" {
			var aborted bool
			if err = s.pool.QueryRow(ctx, "SELECT coalesce(convert_from(result,'UTF8')::jsonb->>'error','')='operation_aborted' FROM app.certificate_operations WHERE id=$1", id).Scan(&aborted); err != nil {
				return err
			}
			if aborted {
				err = s.abortCertificatePreparation(ctx, id)
			} else {
				err = s.settleAppliedCertificate(ctx, id)
			}
		} else {
			err = s.abortCertificatePreparation(ctx, id)
		}
		if err != nil {
			return err
		}
	}
	return s.certificateUnsettledAt(ctx)
}

func (s *CertificateStore) reconcileCertificateScheduling(ctx context.Context) error {
	for n := 0; n < 20; n++ {
		var source string
		err := s.pool.QueryRow(ctx, `SELECT t.source_operation FROM app.certificate_tasks t JOIN app.certificate_operations o ON o.id=t.source_operation WHERE t.state='pending' AND t.msg_id IS NULL AND t.admission_until>clock_timestamp() AND o.state='confirmed' ORDER BY t.id LIMIT 1`).Scan(&source)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err = s.scheduleTasks(ctx, source); err != nil {
			return err
		}
	}
	return nil
}

func (s *CertificateStore) certificateUnsettledAt(ctx context.Context) error {
	var unsettled bool
	err := s.pool.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.certificate_operations WHERE state<>'confirmed' AND prepared_until<=clock_timestamp())").Scan(&unsettled)
	if err != nil {
		return err
	}
	if unsettled {
		return certificates.ErrExhausted
	}
	return nil
}

func (s *CertificateStore) abortCertificatePreparation(ctx context.Context, id string) error {
	p, err := s.proof(ctx, id, "")
	if err != nil {
		return err
	}
	var original certificateOperation
	for _, o := range p.History.Operations {
		if o.ID == id {
			original = o
		}
	}
	if original.ID == "" {
		return certificates.ErrRecovery
	}
	if s.counted {
		var in certificateIntent
		if certificateDecode(original.Intent, &in) != nil {
			return certificates.ErrRecovery
		}
		check := func(ctx context.Context, tx pgx.Tx) error { return s.background(ctx, tx, in.Authority) }
		if err = withCertificateTxErr(certificateFinalContext(ctx, check), s.pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := s.lockProof(ctx, tx, p, original.ActorID); err != nil {
				return err
			}
			if err := check(ctx, tx); err != nil {
				return err
			}
			return s.checkProof(ctx, tx, p)
		}); err != nil {
			return err
		}
	}
	if err = s.journal.Record(ctx, recovery.Evidence{OperationID: id, Kind: "certificate_" + original.Kind, Stage: "intent", Body: original.Intent}); err != nil {
		return certificates.ErrRecovery
	}
	p, err = s.proof(ctx, id, "intent")
	if err != nil {
		return err
	}
	o, err := withCertificateTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (certificateOperation, error) {
		if err := s.lockProof(ctx, tx, p, original.ActorID); err != nil {
			return original, err
		}
		current, err := scanCertificateOperation(tx.QueryRow(ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", id))
		if err != nil {
			return current, err
		}
		if !bytes.Equal(current.Intent, original.Intent) {
			return current, certificates.ErrRecovery
		}
		if s.counted {
			var in certificateIntent
			if certificateDecode(current.Intent, &in) != nil {
				return current, certificates.ErrRecovery
			}
			if err = s.background(ctx, tx, in.Authority); err != nil {
				return current, err
			}
		}
		if current.State == "applied" {
			var result certificateResult
			if certificateDecode(current.Result, &result) != nil || result.Error != "operation_aborted" {
				return current, certificates.ErrRecovery
			}
			return current, nil
		}
		if current.State != "prepared" {
			return current, certificates.ErrConflict
		}
		var in certificateIntent
		if certificateDecode(current.Intent, &in) != nil {
			return current, certificates.ErrRecovery
		}
		result := certificateResult{Error: "operation_aborted", Receipt: certificates.Receipt{OperationID: id, ResourceID: id, State: "rejected"}, Data: in.Candidate}
		if current.TaskID == "" {
			var change certificates.Change
			if certificateDecode(in.Request, &change) != nil || change.Validate() != nil {
				return current, certificates.ErrRecovery
			}
			result.Receipt.Revision = change.ExpectedRevision + 1
			if change.FamilyID != "" {
				result.Receipt.ResourceID = change.FamilyID
			}
		}
		current.Result = certificateJSON(result)
		tag, err := tx.Exec(ctx, "UPDATE app.certificate_operations SET state='applied',result=$2 WHERE id=$1 AND state='prepared' AND prepared_until<=clock_timestamp()", id, current.Result)
		if err != nil {
			return current, err
		}
		if tag.RowsAffected() != 1 {
			return current, certificates.ErrConflict
		}
		current.State = "applied"
		return current, certificateBump(ctx, tx)
	})
	if err != nil {
		return err
	}
	if err = s.journal.Record(ctx, recovery.Evidence{OperationID: id, Kind: "certificate_" + o.Kind, Stage: "applied", Body: certificateReceipt(o)}); err != nil {
		return certificates.ErrRecovery
	}
	p, err = s.proof(ctx, id, "applied")
	if err != nil {
		return err
	}
	return withCertificateTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.lockProof(ctx, tx, p, o.ActorID); err != nil {
			return err
		}
		current, err := scanCertificateOperation(tx.QueryRow(ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", id))
		if err != nil {
			return err
		}
		if current.State != "applied" || !bytes.Equal(current.Intent, o.Intent) || !bytes.Equal(current.Result, o.Result) {
			return certificates.ErrRecovery
		}
		var in certificateIntent
		if certificateDecode(o.Intent, &in) != nil {
			return certificates.ErrRecovery
		}
		if s.counted {
			if err = s.background(ctx, tx, in.Authority); err != nil {
				return err
			}
		}
		family := ""
		switch o.Kind {
		case "finalize":
			if _, err = tx.Exec(ctx, "UPDATE app.certificate_curricula SET pending_operation=NULL WHERE batch_id=$1 AND pending_operation=$2", o.BatchID, o.ID); err != nil {
				return err
			}
		case "evaluate":
			var candidate certificateEvaluation
			if certificateDecode(in.Candidate, &candidate) != nil {
				return certificates.ErrRecovery
			}
			family = candidate.FamilyID
		case "revoke", "reissue", "correct_name":
			var candidate certificateCorrection
			if certificateDecode(in.Candidate, &candidate) != nil {
				return certificates.ErrRecovery
			}
			family = candidate.FamilyID
		case "render_reserve", "render":
		default:
			return certificates.ErrRecovery
		}
		if family != "" {
			if _, err = tx.Exec(ctx, "UPDATE app.certificate_families SET pending_operation=NULL WHERE id=$1 AND batch_id=$2 AND pending_operation=$3", family, o.BatchID, o.ID); err != nil {
				return err
			}
		}
		if _, err = tx.Exec(ctx, "UPDATE app.certificate_operations SET state='confirmed' WHERE id=$1 AND state='applied'", o.ID); err != nil {
			return err
		}
		if o.TaskID != "" {
			if _, err = tx.Exec(ctx, "SELECT app.exhaust_aborted_certificate_task($1)", o.ID); err != nil {
				return err
			}
		}
		return certificateBump(ctx, tx)
	})
}
