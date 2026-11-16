package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type documentSource struct {
	ID, OrderID, Kind, ActorID, OperationID string
	RefundID, OriginalID                    *string
	Hash                                    []byte
	Amount                                  int64
	Order                                   checkout.StoredOrder
}

func documentHash(v []byte) string { h := sha256.Sum256(v); return hex.EncodeToString(h[:]) }

type documentFence struct {
	Epoch, Revision int64
	Own             string
	Financial       []financialOperation
	Security        []operation
}

func documentStamp(ctx context.Context, tx pgx.Tx, own string, security bool) (documentFence, error) {
	f := documentFence{Own: own}
	if err := tx.QueryRow(ctx, "SELECT epoch,(SELECT revision FROM app.financial_guard WHERE singleton) FROM app.recovery_barrier WHERE singleton AND NOT held").Scan(&f.Epoch, &f.Revision); err != nil {
		return f, checkout.ErrRecovery
	}
	rows, err := tx.Query(ctx, "SELECT "+financialColumns+" FROM app.financial_operations ORDER BY id LIMIT 501")
	if err != nil {
		return f, err
	}
	count := 0
	for rows.Next() {
		o, err := scanFinancial(rows)
		if err != nil {
			rows.Close()
			return f, err
		}
		count++
		if count > 500 || o.Epoch != f.Epoch || (o.State != "confirmed" && o.ID != own) {
			rows.Close()
			return f, checkout.ErrRecovery
		}
		f.Financial = append(f.Financial, o)
	}
	err = rows.Err()
	rows.Close()
	if err != nil || !security {
		return f, err
	}
	rows, err = tx.Query(ctx, "SELECT id,kind,intent_body,result_body,state FROM app.security_operations ORDER BY id LIMIT 501")
	if err != nil {
		return f, err
	}
	count = 0
	for rows.Next() {
		var o operation
		if err = rows.Scan(&o.ID, &o.Kind, &o.Intent, &o.Result, &o.State); err != nil {
			rows.Close()
			return f, err
		}
		count++
		var header struct {
			Epoch int64 `json:"epoch"`
		}
		if count > 500 || o.State != "confirmed" || json.Unmarshal(o.Intent, &header) != nil || header.Epoch != f.Epoch {
			rows.Close()
			return f, checkout.ErrRecovery
		}
		o.Epoch = header.Epoch
		f.Security = append(f.Security, o)
	}
	err = rows.Err()
	rows.Close()
	return f, err
}

func (s *PaymentStore) verifyDocumentFence(ctx context.Context, own string, replay, security bool) (documentFence, error) {
	if s.journal == nil || s.accounts == nil {
		return documentFence{}, checkout.ErrRecovery
	}
	f, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (documentFence, error) {
		return documentStamp(ctx, tx, own, security)
	})
	if err != nil {
		return f, err
	}
	records := []recovery.Evidence{}
	var pendingApplied *recovery.Evidence
	unrecorded := false
	for _, o := range f.Financial {
		if replay && o.ID == own && o.State == "prepared" {
			unrecorded = true
		}
		records = append(records, recovery.Evidence{OperationID: o.ID, Kind: o.Kind, Stage: "intent", Body: o.Intent})
		if o.State == "confirmed" {
			records = append(records, recovery.Evidence{OperationID: o.ID, Kind: o.Kind, Stage: "applied", Body: financeReceipt(o)})
		} else if o.State == "applied" {
			pendingApplied = &recovery.Evidence{OperationID: o.ID, Kind: o.Kind, Stage: "applied", Body: financeReceipt(o)}
		}
	}
	if !unrecorded {
		if err = s.journal.Verify(ctx, f.Epoch, records); err != nil {
			if pendingApplied == nil || s.journal.Verify(ctx, f.Epoch, append(records, *pendingApplied)) != nil {
				return f, checkout.ErrRecovery
			}
		}
	}
	if security {
		if s.accounts.journal == nil {
			return f, checkout.ErrRecovery
		}
		records = []recovery.Evidence{}
		for _, o := range f.Security {
			receipt, _ := json.Marshal(map[string]any{"epoch": f.Epoch, "intent_sha256": documentHash(o.Intent), "result": json.RawMessage(o.Result)})
			records = append(records, recovery.Evidence{OperationID: o.ID, Kind: o.Kind, Stage: "intent", Body: o.Intent}, recovery.Evidence{OperationID: o.ID, Kind: o.Kind, Stage: "applied", Body: receipt})
		}
		if err = s.accounts.journal.Verify(ctx, f.Epoch, records); err != nil {
			return f, checkout.ErrRecovery
		}
	}
	return f, nil
}

func checkDocumentFence(ctx context.Context, tx pgx.Tx, want documentFence, security bool) error {
	got, err := documentStamp(ctx, tx, want.Own, security)
	if err != nil {
		return err
	}
	a, _ := json.Marshal(want)
	b, _ := json.Marshal(got)
	if !bytes.Equal(a, b) {
		return checkout.ErrRecovery
	}
	return nil
}

type documentIntentJournal struct {
	recovery.EvidenceJournal
	op          string
	afterIntent func(context.Context) error
	verified    bool
}

func (j *documentIntentJournal) Record(ctx context.Context, e recovery.Evidence) error {
	if err := j.EvidenceJournal.Record(ctx, e); err != nil {
		return err
	}
	if !j.verified && e.OperationID == j.op && e.Stage == "intent" {
		if err := j.afterIntent(ctx); err != nil {
			return err
		}
		j.verified = true
	}
	return nil
}

// A private forwarding journal verifies after intent I/O, before critical opens its apply transaction.
func (s *PaymentStore) documentCritical(ctx context.Context, id, kind, actor, order string, payload any, reserve func(context.Context, pgx.Tx) error, security bool, apply func(context.Context, pgx.Tx) (any, error)) ([]byte, error) {
	var fence documentFence
	local := *s
	local.journal = &documentIntentJournal{EvidenceJournal: s.journal, op: id, afterIntent: func(ctx context.Context) error {
		var err error
		fence, err = s.verifyDocumentFence(ctx, id, false, security)
		return err
	}}
	return local.critical(ctx, id, kind, actor, order, payload, reserve, func(ctx context.Context, tx pgx.Tx) (any, error) {
		if err := checkDocumentFence(ctx, tx, fence, security); err != nil {
			return nil, err
		}
		return apply(ctx, tx)
	})
}

func documentSourceAt(ctx context.Context, tx pgx.Tx, id string, lock bool) (documentSource, error) {
	v := documentSource{ID: id}
	var payload []byte
	err := tx.QueryRow(ctx, `SELECT order_id,kind,NULL::uuid,operation_id,payload FROM app.purchase_outbox WHERE id=$1 AND kind='invoice' UNION ALL SELECT order_id,kind,refund_id,operation_id,payload FROM app.refund_outbox WHERE id=$1 AND kind='credit_note'`, id).Scan(&v.OrderID, &v.Kind, &v.RefundID, &v.OperationID, &payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, checkout.ErrNotFound
	}
	if err != nil {
		return v, err
	}
	v.Order, err = loadOrder(ctx, tx, v.OrderID, lock)
	if err != nil {
		return v, err
	}
	o := v.Order
	v.ActorID = o.Snapshot.Quote.StudentID
	if !o.Confirmed || !o.State.Financial.Captured {
		return v, checkout.ErrRecovery
	}
	op, err := scanFinancial(tx.QueryRow(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE id=$1", v.OperationID))
	if err != nil {
		return v, err
	}
	var result financialResult
	if op.State != "confirmed" || op.OrderID != v.OrderID || op.ActorID != v.ActorID || json.Unmarshal(op.Result, &result) != nil || result.Error != "" {
		return v, checkout.ErrRecovery
	}
	var receipt struct {
		Outbox  []json.RawMessage `json:"outbox"`
		Refunds []struct {
			ID     string `json:"refund_id"`
			Outbox []struct {
				ID   string `json:"effect_id"`
				Kind string `json:"kind"`
				Hash string `json:"payload_sha256"`
			} `json:"outbox"`
		} `json:"refund_changes"`
	}
	if json.Unmarshal(result.Data, &receipt) != nil {
		return v, checkout.ErrRecovery
	}
	hash := sha256.Sum256(payload)
	v.Hash = hash[:]
	bound := false
	if v.Kind == "invoice" {
		for _, raw := range receipt.Outbox {
			if bytes.Equal(raw, payload) {
				bound = true
			}
		}
		var p struct {
			ID      string                 `json:"effect_id"`
			OrderID string                 `json:"order_id"`
			Kind    string                 `json:"kind"`
			Hash    string                 `json:"snapshot_hash"`
			Quote   checkout.QuoteSnapshot `json:"quote"`
			State   payments.PurchaseState `json:"state"`
		}
		if json.Unmarshal(payload, &p) != nil || p.ID != id || p.OrderID != v.OrderID || p.Kind != v.Kind || p.Hash != o.SnapshotHash || p.Quote.Quote.ID != o.Snapshot.Quote.ID || !p.State.Financial.Captured || p.State.Financial.CapturedPaymentID != o.State.Financial.CapturedPaymentID || p.State.Financial.CapturedTotal.AmountPaise != o.Snapshot.Quote.TotalPaise {
			return v, checkout.ErrRecovery
		}
		var winning bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.purchase_enrollments WHERE order_id=$1 AND payment_id=$2)`, v.OrderID, p.State.Financial.CapturedPaymentID).Scan(&winning); err != nil {
			return v, err
		}
		var raw []byte
		var observed payments.VerifiedObservation
		if err = tx.QueryRow(ctx, "SELECT observation FROM app.payment_observations WHERE id=$1 AND order_id=$2", v.OperationID, v.OrderID).Scan(&raw); err != nil {
			return v, err
		}
		if !winning || json.Unmarshal(raw, &observed) != nil || !observed.Payment.Captured || observed.Payment.ID != p.State.Financial.CapturedPaymentID || observed.Payment.Total != p.State.Financial.CapturedTotal || observed.Payment.MerchantContext != o.Snapshot.MerchantContext {
			return v, checkout.ErrRecovery
		}
		v.Amount = o.Snapshot.Quote.TotalPaise
	} else {
		for _, r := range receipt.Refunds {
			if r.ID != *v.RefundID {
				continue
			}
			for _, e := range r.Outbox {
				if e.ID == id && e.Kind == v.Kind && e.Hash == hex.EncodeToString(v.Hash) {
					bound = true
				}
			}
		}
		var p struct {
			ID       string                 `json:"effect_id"`
			OrderID  string                 `json:"order_id"`
			RefundID string                 `json:"refund_id"`
			Kind     string                 `json:"kind"`
			Hash     string                 `json:"snapshot_hash"`
			QuoteID  string                 `json:"quote_id"`
			Provider payments.RefundDetails `json:"provider"`
		}
		r, confirmed, e := loadRefund(ctx, tx, *v.RefundID, lock)
		if e != nil {
			return v, e
		}
		if !confirmed || r.ExecutionStatus != "processed" || r.AmountPaise == nil || r.ProviderRefundID == nil || json.Unmarshal(payload, &p) != nil || p.ID != id || p.OrderID != v.OrderID || p.RefundID != r.ID || p.Kind != v.Kind || p.Hash != o.SnapshotHash || p.QuoteID != o.Snapshot.Quote.ID || p.Provider.Refund.Status != "processed" || p.Provider.Refund.ID != *r.ProviderRefundID || p.Provider.Refund.Total.AmountPaise != *r.AmountPaise || p.Provider.Refund.Total.Currency != "INR" || p.Provider.MerchantContext != o.Snapshot.MerchantContext || p.Provider.Refund.PaymentID != o.State.Financial.CapturedPaymentID {
			return v, checkout.ErrRecovery
		}
		v.Amount = *r.AmountPaise
		var original string
		if err = tx.QueryRow(ctx, "SELECT id FROM app.purchase_outbox WHERE order_id=$1 AND kind='invoice'", v.OrderID).Scan(&original); err != nil {
			return v, err
		}
		v.OriginalID = &original
	}
	if !bound {
		return v, checkout.ErrRecovery
	}
	return v, nil
}

type documentAuthority struct {
	Issuer        string `json:"issuer"`
	Subject       string `json:"subject"`
	PasswordReset string `json:"password_reset"`
}

func documentAuthorityAt(ctx context.Context, tx pgx.Tx, actor string) (documentAuthority, error) {
	var a documentAuthority
	err := tx.QueryRow(ctx, "SELECT a.provider_issuer,a.provider_subject,s.password_reset FROM app.accounts a JOIN app.identity_security s ON s.issuer=a.provider_issuer AND s.subject=a.provider_subject WHERE a.id=$1", actor).Scan(&a.Issuer, &a.Subject, &a.PasswordReset)
	if err != nil {
		return a, identity.ErrSecurityUnavailable
	}
	if a.Issuer == "" || a.Subject == "" {
		return a, identity.ErrForbidden
	}
	return a, nil
}

func checkDocumentAuthority(ctx context.Context, tx pgx.Tx, actor string, want documentAuthority) error {
	got, err := documentAuthorityAt(ctx, tx, actor)
	if err != nil {
		return err
	}
	if got != want {
		return identity.ErrForbidden
	}
	return nil
}

func (s *PaymentStore) documentRequestActor(ctx context.Context, tx pgx.Tx, id, request, actor string) error {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT f.intent_body FROM app.document_render_requests r JOIN app.financial_operations f ON f.id=r.operation_id WHERE r.operation_id=$1 AND r.document_id=$2 AND r.actor_id=$3 AND f.actor_id=r.actor_id AND f.kind='document_render' AND f.state='confirmed'`, request, id, actor).Scan(&raw)
	if err != nil {
		return checkout.ErrRecovery
	}
	var intent struct {
		Request documentRecoveryRequest `json:"request"`
	}
	if json.Unmarshal(raw, &intent) != nil || intent.Request.DocumentID != id || intent.Request.Authority == nil {
		return checkout.ErrRecovery
	}
	if err = lockAnchors(ctx, tx, false, actor); err != nil {
		return err
	}
	if err = s.documentSA(ctx, tx, actor); err != nil {
		return err
	}
	return checkDocumentAuthority(ctx, tx, actor, *intent.Request.Authority)
}

type documentRecoveryRequest struct {
	Authority              *documentAuthority      `json:"authority"`
	DocumentID             string                  `json:"document_id"`
	SourceOperationID      string                  `json:"source_operation_id"`
	SourceSHA256           string                  `json:"source_sha256"`
	RequestOperationID     string                  `json:"request_operation_id"`
	PredecessorOperationID string                  `json:"predecessor_operation_id"`
	Request                finance.RevisionRequest `json:"request"`
}

func documentRejected(ctx context.Context, tx pgx.Tx, id, op, order string) (financialOperation, documentRecoveryRequest, error) {
	o, err := scanFinancial(tx.QueryRow(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE id=$1", op))
	var request documentRecoveryRequest
	if err != nil {
		return o, request, err
	}
	var result financialResult
	if o.State != "confirmed" || o.OrderID != order || json.Unmarshal(o.Result, &result) != nil || result.Error == "" || len(result.Data) != 0 {
		return o, request, checkout.ErrRecovery
	}
	if result.Error != "operation_aborted" && financeCode(financeError(result.Error)) != result.Error {
		return o, request, checkout.ErrRecovery
	}
	canonical, _ := json.Marshal(financialResult{Error: result.Error})
	if !bytes.Equal(canonical, o.Result) {
		return o, request, checkout.ErrRecovery
	}
	var intent struct {
		Epoch   int64           `json:"epoch"`
		ID      string          `json:"operation_id"`
		Kind    string          `json:"kind"`
		Actor   string          `json:"actor_id"`
		Order   string          `json:"order_id"`
		Hash    string          `json:"request_sha256"`
		Request json.RawMessage `json:"request"`
	}
	if json.Unmarshal(o.Intent, &intent) != nil || json.Unmarshal(intent.Request, &request) != nil || intent.Epoch != o.Epoch || intent.ID != o.ID || intent.Kind != o.Kind || intent.Actor != o.ActorID || intent.Order != o.OrderID || request.DocumentID != id {
		return o, request, checkout.ErrRecovery
	}
	hash := sha256.Sum256(append([]byte(o.Kind+"|"+o.ActorID+"|"+o.OrderID+"|"), intent.Request...))
	if !bytes.Equal(hash[:], o.Hash) || intent.Hash != hex.EncodeToString(hash[:]) {
		return o, request, checkout.ErrRecovery
	}
	var bound bool
	if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.finance_operation_resources WHERE operation_id=$1 AND resource_kind='document' AND resource_id=$2)", op, id).Scan(&bound); err != nil {
		return o, request, err
	}
	if !bound {
		return o, request, checkout.ErrRecovery
	}
	return o, request, nil
}

func documentSyncPredecessor(ctx context.Context, tx pgx.Tx, v documentSource, op string) error {
	if op == "" {
		return nil
	}
	o, r, err := documentRejected(ctx, tx, v.ID, op, v.OrderID)
	if err != nil {
		return err
	}
	if o.Kind != "document_sync" || o.ActorID != v.ActorID || r.SourceOperationID != v.OperationID || r.SourceSHA256 != hex.EncodeToString(v.Hash) || string(o.Result) != `{"error":"operation_aborted"}` {
		return checkout.ErrRecovery
	}
	return nil
}

func documentSyncOperation(ctx context.Context, tx pgx.Tx, v documentSource) (string, string, error) {
	op := uuid.NewSHA1(uuid.NameSpaceOID, []byte("document-sync:v1|"+v.ID)).String()
	predecessor := ""
	for i := 0; i < 100; i++ {
		o, err := scanFinancial(tx.QueryRow(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE id=$1", op))
		if errors.Is(err, pgx.ErrNoRows) {
			return op, predecessor, nil
		}
		if err != nil {
			return "", "", err
		}
		if o.State != "confirmed" || string(o.Result) != `{"error":"operation_aborted"}` {
			return op, predecessor, nil
		}
		if err = documentSyncPredecessor(ctx, tx, v, op); err != nil {
			return "", "", err
		}
		predecessor = op
		op = uuid.NewSHA1(uuid.NameSpaceOID, []byte("document-sync-retry:v1|"+v.ID+"|"+predecessor)).String()
	}
	return "", "", checkout.ErrRecovery
}

func documentRenderPredecessor(ctx context.Context, tx pgx.Tx, id, order, predecessor string, revision uint64) error {
	var current string
	if err := tx.QueryRow(ctx, "SELECT change_operation_id FROM app.finance_documents WHERE id=$1", id).Scan(&current); err != nil {
		return err
	}
	for i := 0; i < 100 && canonicalID(predecessor); i++ {
		o, r, err := documentRejected(ctx, tx, id, predecessor, order)
		if err != nil {
			return err
		}
		if o.Kind == "document_result" && r.RequestOperationID == current {
			var bound bool
			if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.document_render_requests WHERE operation_id=$1 AND document_id=$2 AND actor_id=$3)", current, id, o.ActorID).Scan(&bound); err != nil {
				return err
			}
			if bound {
				return nil
			}
		}
		if o.Kind != "document_render" || r.Request.ExpectedRevision != revision {
			return checkout.ErrConflict
		}
		predecessor = r.PredecessorOperationID
	}
	return checkout.ErrRecovery
}

func (s *PaymentStore) SyncDocuments(ctx context.Context, limit int) error {
	if limit < 1 || limit > 100 {
		return checkout.ErrValidation
	}
	rows, err := s.pool.Query(ctx, `SELECT id::text FROM (SELECT p.id,0 AS priority FROM app.purchase_outbox p JOIN app.financial_operations f ON f.id=p.operation_id WHERE p.kind='invoice' AND f.state='confirmed' UNION ALL SELECT r.id,1 FROM app.refund_outbox r JOIN app.financial_operations f ON f.id=r.operation_id WHERE r.kind='credit_note' AND f.state='confirmed') e WHERE NOT EXISTS(SELECT 1 FROM app.finance_documents d WHERE d.id=e.id) ORDER BY priority,id LIMIT $1`, limit)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, id := range ids {
		before, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (documentSource, error) {
			return documentSourceAt(ctx, tx, id, false)
		})
		if err != nil {
			return err
		}
		selection, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) ([2]string, error) {
			op, previous, e := documentSyncOperation(ctx, tx, before)
			return [2]string{op, previous}, e
		})
		if err != nil {
			return err
		}
		op, predecessor := selection[0], selection[1]
		payload := map[string]any{"document_id": id, "source_operation_id": before.OperationID, "source_sha256": hex.EncodeToString(before.Hash)}
		if predecessor != "" {
			payload["predecessor_operation_id"] = predecessor
		}
		reserve := func(ctx context.Context, tx pgx.Tx) error {
			v, e := documentSourceAt(ctx, tx, id, true)
			if e != nil {
				return e
			}
			if !bytes.Equal(v.Hash, before.Hash) {
				return checkout.ErrConflict
			}
			if e = documentSyncPredecessor(ctx, tx, v, predecessor); e != nil {
				return e
			}
			_, e = tx.Exec(ctx, `INSERT INTO app.finance_operation_resources(operation_id,resource_kind,resource_id) VALUES($1,'document',$2)`, op, id)
			return e
		}
		_, err = s.documentCritical(ctx, op, "document_sync", before.ActorID, before.OrderID, payload, reserve, false, func(ctx context.Context, tx pgx.Tx) (any, error) {
			v, e := documentSourceAt(ctx, tx, id, true)
			if e != nil {
				return nil, e
			}
			if !bytes.Equal(v.Hash, before.Hash) {
				return nil, checkout.ErrConflict
			}
			if e = documentSyncPredecessor(ctx, tx, v, predecessor); e != nil {
				return nil, e
			}
			if _, e = tx.Exec(ctx, `INSERT INTO app.finance_documents(id,order_id,refund_id,kind,student_id,source_operation_id,source_hash,original_document_id,status,revision,change_operation_id,last_operation_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8,'awaiting_approval',1,$9,$9)`, id, v.OrderID, v.RefundID, v.Kind, v.ActorID, v.OperationID, v.Hash, v.OriginalID, op); e != nil {
				return nil, e
			}
			return map[string]any{"document_id": id, "order_id": v.OrderID, "refund_id": v.RefundID, "kind": v.Kind, "student_id": v.ActorID, "source_operation_id": v.OperationID, "source_sha256": hex.EncodeToString(v.Hash), "original_document_id": v.OriginalID, "status": "awaiting_approval"}, nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

type documentApproval struct {
	Reference, SeriesID, TemplateID, Locale, ImageID, Manifest string
	TemplateVersion                                            int
	Content                                                    finance.DocumentContent
	ContentHash                                                []byte
}

func loadDocumentApproval(ctx context.Context, tx pgx.Tx, v documentSource) (documentApproval, error) {
	a := documentApproval{}
	var order, source, tax string
	var refund *string
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT order_id,refund_id,source_operation_id,tax_profile_version_id,approval_ref,content,content_hash,series_id,template_id,template_version,locale,image_id,manifest_sha256 FROM app.document_approvals WHERE document_id=$1`, v.ID).Scan(&order, &refund, &source, &tax, &a.Reference, &raw, &a.ContentHash, &a.SeriesID, &a.TemplateID, &a.TemplateVersion, &a.Locale, &a.ImageID, &a.Manifest)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, checkout.ErrUnavailable
	}
	if err != nil {
		return a, err
	}
	sameRefund := (refund == nil && v.RefundID == nil) || (refund != nil && v.RefundID != nil && *refund == *v.RefundID)
	h := sha256.Sum256(raw)
	if order != v.OrderID || !sameRefund || source != v.OperationID || tax != v.Order.Snapshot.Quote.TaxProfileVersionID || !bytes.Equal(h[:], a.ContentHash) {
		return a, checkout.ErrUnavailable
	}
	a.Content, err = finance.DecodeDocumentContent(raw)
	if err != nil || a.Content.TotalPaise != v.Amount {
		return a, checkout.ErrUnavailable
	}
	return a, nil
}

func (s *PaymentStore) documentSA(ctx context.Context, tx pgx.Tx, actor string) error {
	var valid bool
	err := tx.QueryRow(ctx, `SELECT NOT a.blocked AND a.role='super_admin' AND a.email_verified AND a.name<>'' AND a.phone<>'' AND a.security_pending IS NULL AND s.exists_at_provider AND NOT s.blocked AND s.checked_at<=clock_timestamp() AND s.checked_at>clock_timestamp()-interval '5 minutes' AND NOT EXISTS(SELECT 1 FROM app.security_operations WHERE state<>'confirmed') FROM app.accounts a JOIN app.identity_security s ON s.issuer=a.provider_issuer AND s.subject=a.provider_subject WHERE a.id=$1`, actor).Scan(&valid)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !valid {
		return identity.ErrForbidden
	}
	return err
}

func (s *PaymentStore) documentRequestState(ctx context.Context, tx pgx.Tx, session identity.Session, id, op, predecessor string, revision uint64) (documentSource, finance.Document, error) {
	v, err := documentSourceAt(ctx, tx, id, true)
	if err != nil {
		return v, finance.Document{}, err
	}
	d, confirmed, err := loadDocument(ctx, tx, id, true)
	if err != nil {
		return v, d, err
	}
	a, err := s.accounts.currentActor(ctx, tx, session, true)
	if err != nil {
		return v, d, err
	}
	if a.Role != "super_admin" {
		return v, d, identity.ErrForbidden
	}
	if !confirmed || v.Order.Snapshot.MerchantContext != s.options.MerchantContext || (d.OperationStatus != "confirmed" && (d.LastOperationID == nil || *d.LastOperationID != op)) {
		return v, d, checkout.ErrRecovery
	}
	if d.Status == "render_pending" {
		if predecessor == "" || d.LastOperationID == nil || (*d.LastOperationID != op && *d.LastOperationID != predecessor) {
			return v, d, checkout.ErrConflict
		}
		if err = documentRenderPredecessor(ctx, tx, id, d.OrderID, predecessor, revision); err != nil {
			return v, d, err
		}
	} else if d.Status != "awaiting_approval" && d.Status != "held" {
		return v, d, checkout.ErrConflict
	}
	if d.Revision != revision {
		return v, d, checkout.ErrConflict
	}
	return v, d, nil
}

func allocateDocument(ctx context.Context, tx pgx.Tx, v documentSource, a documentApproval, op string) ([]byte, error) {
	var existing []byte
	err := tx.QueryRow(ctx, "SELECT snapshot FROM app.document_allocations WHERE document_id=$1", v.ID).Scan(&existing)
	if err == nil {
		return existing, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	var original *finance.DocumentOriginal
	if v.OriginalID != nil {
		d, confirmed, e := loadDocument(ctx, tx, *v.OriginalID, true)
		if e != nil {
			return nil, e
		}
		if !confirmed || d.Status != "ready" || d.OperationStatus != "confirmed" || d.Number == nil || d.IssuedAt == nil {
			return nil, checkout.ErrUnavailable
		}
		var tax string
		if e = tx.QueryRow(ctx, `SELECT p.tax_profile_version_id FROM app.document_approvals p JOIN app.document_allocations a ON a.approval_document_id=p.document_id WHERE a.document_id=$1`, *v.OriginalID).Scan(&tax); e != nil {
			return nil, e
		}
		if tax != v.Order.Snapshot.Quote.TaxProfileVersionID {
			return nil, checkout.ErrUnavailable
		}
		original = &finance.DocumentOriginal{DocumentID: d.ID, Number: *d.Number, IssuedAt: d.IssuedAt.UTC().Format(time.RFC3339Nano)}
	}
	var merchant, kind, period, prefix string
	var width int
	var from, until, now time.Time
	var next int64
	err = tx.QueryRow(ctx, `SELECT merchant_context,kind,financial_period,prefix,padding_width,valid_from,valid_until,next_sequence FROM app.document_series WHERE id=$1 FOR UPDATE`, a.SeriesID).Scan(&merchant, &kind, &period, &prefix, &width, &from, &until, &next)
	if err != nil {
		return nil, err
	}
	if err = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return nil, err
	}
	now = now.UTC()
	if merchant != v.Order.Snapshot.MerchantContext || kind != v.Kind || now.Before(from) || !now.Before(until) || next < 1 || next == math.MaxInt64 || width < 1 || width > 19 {
		return nil, checkout.ErrUnavailable
	}
	sequence := strconv.FormatInt(next, 10)
	if len(sequence) < width {
		sequence = strings.Repeat("0", width-len(sequence)) + sequence
	}
	number := prefix + sequence
	if utf8.RuneCountInString(number) > 80 {
		return nil, checkout.ErrUnavailable
	}
	snapshot := finance.DocumentSnapshot{SchemaVersion: 1, DocumentID: v.ID, Kind: v.Kind, Number: number, FinancialPeriod: period, IssuedAt: now.Format(time.RFC3339Nano), TemplateID: a.TemplateID, TemplateVersion: a.TemplateVersion, Locale: a.Locale, DocumentContent: a.Content, OriginalDocument: original}
	if finance.ValidateDocumentSnapshot(snapshot) != nil {
		return nil, checkout.ErrUnavailable
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return nil, err
	}
	hash := sha256.Sum256(raw)
	if _, err = tx.Exec(ctx, `INSERT INTO app.document_allocations(document_id,approval_document_id,series_id,kind,number,financial_period,issued_at,snapshot,snapshot_hash,operation_id) VALUES($1,$1,$2,$3,$4,$5,$6,$7,$8,$9)`, v.ID, a.SeriesID, v.Kind, number, period, now, raw, hash[:], op); err != nil {
		return nil, err
	}
	if _, err = tx.Exec(ctx, "UPDATE app.document_series SET next_sequence=next_sequence+1 WHERE id=$1", a.SeriesID); err != nil {
		return nil, err
	}
	return raw, nil
}

func (s *PaymentStore) RequestDocumentRender(ctx context.Context, session identity.Session, id, op string, in finance.RevisionRequest) (finance.Operation, error) {
	if !canonicalID(id) || !canonicalID(op) || in.ExpectedRevision == 0 || in.ExpectedRevision > math.MaxInt64 {
		return finance.Operation{}, checkout.ErrValidation
	}
	before, err := s.Document(ctx, session, id)
	if err != nil {
		return finance.Operation{}, err
	}
	predecessor := ""
	var authority documentAuthority
	fence, err := s.verifyDocumentFence(ctx, op, true, true)
	if err != nil {
		return finance.Operation{}, err
	}
	if err = withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, _, e := s.lock(ctx, tx); e != nil {
			return e
		}
		if e := checkDocumentFence(ctx, tx, fence, true); e != nil {
			return e
		}
		if e := lockAnchors(ctx, tx, false, session.Account.ID); e != nil {
			return e
		}
		a, e := s.accounts.currentActor(ctx, tx, session, true)
		if e != nil {
			return e
		}
		if a.Role != "super_admin" {
			return identity.ErrForbidden
		}
		var prior []byte
		e = tx.QueryRow(ctx, "SELECT intent_body FROM app.financial_operations WHERE id=$1", op).Scan(&prior)
		if e == nil {
			var intent struct {
				Request documentRecoveryRequest `json:"request"`
			}
			if json.Unmarshal(prior, &intent) != nil || intent.Request.Authority == nil {
				return checkout.ErrRecovery
			}
			predecessor = intent.Request.PredecessorOperationID
			authority = *intent.Request.Authority
		} else if errors.Is(e, pgx.ErrNoRows) {
			authority, e = documentAuthorityAt(ctx, tx, session.Account.ID)
			if e != nil {
				return e
			}
			if before.Status == "render_pending" && before.LastOperationID != nil {
				predecessor = *before.LastOperationID
			}
		} else {
			return e
		}
		return checkDocumentAuthority(ctx, tx, session.Account.ID, authority)
	}); err != nil {
		return finance.Operation{}, err
	}
	reserve := func(ctx context.Context, tx pgx.Tx) error {
		if e := lockAnchors(ctx, tx, false, session.Account.ID); e != nil {
			return e
		}
		v, d, e := s.documentRequestState(ctx, tx, session, id, op, predecessor, in.ExpectedRevision)
		if e != nil {
			return e
		}
		if e = checkDocumentAuthority(ctx, tx, session.Account.ID, authority); e != nil {
			return e
		}
		if d.Number == nil {
			if _, e = loadDocumentApproval(ctx, tx, v); e != nil {
				return e
			}
		}
		if _, e = tx.Exec(ctx, `INSERT INTO app.finance_operation_resources(operation_id,resource_kind,resource_id) VALUES($1,'document',$2)`, op, id); e != nil {
			return e
		}
		_, e = tx.Exec(ctx, "UPDATE app.finance_documents SET last_operation_id=$2 WHERE id=$1", id, op)
		return e
	}
	payload := map[string]any{"document_id": id, "request": in, "authority": authority}
	if predecessor != "" {
		payload["predecessor_operation_id"] = predecessor
	}
	_, opErr := s.documentCritical(ctx, op, "document_render", session.Account.ID, before.OrderID, payload, reserve, true, func(ctx context.Context, tx pgx.Tx) (any, error) {
		v, d, e := s.documentRequestState(ctx, tx, session, id, op, predecessor, in.ExpectedRevision)
		if e != nil {
			return nil, e
		}
		var raw []byte
		if d.Number == nil {
			a, e := loadDocumentApproval(ctx, tx, v)
			if e != nil {
				return nil, e
			}
			raw, e = allocateDocument(ctx, tx, v, a, op)
			if e != nil {
				return nil, e
			}
		} else {
			if e = tx.QueryRow(ctx, "SELECT snapshot FROM app.document_allocations WHERE document_id=$1", id).Scan(&raw); e != nil {
				return nil, e
			}
		}
		// Series and original-invoice waits must not extend expired authority.
		if _, e = s.accounts.currentActor(ctx, tx, session, true); e != nil {
			return nil, e
		}
		if e = s.documentSA(ctx, tx, session.Account.ID); e != nil {
			return nil, e
		}
		if e = checkDocumentAuthority(ctx, tx, session.Account.ID, authority); e != nil {
			return nil, e
		}
		h := sha256.Sum256(raw)
		if _, e = tx.Exec(ctx, `INSERT INTO app.document_render_requests(operation_id,document_id,actor_id,snapshot_hash) VALUES($1,$2,$3,$4)`, op, id, session.Account.ID, h[:]); e != nil {
			return nil, e
		}
		if _, e = tx.Exec(ctx, `UPDATE app.finance_documents SET status='render_pending',revision=revision+1,change_operation_id=$2 WHERE id=$1`, id, op); e != nil {
			return nil, e
		}
		return documentApplied(ctx, tx, id, op, session.Account.ID, nil)
	})
	if opErr != nil && !errors.Is(opErr, checkout.ErrPending) {
		return finance.Operation{}, opErr
	}
	out, e := s.documentOperation(ctx, session, op)
	if e != nil {
		return out, e
	}
	return out, opErr
}

func documentApplied(ctx context.Context, tx pgx.Tx, id, op, actor string, result *finance.DocumentResult) (any, error) {
	var snapshot, hash, contentHash []byte
	var approval, image, manifest string
	err := tx.QueryRow(ctx, `SELECT a.snapshot,a.snapshot_hash,p.content_hash,p.approval_ref,p.image_id,p.manifest_sha256 FROM app.document_allocations a JOIN app.document_approvals p ON p.document_id=a.approval_document_id WHERE a.document_id=$1`, id).Scan(&snapshot, &hash, &contentHash, &approval, &image, &manifest)
	if err != nil {
		return nil, err
	}
	audit := uuid.NewString()
	if _, err = tx.Exec(ctx, `INSERT INTO app.audit_events(id,actor_id,action,resource_id,revision,operation_id,reason) SELECT $1,$2,'document_render',$3,revision,$4,'explicit approved immutable document' FROM app.finance_documents WHERE id=$3`, audit, actor, id, op); err != nil {
		return nil, err
	}
	return map[string]any{"document_id": id, "snapshot": json.RawMessage(snapshot), "snapshot_sha256": hex.EncodeToString(hash), "content_sha256": hex.EncodeToString(contentHash), "approval_ref": approval, "image_id": image, "manifest_sha256": manifest, "result": result, "audit_id": audit}, nil
}

func (s *PaymentStore) PendingDocumentRenders(ctx context.Context, limit int) ([]string, error) {
	if limit < 1 || limit > 100 {
		return nil, checkout.ErrValidation
	}
	if _, err := s.verifiedHistory(ctx); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT d.id::text FROM app.finance_documents d JOIN app.financial_operations c ON c.id=d.change_operation_id JOIN app.financial_operations l ON l.id=d.last_operation_id WHERE d.status='render_pending' AND c.state='confirmed' AND l.state='confirmed' AND d.change_operation_id=d.last_operation_id ORDER BY d.id LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if ids == nil {
		ids = []string{}
	}
	return ids, err
}

func (s *PaymentStore) loadDocumentWork(ctx context.Context, tx pgx.Tx, id, request, resultOp string) (finance.DocumentWork, string, error) {
	w := finance.DocumentWork{ID: id}
	var actor string
	var hash, requested []byte
	var status, change, last, requestState string
	err := tx.QueryRow(ctx, `SELECT d.order_id,r.operation_id,r.actor_id,p.image_id,p.manifest_sha256,a.snapshot,a.snapshot_hash,r.snapshot_hash,d.status,d.change_operation_id,d.last_operation_id,f.state FROM app.finance_documents d JOIN app.document_allocations a ON a.document_id=d.id JOIN app.document_approvals p ON p.document_id=a.approval_document_id JOIN app.document_render_requests r ON r.document_id=d.id JOIN app.financial_operations f ON f.id=r.operation_id WHERE d.id=$1 AND r.operation_id=CASE WHEN $2='' THEN d.change_operation_id ELSE nullif($2,'')::uuid END`, id, request).Scan(&w.OrderID, &w.OperationID, &actor, &w.ImageID, &w.ManifestSHA256, &w.Snapshot, &hash, &requested, &status, &change, &last, &requestState)
	if errors.Is(err, pgx.ErrNoRows) {
		return w, actor, checkout.ErrConflict
	}
	if err != nil {
		return w, actor, err
	}
	if requestState != "confirmed" || status != "render_pending" || change != w.OperationID || (last != w.OperationID && last != resultOp) {
		return w, actor, checkout.ErrConflict
	}
	h := sha256.Sum256(w.Snapshot)
	var snapshot finance.DocumentSnapshot
	if !bytes.Equal(h[:], hash) || !bytes.Equal(hash, requested) || json.Unmarshal(w.Snapshot, &snapshot) != nil || snapshot.DocumentID != id || finance.ValidateDocumentSnapshot(snapshot) != nil {
		return w, actor, checkout.ErrRecovery
	}
	if err = s.documentRequestActor(ctx, tx, id, w.OperationID, actor); err != nil {
		return w, actor, err
	}
	return w, actor, nil
}

func (s *PaymentStore) LoadDocumentWork(ctx context.Context, id string) (finance.DocumentWork, error) {
	if !canonicalID(id) {
		return finance.DocumentWork{}, checkout.ErrValidation
	}
	fence, err := s.verifyDocumentFence(ctx, "", false, true)
	if err != nil {
		return finance.DocumentWork{}, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (finance.DocumentWork, error) {
		if _, _, err := s.lock(ctx, tx); err != nil {
			return finance.DocumentWork{}, err
		}
		if err := checkDocumentFence(ctx, tx, fence, true); err != nil {
			return finance.DocumentWork{}, err
		}
		w, _, err := s.loadDocumentWork(ctx, tx, id, "", "")
		return w, err
	})
}

func (s *PaymentStore) RecordDocumentResult(ctx context.Context, id, request string, result finance.DocumentResult) error {
	if !canonicalID(request) || finance.ValidateDocumentResult(id, result) != nil {
		return checkout.ErrValidation
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	op := uuid.NewSHA1(uuid.NameSpaceOID, []byte("document-result:v1|"+request+"|"+documentHash(raw))).String()
	fence, err := s.verifyDocumentFence(ctx, op, true, true)
	if err != nil {
		return err
	}
	var order, actor string
	err = withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, _, e := s.lock(ctx, tx); e != nil {
			return e
		}
		if e := checkDocumentFence(ctx, tx, fence, true); e != nil {
			return e
		}
		var current bool
		if e := tx.QueryRow(ctx, `SELECT last_operation_id IN ($2::uuid,$3::uuid) FROM app.finance_documents WHERE id=$1`, id, request, op).Scan(&current); e != nil || !current {
			return checkout.ErrConflict
		}
		var prior []byte
		e := tx.QueryRow(ctx, "SELECT result FROM app.document_render_results WHERE request_operation_id=$1 AND document_id=$2", request, id).Scan(&prior)
		if e == nil && !bytes.Equal(prior, raw) {
			return checkout.ErrConflict
		}
		if e != nil && !errors.Is(e, pgx.ErrNoRows) {
			return e
		}
		if e = tx.QueryRow(ctx, `SELECT d.order_id,r.actor_id FROM app.document_render_requests r JOIN app.finance_documents d ON d.id=r.document_id WHERE r.operation_id=$1 AND r.document_id=$2`, request, id).Scan(&order, &actor); e != nil {
			return checkout.ErrConflict
		}
		if e = lockAnchors(ctx, tx, false, actor); e != nil {
			return e
		}
		return s.documentRequestActor(ctx, tx, id, request, actor)
	})
	if err != nil {
		return err
	}
	check := func(ctx context.Context, tx pgx.Tx) (finance.DocumentWork, error) {
		if _, e := loadOrder(ctx, tx, order, true); e != nil {
			return finance.DocumentWork{}, e
		}
		if _, _, e := loadDocument(ctx, tx, id, true); e != nil {
			return finance.DocumentWork{}, e
		}
		w, _, e := s.loadDocumentWork(ctx, tx, id, request, op)
		if e != nil {
			return w, e
		}
		if result.Artifact != nil && (result.Artifact.ImageID != w.ImageID || result.Artifact.ManifestSHA256 != w.ManifestSHA256) {
			return w, checkout.ErrConflict
		}
		return w, nil
	}
	reserve := func(ctx context.Context, tx pgx.Tx) error {
		if _, e := check(ctx, tx); e != nil {
			return e
		}
		if _, e := tx.Exec(ctx, `INSERT INTO app.finance_operation_resources(operation_id,resource_kind,resource_id) VALUES($1,'document',$2)`, op, id); e != nil {
			return e
		}
		_, e := tx.Exec(ctx, "UPDATE app.finance_documents SET last_operation_id=$2 WHERE id=$1", id, op)
		return e
	}
	_, err = s.documentCritical(ctx, op, "document_result", actor, order, map[string]any{"document_id": id, "request_operation_id": request, "result": result}, reserve, true, func(ctx context.Context, tx pgx.Tx) (any, error) {
		if _, e := check(ctx, tx); e != nil {
			return nil, e
		}
		if _, e := tx.Exec(ctx, `INSERT INTO app.document_render_results(operation_id,document_id,request_operation_id,result) VALUES($1,$2,$3,$4)`, op, id, request, raw); e != nil {
			return nil, e
		}
		status := "held"
		if a := result.Artifact; a != nil {
			status = "ready"
			if _, e := tx.Exec(ctx, `INSERT INTO app.document_artifacts(document_id,result_operation_id,object_key,sha256,size,image_id,manifest_sha256) VALUES($1,$2,$3,$4,$5,$6,$7)`, id, op, a.ObjectKey, a.SHA256, a.Size, a.ImageID, a.ManifestSHA256); e != nil {
				return nil, e
			}
		}
		if _, e := tx.Exec(ctx, `UPDATE app.finance_documents SET status=$2,change_operation_id=$3,revision=revision+1 WHERE id=$1`, id, status, op); e != nil {
			return nil, e
		}
		return documentApplied(ctx, tx, id, op, actor, &result)
	})
	return err
}
