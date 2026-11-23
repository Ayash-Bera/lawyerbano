package db

import (
	"bytes"
	"context"
	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/jackc/pgx/v5"
)

func certificateCurrentStatusProof(ctx context.Context, tx pgx.Tx, v certificateRecord) error {
	rows, err := tx.Query(ctx, "SELECT id,status,revision,coalesce(previous_id::text,'') FROM app.certificate_status_history WHERE issue_id=$1 ORDER BY revision LIMIT 5", v.View.ID)
	if err != nil {
		return err
	}
	type link struct {
		id, status, previous string
		revision             uint64
	}
	var history []link
	for rows.Next() {
		var h link
		if err = rows.Scan(&h.id, &h.status, &h.revision, &h.previous); err != nil {
			rows.Close()
			return err
		}
		history = append(history, h)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if len(history) < 1 || len(history) > 4 {
		return certificates.ErrRecovery
	}
	previous, status := "", ""
	for n, h := range history {
		legal := n == 0 && h.status == "pending" || status == "pending" && (h.status == "valid" || h.status == "revoked") || status == "valid" && h.status == "revoked" || status == "revoked" && h.status == "replaced"
		if h.revision != uint64(n+1) || h.previous != previous || !legal {
			return certificates.ErrRecovery
		}
		row := certificateRecord{HistoryID: h.id, View: certificates.Certificate{ID: v.View.ID, FamilyID: v.View.FamilyID, Status: h.status}}
		if err = certificateStatusProof(ctx, tx, row); err != nil {
			return err
		}
		previous, status = h.id, h.status
	}
	if previous != v.HistoryID || status != v.View.Status || v.StatusRevision != uint64(len(history)) {
		return certificates.ErrRecovery
	}
	return nil
}

func certificateStatusProof(ctx context.Context, tx pgx.Tx, v certificateRecord) error {
	var operation, status, reason, source string
	err := tx.QueryRow(ctx, "SELECT operation_id,status,reason,source_ref FROM app.certificate_status_history WHERE id=$1 AND issue_id=$2", v.HistoryID, v.View.ID).Scan(&operation, &status, &reason, &source)
	if err != nil {
		return err
	}
	if status != v.View.Status || v.HistoryID != certificateTaskID(operation, "status", v.View.ID) {
		return certificates.ErrRecovery
	}
	o, err := scanCertificateOperation(tx.QueryRow(ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", operation))
	if err != nil {
		return err
	}
	var in certificateIntent
	var result certificateResult
	if o.State != "confirmed" || certificateDecode(o.Intent, &in) != nil || certificateDecode(o.Result, &result) != nil || result.Error != "" || !bytes.Equal(result.Data, in.Candidate) {
		return certificates.ErrRecovery
	}
	valid := false
	switch o.Kind {
	case "evaluate":
		var a certificateEvaluation
		if certificateDecode(in.Candidate, &a) == nil {
			valid = a.FamilyID == v.View.FamilyID && ((status == "pending" && a.IssueID == v.View.ID && reason == "" && source == a.FinalizationID) || (status == "revoked" && a.PreviousID == v.View.ID && a.OldStatus == "valid" && a.Acceptance != nil && a.Acceptance.Outcome.Status == certificates.NotQualifying && reason == "eligibility_changed" && source == a.FinalizationID))
		}
	case "revoke", "reissue", "correct_name":
		var c certificates.Change
		var a certificateCorrection
		valid = certificateDecode(in.Request, &c) == nil && certificateDecode(in.Candidate, &a) == nil && a.IssueID == v.View.ID && a.FamilyID == v.View.FamilyID && (a.Status == "valid" || a.Status == "pending") && status == "revoked" && reason == c.Reason && source == c.SourceRef
	case "render":
		var artifact certificates.Artifact
		if certificateDecode(in.Candidate, &artifact) == nil && artifact.Validate() == nil {
			origin, err := scanCertificateOperation(tx.QueryRow(ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", artifact.OperationID))
			if err != nil {
				return err
			}
			var allocation certificateEvaluation
			var original certificateIntent
			if origin.State == "confirmed" && origin.Kind == "evaluate" && certificateDecode(origin.Intent, &original) == nil && certificateDecode(original.Candidate, &allocation) == nil {
				valid = allocation.FamilyID == v.View.FamilyID && allocation.IssueID == artifact.IssueID && ((status == "valid" && artifact.IssueID == v.View.ID && reason == "" && source == allocation.FinalizationID) || (status == "replaced" && allocation.PreviousID == v.View.ID && reason == "replacement_issued" && source == artifact.IssueID))
			}
		}
	}
	if !valid {
		return certificates.ErrRecovery
	}
	return nil
}
