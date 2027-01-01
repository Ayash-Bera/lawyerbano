package db

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
)

func validateCertificateReadFinancialOriginal(o financialOperation) error {
	if o.State != "confirmed" || !legacyFinancialInventoryKind(o.Kind) || !canonicalID(o.ID) || !canonicalID(o.ActorID) || (o.OrderID != "" && !canonicalID(o.OrderID)) || !originalIntentBinding(o.Intent, o.ID, o.Kind, o.ActorID, o.OrderID, "order_id", o.Epoch, o.Hash) || !boundedFinancialResult(o, o.Result) {
		return checkout.ErrRecovery
	}
	var in struct {
		Request json.RawMessage `json:"request"`
	}
	if json.Unmarshal(o.Intent, &in) != nil || len(in.Request) == 0 {
		return checkout.ErrRecovery
	}
	hash := sha256.Sum256(append([]byte(o.Kind+"|"+o.ActorID+"|"+o.OrderID+"|"), in.Request...))
	want, err := encodeFinancialIntent(o.ID, o.Kind, o.ActorID, o.OrderID, o.Epoch, hash, in.Request)
	if err != nil || !bytes.Equal(hash[:], o.Hash) || !bytes.Equal(want, o.Intent) {
		return checkout.ErrRecovery
	}
	var result financialResult
	if recovery.DecodeCanonical(o.Result, &result, 128<<10) != nil || (result.Error == "") == (len(result.Data) == 0) {
		return checkout.ErrRecovery
	}
	if result.Error != "" && result.Error != "operation_aborted" && financeCode(financeError(result.Error)) != result.Error {
		return checkout.ErrRecovery
	}
	return nil
}
func legacyFinancialInventoryKind(kind string) bool {
	switch kind {
	case "quote", "order_create", "order_dispatch", "order_associate", "order_unsent", "payment_observe",
		"assessment_start", "assessment_draft", "assessment_publish", "assessment_bind", "assessment_order", "assessment_dispatch", "assessment_associate", "assessment_observe", "assessment_issue", "assessment_revoke", "assessment_unsent",
		"assessment_resource", "assessment_resource_grant", "assessment_refund_request", "assessment_refund_update",
		"assessment_billing", "assessment_document", "assessment_document_result", "assessment_invoice_delivery", "assessment_document_mail", "assessment_document_mail_result",
		"refund_request", "refund_decision", "refund_cancel", "refund_dispatch", "refund_submission",
		"document_sync", "document_render", "document_result", "download_grant", "export_request", "export_result",
		"report_request", "report_result", "dispute_review", "dispute_access":
		return true
	}
	return false
}
func validatePendingSecurityOriginal(o securityOriginal) error {
	switch o.Kind {
	case "security_snapshot", "session_create", "session_revoke", "rotation_claim", "rotation_finish", "bootstrap", "profile", "role", "status", "grant", "revoke", "password_changed":
	default:
		return checkout.ErrRecovery
	}
	if !canonicalID(o.ID) || (o.ActorID != "" && !canonicalID(o.ActorID)) || (o.TargetID != "" && !canonicalID(o.TargetID)) || o.State != "confirmed" || !originalIntentBinding(o.Intent, o.ID, o.Kind, o.ActorID, o.TargetID, "target_id", o.Epoch, o.Hash) {
		return checkout.ErrRecovery
	}
	var in struct {
		Request json.RawMessage `json:"request"`
	}
	if json.Unmarshal(o.Intent, &in) != nil || len(in.Request) == 0 {
		return checkout.ErrRecovery
	}
	hash := sha256.Sum256(append([]byte(o.Kind+"|"+o.ActorID+"|"+o.TargetID+"|"), in.Request...))
	want, err := encodeSecurityIntent(o.ID, o.Kind, o.ActorID, o.TargetID, o.Epoch, hash, in.Request)
	if err != nil || !bytes.Equal(hash[:], o.Hash) || !bytes.Equal(want, o.Intent) {
		return checkout.ErrRecovery
	}
	return nil
}
