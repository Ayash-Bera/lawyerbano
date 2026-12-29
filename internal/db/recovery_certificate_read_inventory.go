package db

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/jackc/pgx/v5"
)

type commandInventoryOriginal struct {
	id, kind, state string
	intent, receipt []byte
}

func commandInventoryMembership(originals []commandInventoryOriginal, records []recovery.Evidence, own string) (map[string]bool, error) {
	if len(originals) > recovery.MaxActiveOperations || len(records) > recovery.MaxActiveReceipts || (own != "" && !canonicalID(own)) {
		return nil, identity.ErrRecoveryUnavailable
	}
	actual := make(map[string]recovery.Evidence, len(records))
	for _, e := range records {
		key := e.OperationID + "/" + e.Stage
		if _, duplicate := actual[key]; duplicate || !canonicalID(e.OperationID) || (e.Stage != "intent" && e.Stage != "applied") || len(e.Body) == 0 || len(e.Body) > 128<<10 {
			return nil, identity.ErrRecoveryUnavailable
		}
		actual[key] = e
	}
	seen, applied := map[string]bool{}, map[string]bool{}
	for _, o := range originals {
		if seen[o.id] || !canonicalID(o.id) || o.kind == "" || (o.state != "prepared" && o.state != "applied" && o.state != "confirmed") || (o.state != "confirmed" && o.id != own) || len(o.intent) == 0 || len(o.intent) > 128<<10 {
			return nil, identity.ErrRecoveryUnavailable
		}
		seen[o.id] = true
		key := o.id + "/intent"
		if !certificateReadSameEvidence(actual[key], recovery.Evidence{OperationID: o.id, Kind: o.kind, Stage: "intent", Body: o.intent}) {
			return nil, identity.ErrRecoveryUnavailable
		}
		delete(actual, key)
		key = o.id + "/applied"
		if e, ok := actual[key]; ok {
			if o.state == "prepared" || !certificateReadSameEvidence(e, recovery.Evidence{OperationID: o.id, Kind: o.kind, Stage: "applied", Body: o.receipt}) {
				return nil, identity.ErrRecoveryUnavailable
			}
			applied[o.id] = true
			delete(actual, key)
		} else if o.state == "confirmed" {
			return nil, identity.ErrRecoveryUnavailable
		}
	}
	if len(actual) != 0 {
		return nil, identity.ErrRecoveryUnavailable
	}
	return applied, nil
}

func certificateReadSameEvidence(a, b recovery.Evidence) bool {
	return a.OperationID == b.OperationID && a.Kind == b.Kind && a.Stage == b.Stage && bytes.Equal(a.Body, b.Body)
}

func certificateReadLiveHistoryAt(ctx context.Context, tx pgx.Tx) (liveHistory, error) {
	h, err := liveHistoryAt(ctx, tx)
	if err != nil {
		return liveHistory{}, err
	}
	if h.Epoch < 1 || h.Revision < 1 {
		return liveHistory{}, identity.ErrRecoveryUnavailable
	}
	for _, o := range h.Operations {
		if err := validateCertificateReadLiveOriginal(o); err != nil {
			return liveHistory{}, err
		}
		if o.Kind == "media_visibility" || o.Kind == "media_remove" {
			if err := mediaPublicationOriginalAt(ctx, tx, o); err != nil {
				return liveHistory{}, err
			}
		}
	}
	return h, ctx.Err()
}

func validateCertificateReadLiveOriginal(o liveOperation) error {
	var in liveIntent
	if o.State != "confirmed" || !commandLiveKind(o.Kind) || o.Kind == "attendance_command" || !canonicalID(o.ID) || !canonicalID(o.ActorID) || !canonicalID(o.ResourceID) || o.Epoch < 1 || recovery.DecodeCanonical(o.Intent, &in, 128<<10) != nil {
		return identity.ErrRecoveryUnavailable
	}
	if _, err := operationAuthority(o); err != nil {
		return err
	}
	var result liveResult
	if recovery.DecodeCanonical(o.Result, &result, 128<<10) != nil || len(liveReceipt(o)) > 128<<10 || (result.Error == "") == (len(result.Data) == 0) {
		return identity.ErrRecoveryUnavailable
	}
	if result.Error != "" && result.Error != "operation_aborted" && liveCode(liveCodeError(result.Error)) != result.Error {
		return identity.ErrRecoveryUnavailable
	}
	if o.Kind == "media_visibility" || o.Kind == "media_remove" {
		_, _, err := mediaPublicationOriginal(o)
		return err
	}
	return nil
}
func commandLiveKind(kind string) bool {
	switch kind {
	case "media_visibility", "media_remove":
		return true
	case "host_change", "host_facts", "host_readiness", "teaching_change", "schedule_change", "schedule_dispatch", "schedule_result", "registration_request", "registration_dispatch", "registration_result", "participant_binding", "removal_request", "removal_evidence", "permit_issue", "permit_consume", "webhook", "webhook_apply", "live_recording", "recording_alert", "attendance_capacity", "attendance_episode", "attendance_restart", "attendance_page", "attendance_seal", "attendance_publish", "attendance_review", "attendance_correction", "attendance_command", "media_source_capacity", "media_source_admission", "media_source_file", "media_plan", "media_task_plan", "media_dispatch", "media_result", "media_readback", "media_probe_preparation", "media_probe_evidence":
		return true
	}
	return false
}

const commandCertificateColumns = "id,kind,actor_id,batch_id,state,coalesce(task_id::text,''),source_epoch,request_hash,CASE WHEN octet_length(intent)<=131072 THEN intent END,CASE WHEN octet_length(result)<=131072 THEN result END,created_at,admitted_at,admission_until,prepared_until,result IS NULL,coalesce(octet_length(result),0)"

func commandCertificateOriginal(row pgx.Row) (certificateOperation, error) {
	var o certificateOperation
	var absent bool
	var length int64
	if err := row.Scan(&o.ID, &o.Kind, &o.ActorID, &o.BatchID, &o.State, &o.TaskID, &o.Epoch, &o.Hash, &o.Intent, &o.Result, &o.CreatedAt, &o.AdmittedAt, &o.AdmissionUntil, &o.PreparedUntil, &absent, &length); err != nil {
		return certificateOperation{}, err
	}
	if length > 128<<10 || length != int64(len(o.Result)) || (o.State == "prepared" && !absent) {
		return certificateOperation{}, identity.ErrRecoveryUnavailable
	}
	if err := validateCommandCertificateOriginal(o); err != nil {
		return certificateOperation{}, err
	}
	return o, nil
}

func decodeCommandCertificateLegacyIntent(raw []byte) (certificateIntent, error) {
	if len(raw) == 0 || len(raw) > 128<<10 {
		return certificateIntent{}, identity.ErrRecoveryUnavailable
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return certificateIntent{}, identity.ErrRecoveryUnavailable
	}
	// Shared struct growth must not register another original-evidence protocol.
	for field := range fields {
		switch field {
		case "epoch", "operation_id", "kind", "actor_id", "batch_id", "task_id", "request_sha256", "authority", "request", "candidate", "created_at", "admitted_at", "admission_until", "prepared_until":
		default:
			return certificateIntent{}, identity.ErrRecoveryUnavailable
		}
	}
	var in certificateIntent
	if recovery.DecodeCanonical(raw, &in, 128<<10) != nil {
		return certificateIntent{}, identity.ErrRecoveryUnavailable
	}
	return in, nil
}

func validateCommandCertificateOriginal(o certificateOperation) error {
	switch o.Kind {
	case "finalize", "evaluate", "render_reserve", "render", "revoke", "reissue", "correct_name", "command_close", "command_fence":
	default:
		return identity.ErrRecoveryUnavailable
	}
	in, err := decodeCommandCertificateIntent(o)
	if err != nil || !canonicalID(o.ID) || !canonicalID(o.ActorID) || !canonicalID(o.BatchID) || (o.TaskID != "" && !canonicalID(o.TaskID)) || o.Epoch < 1 || in.ID != o.ID || in.Kind != o.Kind || in.ActorID != o.ActorID || in.BatchID != o.BatchID || in.TaskID != o.TaskID || in.Epoch != o.Epoch || in.RequestSHA256 != hex.EncodeToString(o.Hash) || !bytes.Equal(hashBytes(in.Request), o.Hash) || in.Authority.AccountID != o.ActorID || in.Authority.Issuer == "" || in.Authority.Subject == "" || !in.CreatedAt.Equal(o.CreatedAt) || !in.AdmittedAt.Equal(o.AdmittedAt) || !in.AdmissionUntil.Equal(o.AdmissionUntil) || !in.PreparedUntil.Equal(o.PreparedUntil) || !validCertificateWindow(in) {
		return identity.ErrRecoveryUnavailable
	}
	if o.State == "prepared" {
		if o.Result != nil {
			return identity.ErrRecoveryUnavailable
		}
		return nil
	}
	var result certificateResult
	if (o.State != "applied" && o.State != "confirmed") || recovery.DecodeCanonical(o.Result, &result, 128<<10) != nil || len(certificateReceipt(o)) > 128<<10 {
		return identity.ErrRecoveryUnavailable
	}
	if result.Receipt.OperationID != o.ID || (result.Receipt.ResourceID != "" && !canonicalID(result.Receipt.ResourceID)) || len(result.Data) == 0 {
		return identity.ErrRecoveryUnavailable
	}
	if result.Error == "" {
		if result.Receipt.State != "confirmed" {
			return identity.ErrRecoveryUnavailable
		}
	} else if result.Error != "operation_aborted" || result.Receipt.State != "rejected" || !bytes.Equal(result.Data, in.Candidate) {
		return identity.ErrRecoveryUnavailable
	}
	return nil
}

func commandCertificateHistoryAt(ctx context.Context, tx pgx.Tx) (certificateHistory, error) {
	h := certificateHistory{Operations: []certificateOperation{}}
	var held bool
	if err := tx.QueryRow(ctx, "SELECT epoch,held,(SELECT revision FROM app.certificate_guard WHERE singleton) FROM app.recovery_barrier WHERE singleton").Scan(&h.Epoch, &held, &h.Revision); err != nil {
		return h, err
	}
	if held || h.Epoch < 1 || h.Revision < 1 {
		return h, identity.ErrRecoveryUnavailable
	}
	rows, err := tx.Query(ctx, "SELECT "+commandCertificateColumns+" FROM app.certificate_operations ORDER BY id LIMIT 501")
	if err != nil {
		return h, err
	}
	defer rows.Close()
	for rows.Next() {
		o, err := commandCertificateOriginal(rows)
		if err != nil || o.Epoch != h.Epoch || len(h.Operations) >= recovery.MaxActiveOperations {
			return h, identity.ErrRecoveryUnavailable
		}
		h.Operations = append(h.Operations, o)
	}
	if err = rows.Err(); err != nil {
		return certificateHistory{}, err
	}
	rows.Close()
	counted, err := certificateCountedHistoryAt(ctx, tx)
	if err != nil {
		return certificateHistory{}, err
	}
	h.Counted = &counted
	if err = validateCertificateCountedHistory(h); err != nil {
		return certificateHistory{}, err
	}
	if err = validateCertificateReadHistory(h); err != nil {
		return certificateHistory{}, err
	}
	return h, ctx.Err()
}

func validateCertificateReadHistory(h certificateHistory) error {
	if h.Epoch < 1 || h.Revision < 1 || len(h.Operations) > recovery.MaxActiveOperations || len(h.Operations)*2 > recovery.MaxActiveReceipts {
		return identity.ErrRecoveryUnavailable
	}
	previous := ""
	for _, o := range h.Operations {
		if o.ID <= previous || o.Epoch != h.Epoch || validateCommandCertificateOriginal(o) != nil {
			return identity.ErrRecoveryUnavailable
		}
		previous = o.ID
	}
	for _, o := range h.Operations {
		in, err := decodeCommandCertificateIntent(o)
		if err != nil {
			return err
		}
		if in.CapacityV2 == nil {
			continue
		}
		if in.CapacityV2.Component == "domain" {
			if _, err = certificateCapacityDomainOriginal(h, o); err != nil {
				return err
			}
		} else if err = validateCertificateTerminalOriginal(h, o); err != nil {
			return err
		}
	}
	return nil
}
