package db

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/entitlements"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/jackc/pgx/v5"
)

type learningProof struct {
	Security securityHistory
	Finance  financialHistory
}

func (s *LiveStore) learningProof(ctx context.Context) (learningProof, error) {
	var p learningProof
	if s == nil || s.payments == nil || s.pool == nil || s.payments.journal == nil || s.payments.accounts == nil {
		return p, live.ErrRecovery
	}
	var err error
	p.Security, err = s.securityProof(ctx)
	if err == nil {
		p.Finance, err = s.payments.history(ctx)
		if err == nil {
			err = s.payments.journal.Verify(ctx, p.Finance.Epoch, p.Finance.Records)
		}
		if err != nil {
			err = live.ErrRecovery
		}
	}
	if ctx.Err() != nil {
		return p, ctx.Err()
	}
	if err == nil && p.Security.Epoch != p.Finance.Epoch {
		err = live.ErrRecovery
	}
	return p, err
}

func (s *LiveStore) ResolveLearning(ctx context.Context, session identity.Session, batchID string) (live.LearningAccess, error) {
	if !canonicalID(batchID) {
		return live.LearningAccess{}, live.ErrValidation
	}
	p, err := s.learningProof(ctx)
	if err != nil {
		return live.LearningAccess{}, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (live.LearningAccess, error) {
		return s.learningAt(ctx, tx, session, batchID, true, p)
	})
}

// Callers add their resource visibility; sales windows never govern purchased access.
func (s *LiveStore) learningAt(ctx context.Context, tx pgx.Tx, session identity.Session, batchID string, visible bool, p learningProof) (live.LearningAccess, error) {
	out := live.LearningAccess{AccountID: session.Account.ID, BatchID: batchID}
	epoch, revision, err := s.payments.lock(ctx, tx)
	if err != nil {
		return live.LearningAccess{}, err
	}
	if epoch != p.Finance.Epoch || revision != p.Finance.Revision {
		return live.LearningAccess{}, live.ErrRecovery
	}
	if err = exportSecurityCurrent(ctx, tx, p.Security); err != nil {
		return live.LearningAccess{}, err
	}
	if err = learningFinanceCurrent(ctx, tx, p.Finance); err != nil {
		return live.LearningAccess{}, err
	}
	_, original, err := s.browserActor(ctx, tx, session)
	if err != nil {
		return live.LearningAccess{}, err
	}
	var state entitlements.State
	var storedExpiry time.Time
	var orderChange string
	var orderStudent, orderBatch, orderMerchant string
	var published bool
	err = tx.QueryRow(ctx, `SELECT e.order_id,e.payment_id,e.purchase_confirmed_at,e.access_expires_at,e.state,e.change_operation_id,
 b.course_id,c.published AND b.published AND c.content_approval_ref<>''
 AND (c.change_operation_id IS NULL OR EXISTS(SELECT 1 FROM app.security_operations o WHERE o.id=c.change_operation_id AND o.state='confirmed'))
 AND (b.change_operation_id IS NULL OR EXISTS(SELECT 1 FROM app.security_operations o WHERE o.id=b.change_operation_id AND o.state='confirmed')),
 q.change_operation_id,q.student_id,q.batch_id,q.merchant_context FROM app.purchase_enrollments e JOIN app.batches b ON b.id=e.batch_id
 JOIN app.courses c ON c.id=b.course_id JOIN app.checkout_orders q ON q.id=e.order_id
 WHERE e.student_id=$1 AND e.batch_id=$2 FOR SHARE OF e,b,c,q`, session.Account.ID, batchID).Scan(&out.OrderID, &out.PaymentID, &out.PurchaseConfirmedAt, &storedExpiry, &state, &out.OperationID, &out.CourseID, &published, &orderChange, &orderStudent, &orderBatch, &orderMerchant)
	if errors.Is(err, pgx.ErrNoRows) {
		return live.LearningAccess{}, live.ErrNotFound
	}
	if err != nil {
		return live.LearningAccess{}, err
	}
	o, err := loadOrder(ctx, tx, out.OrderID, false)
	if err != nil {
		return live.LearningAccess{}, err
	}
	expiry, expiryErr := entitlements.AccessExpiresAt(out.PurchaseConfirmedAt)
	if expiryErr != nil || !storedExpiry.Equal(expiry) || orderChange != out.OperationID || !o.Confirmed || o.Epoch != epoch ||
		orderStudent != out.AccountID || orderBatch != batchID || orderMerchant != o.Snapshot.MerchantContext ||
		o.Order.Quote.StudentID != out.AccountID || o.Order.Quote.BatchID != batchID || o.Order.Quote.CourseID != out.CourseID ||
		!o.State.Financial.Captured || o.State.Financial.CapturedPaymentID != out.PaymentID ||
		!o.State.Financial.PurchaseConfirmedAt.Equal(out.PurchaseConfirmedAt) || o.State.Access.EnrollmentState != state {
		return live.LearningAccess{}, live.ErrRecovery
	}
	created, err := scanFinancial(tx.QueryRow(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE id=$1", out.OrderID))
	if err != nil {
		return live.LearningAccess{}, err
	}
	if err = learningOriginalPurchase(created, o); err != nil {
		return live.LearningAccess{}, err
	}
	op, err := scanFinancial(tx.QueryRow(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE id=$1", out.OperationID))
	if err != nil {
		return live.LearningAccess{}, err
	}
	if err = learningPurchaseReceipt(op, o); err != nil {
		return live.LearningAccess{}, err
	}
	actor, authority, err := s.browserActor(ctx, tx, session)
	if err != nil {
		return live.LearningAccess{}, err
	}
	if authority != original {
		return live.LearningAccess{}, identity.ErrForbidden
	}
	if err = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&out.CheckedAt); err != nil {
		return live.LearningAccess{}, err
	}
	decision := entitlements.Resolve(entitlements.Request{
		Subject:    entitlements.Subject{ID: actor.ID, Active: !actor.Blocked, SessionCurrent: true, ProfileComplete: actor.ProfileComplete && actor.EmailVerified},
		Enrollment: entitlements.Enrollment{StudentID: out.AccountID, BatchID: batchID, State: state, PurchaseConfirmedAt: out.PurchaseConfirmedAt},
		Resource:   entitlements.Resource{BatchID: batchID, Published: published, Visible: visible}, Now: out.CheckedAt,
	})
	if !decision.Allowed {
		return live.LearningAccess{}, identity.ErrForbidden
	}
	out.ExpiresAt, out.Authority = decision.ExpiresAt, authority
	return out, nil
}

func learningFinanceCurrent(ctx context.Context, tx pgx.Tx, h financialHistory) error {
	rows, err := tx.Query(ctx, "SELECT "+financialColumns+" FROM app.financial_operations ORDER BY id LIMIT 501")
	if err != nil {
		return err
	}
	defer rows.Close()
	i := 0
	for rows.Next() {
		o, err := scanFinancial(rows)
		if err != nil {
			return err
		}
		if o.State != "confirmed" || o.Epoch != h.Epoch || i+1 >= len(h.Records) {
			return live.ErrRecovery
		}
		intent, applied := h.Records[i], h.Records[i+1]
		if intent.OperationID != o.ID || applied.OperationID != o.ID || intent.Kind != o.Kind || applied.Kind != o.Kind ||
			intent.Stage != "intent" || applied.Stage != "applied" || !bytes.Equal(intent.Body, o.Intent) || !bytes.Equal(applied.Body, financeReceipt(o)) {
			return live.ErrRecovery
		}
		i += 2
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if i != len(h.Records) {
		return live.ErrRecovery
	}
	return nil
}

func learningReceiptRequest(op financialOperation, order checkout.StoredOrder) (json.RawMessage, error) {
	var in struct {
		Epoch   int64           `json:"epoch"`
		ID      string          `json:"operation_id"`
		Kind    string          `json:"kind"`
		Actor   string          `json:"actor_id"`
		Order   string          `json:"order_id"`
		Hash    string          `json:"request_sha256"`
		Request json.RawMessage `json:"request"`
	}
	if op.State != "confirmed" || op.Epoch != order.Epoch || op.OrderID != order.Order.ID || json.Unmarshal(op.Intent, &in) != nil ||
		in.ID != op.ID || in.Epoch != op.Epoch || in.Kind != op.Kind || in.Actor != op.ActorID || in.Order != op.OrderID {
		return nil, live.ErrRecovery
	}
	hash := hashBytes(append([]byte(op.Kind+"|"+op.ActorID+"|"+op.OrderID+"|"), in.Request...))
	if in.Hash != hex.EncodeToString(hash) || !bytes.Equal(hash, op.Hash) {
		return nil, live.ErrRecovery
	}
	return in.Request, nil
}

func learningOriginalPurchase(op financialOperation, order checkout.StoredOrder) error {
	request, err := learningReceiptRequest(op, order)
	var in checkout.CreateRequest
	if err != nil || op.ID != order.Order.ID || op.Kind != "order_create" || op.ActorID != order.Order.Quote.StudentID ||
		json.Unmarshal(request, &in) != nil || !in.AcceptTerms || in.QuoteID != order.Order.Quote.ID {
		return live.ErrRecovery
	}
	var result financialResult
	var data struct {
		OrderID       string                 `json:"order_id"`
		Quote         checkout.QuoteSnapshot `json:"quote"`
		SnapshotHash  string                 `json:"snapshot_hash"`
		Receipt       string                 `json:"receipt"`
		AcceptedTerms bool                   `json:"accepted_terms"`
	}
	if json.Unmarshal(op.Result, &result) != nil || result.Error != "" || json.Unmarshal(result.Data, &data) != nil ||
		data.OrderID != order.Order.ID || !data.AcceptedTerms || data.SnapshotHash != order.SnapshotHash || data.Receipt != order.Receipt {
		return live.ErrRecovery
	}
	raw, err := json.Marshal(data.Quote)
	if err != nil || hex.EncodeToString(hashBytes(raw)) != order.SnapshotHash {
		return live.ErrRecovery
	}
	return nil
}

func learningPurchaseReceipt(op financialOperation, order checkout.StoredOrder) error {
	if _, err := learningReceiptRequest(op, order); err != nil {
		return err
	}
	var result financialResult
	if json.Unmarshal(op.Result, &result) != nil || result.Error != "" {
		return live.ErrRecovery
	}
	var state payments.PurchaseState
	switch op.Kind {
	case "payment_observe":
		var v struct {
			Transition   *payments.Transition   `json:"transition"`
			SnapshotHash string                 `json:"snapshot_hash"`
			Quote        checkout.QuoteSnapshot `json:"quote"`
			Revision     uint64                 `json:"order_revision"`
		}
		if json.Unmarshal(result.Data, &v) != nil || v.Transition == nil || v.SnapshotHash != order.SnapshotHash || v.Revision != order.Order.Revision {
			return live.ErrRecovery
		}
		quote, err := json.Marshal(v.Quote)
		if err != nil || hex.EncodeToString(hashBytes(quote)) != order.SnapshotHash {
			return live.ErrRecovery
		}
		state = payments.PurchaseState{Financial: v.Transition.Financial, Access: v.Transition.Access}
	case "dispute_access":
		var v struct {
			OrderID string                  `json:"order_id"`
			State   *payments.PurchaseState `json:"state"`
		}
		if json.Unmarshal(result.Data, &v) != nil || v.OrderID != order.Order.ID || v.State == nil {
			return live.ErrRecovery
		}
		state = *v.State
	default:
		return live.ErrRecovery
	}
	if state != order.State {
		return live.ErrRecovery
	}
	return nil
}
