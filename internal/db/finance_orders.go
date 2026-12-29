package db

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/entitlements"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/jackc/pgx/v5"
)

func operationView(o financialOperation) checkout.Operation {
	v := checkout.Operation{OperationID: o.ID, Status: "pending"}
	if o.State == "confirmed" {
		var result financialResult
		if json.Unmarshal(o.Result, &result) == nil {
			if result.Error != "" {
				v.Status = "rejected"
				v.ErrorCode = &result.Error
			} else {
				v.Status = "confirmed"
				v.OrderID = &o.ID
			}
		}
	}
	return v
}
func (s *PaymentStore) Operation(ctx context.Context, session identity.Session, id string) (checkout.Operation, error) {
	if !canonicalID(id) {
		return checkout.Operation{}, checkout.ErrValidation
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (checkout.Operation, error) {
		if err := lockAnchors(ctx, tx, false, session.Account.ID); err != nil {
			return checkout.Operation{}, err
		}
		if err := s.student(ctx, tx, session, false); err != nil {
			return checkout.Operation{}, err
		}
		o, err := scanFinancial(tx.QueryRow(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE id=$1 AND actor_id=$2 AND kind='order_create'", id, session.Account.ID))
		if errors.Is(err, pgx.ErrNoRows) {
			return checkout.Operation{}, checkout.ErrNotFound
		}
		if err != nil {
			return checkout.Operation{}, err
		}
		return operationView(o), nil
	})
}
func (s *PaymentStore) attempt(ctx context.Context, tx pgx.Tx, student, batch string) (checkout.Attempt, error) {
	out := checkout.Attempt{ReviewReasons: []string{}}
	var id string
	err := tx.QueryRow(ctx, "SELECT operation_id FROM app.checkout_attempts WHERE student_id=$1 AND batch_id=$2", student, batch).Scan(&id)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return out, err
	}
	replace := errors.Is(err, pgx.ErrNoRows)
	if !replace {
		o, err := scanFinancial(tx.QueryRow(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE id=$1", id))
		if err != nil {
			return out, err
		}
		v := operationView(o)
		out.Operation = &v
		replace = v.Status == "rejected"
		var rejected bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.checkout_orders c JOIN app.financial_operations o ON o.id=c.change_operation_id WHERE c.id=$1 AND c.dispatch_state='rejected' AND c.provider_order_id IS NULL AND o.state='confirmed')`, id).Scan(&rejected); err != nil {
			return out, err
		}
		if rejected {
			replace = true
			v.Status = "rejected"
			code := "payment_rejected"
			v.ErrorCode = &code
		}
		var expired bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.checkout_orders c JOIN app.payment_quotes q ON q.id=c.quote_id WHERE c.id=$1 AND q.expires_at<=clock_timestamp() AND c.dispatch_state<>'rejected')`, id).Scan(&expired); err != nil {
			return out, err
		}
		if expired {
			out.ReviewReasons = append(out.ReviewReasons, "expired_order_review")
		}
	}
	var eligible bool
	err = tx.QueryRow(ctx, `SELECT NOT (SELECT held FROM app.recovery_barrier WHERE singleton)
 AND EXISTS(SELECT 1 FROM app.accounts WHERE id=$1 AND role='student' AND NOT blocked AND email_verified AND name<>'' AND phone<>'' AND security_pending IS NULL)
 AND EXISTS(SELECT 1 FROM app.public_batches b JOIN app.tax_profile_versions t ON t.price_version_id=b.price_version_id WHERE b.id=$2 AND b.price_paise BETWEEN 100 AND $3 AND t.total_paise=b.price_paise)
 AND NOT EXISTS(SELECT 1 FROM app.purchase_enrollments WHERE student_id=$1 AND batch_id=$2)`, student, batch, s.options.MaximumPaise).Scan(&eligible)
	out.AllowedActions.CreateNew = replace && eligible
	return out, err
}
func (s *PaymentStore) CurrentAttempt(ctx context.Context, session identity.Session, batch string) (checkout.Attempt, error) {
	if !canonicalID(batch) {
		return checkout.Attempt{}, checkout.ErrValidation
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (checkout.Attempt, error) {
		if err := lockAnchors(ctx, tx, false, session.Account.ID); err != nil {
			return checkout.Attempt{}, err
		}
		if err := s.student(ctx, tx, session, false); err != nil {
			return checkout.Attempt{}, err
		}
		return s.attempt(ctx, tx, session.Account.ID, batch)
	})
}
func quoteDomain(q checkout.QuoteSnapshot, hash []byte, order string) payments.Quote {
	v := q.Quote
	return payments.Quote{LocalOrderID: order, QuoteID: v.ID, StudentID: v.StudentID, CourseID: v.CourseID, BatchID: v.BatchID, PriceVersionID: v.PriceVersionID, PolicyVersionID: v.PolicyVersionID, TaxProfileVersionID: v.TaxProfileVersionID, SnapshotHash: hex.EncodeToString(hash), MerchantContext: q.MerchantContext, Total: payments.Money{AmountPaise: v.TotalPaise, Currency: v.Currency}, CourseRevision: v.CourseRevision, BatchRevision: v.BatchRevision, IssuedAt: v.IssuedAt, ExpiresAt: v.ExpiresAt, SalesCloseAt: v.SalesCloseAt, FirstClassAt: v.FirstClassAt}
}
func currentQuotedOffer(ctx context.Context, tx pgx.Tx, q checkout.QuoteSnapshot) (payments.OfferState, error) {
	return currentQuotedOfferWithClock(ctx, tx, q, nil)
}

func currentQuotedOfferWithClock(ctx context.Context, tx pgx.Tx, q checkout.QuoteSnapshot, clock *paymentObservationClock) (payments.OfferState, error) {
	v := q.Quote
	o := payments.OfferState{CourseID: v.CourseID, BatchID: v.BatchID, MerchantContext: q.MerchantContext, PriceVersionID: v.PriceVersionID, PolicyVersionID: v.PolicyVersionID, TaxProfileVersionID: v.TaxProfileVersionID, Total: payments.Money{AmountPaise: v.TotalPaise, Currency: v.Currency}}
	var courseOp, batchOp *string
	var schedule string
	var last *time.Time
	err := tx.QueryRow(ctx, `SELECT c.published,c.revision,c.change_operation_id,b.published,b.revision,b.change_operation_id,b.starts_at,b.sales_open_at,b.sales_close_at,b.has_held_classes,b.schedule_disclosure,b.ends_at FROM app.courses c JOIN app.batches b ON b.course_id=c.id WHERE c.id=$1 AND b.id=$2 FOR SHARE OF c,b`, v.CourseID, v.BatchID).Scan(&o.CoursePublished, &o.CourseRevision, &courseOp, &o.BatchPublished, &o.BatchRevision, &batchOp, &o.StartsAt, &o.SalesOpenAt, &o.SalesCloseAt, &o.HasHeldClasses, &schedule, &last)
	if errors.Is(err, pgx.ErrNoRows) {
		return o, checkout.ErrNotFound
	}
	if err != nil {
		return o, err
	}
	for _, id := range []*string{courseOp, batchOp} {
		if id != nil {
			var confirmed bool
			if err := tx.QueryRow(ctx, "SELECT state='confirmed' FROM app.security_operations WHERE id=$1", *id).Scan(&confirmed); err != nil {
				return o, err
			}
			if !confirmed {
				return o, checkout.ErrRecovery
			}
		}
	}
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.catalog_price_versions p JOIN app.catalog_policy_versions v ON v.id=$2 JOIN app.tax_profile_versions t ON t.id=$3 JOIN app.security_operations po ON po.id=p.id JOIN app.security_operations vo ON vo.id=v.id WHERE p.id=$1 AND p.batch_id=$4 AND v.course_id=$5 AND t.price_version_id=p.id AND po.state='confirmed' AND vo.state='confirmed')`, v.PriceVersionID, v.PolicyVersionID, v.TaxProfileVersionID, v.BatchID, v.CourseID).Scan(&o.QuotedVersionsValid)
	o.MateriallyChanged = scheduleChanged(q, o, schedule, last, clock.now())
	return o, err
}

func scheduleChanged(q checkout.QuoteSnapshot, o payments.OfferState, schedule string, last *time.Time, now time.Time) bool {
	endsChanged := (last == nil) != (q.LastClassAt == nil)
	if last != nil && q.LastClassAt != nil {
		endsChanged = !last.Equal(*q.LastClassAt)
	}
	return endsChanged || schedule != q.Quote.ScheduleDisclosure || !o.StartsAt.Equal(q.Quote.FirstClassAt) || !o.SalesCloseAt.Equal(q.Quote.SalesCloseAt) || (o.HasHeldClasses && now.Before(q.Quote.FirstClassAt))
}
func (s *PaymentStore) PrepareOrder(ctx context.Context, session identity.Session, id string, in checkout.CreateRequest) (checkout.StoredOrder, bool, error) {
	if !canonicalID(id) || !canonicalID(in.QuoteID) || !in.AcceptTerms {
		return checkout.StoredOrder{}, false, checkout.ErrValidation
	}
	q, err := s.Quote(ctx, session, in.QuoteID)
	if err != nil {
		return checkout.StoredOrder{}, false, err
	}
	attempt, err := s.CurrentAttempt(ctx, session, q.BatchID)
	if err != nil {
		return checkout.StoredOrder{}, false, err
	}
	same := attempt.Operation != nil && attempt.Operation.OperationID == id
	if !same && !attempt.AllowedActions.CreateNew {
		return checkout.StoredOrder{}, false, checkout.ErrPurchaseExists
	}
	if same && attempt.Operation.Status == "confirmed" {
		order, err := s.Order(ctx, session, id)
		if err == nil && order.Order.Quote.ID != in.QuoteID {
			return order, false, checkout.ErrConflict
		}
		return order, false, err
	}
	if err := withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error { return quoteUnbound(ctx, tx, in.QuoteID, id) }); err != nil {
		return checkout.StoredOrder{}, false, err
	}
	reserve := func(ctx context.Context, tx pgx.Tx) error {
		if err := lockAnchors(ctx, tx, false, session.Account.ID); err != nil {
			return err
		}
		if err := s.student(ctx, tx, session, true); err != nil {
			return err
		}
		a, err := s.attempt(ctx, tx, session.Account.ID, q.BatchID)
		if err != nil {
			return err
		}
		if !a.AllowedActions.CreateNew {
			return checkout.ErrPurchaseExists
		}
		if err := quoteUnbound(ctx, tx, in.QuoteID, id); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO app.checkout_attempts(student_id,batch_id,operation_id,quote_id) VALUES($1,$2,$3,$4) ON CONFLICT(student_id,batch_id) DO UPDATE SET operation_id=excluded.operation_id,quote_id=excluded.quote_id,created_at=clock_timestamp()`, session.Account.ID, q.BatchID, id, in.QuoteID)
		return err
	}
	_, err = s.critical(ctx, id, "order_create", session.Account.ID, id, in, reserve, func(ctx context.Context, tx pgx.Tx) (any, error) {
		snap, hash, err := loadQuote(ctx, tx, in.QuoteID)
		if err != nil {
			return nil, err
		}
		if snap.Quote.StudentID != session.Account.ID {
			return nil, checkout.ErrNotFound
		}
		offer, err := currentQuotedOffer(ctx, tx, snap)
		if err != nil {
			return nil, err
		}
		if err := s.student(ctx, tx, session, true); err != nil {
			return nil, err
		}
		if !time.Now().Before(snap.Quote.ExpiresAt) {
			return nil, checkout.ErrQuoteExpired
		}
		if !offer.CoursePublished || !offer.BatchPublished || offer.Canceled || offer.HasHeldClasses || offer.MateriallyChanged || !offer.QuotedVersionsValid {
			return nil, checkout.ErrOfferChanged
		}
		state := payments.PurchaseState{Access: payments.AccessState{EnrollmentState: entitlements.PendingAdmission, RefundAccess: payments.RefundUnreviewed}}
		encoded, err := json.Marshal(state)
		if err != nil {
			return nil, err
		}
		receipt := "lb_" + strings.ReplaceAll(id, "-", "")
		_, err = tx.Exec(ctx, `INSERT INTO app.checkout_orders(id,quote_id,student_id,batch_id,merchant_context,receipt,purchase_state,change_operation_id) VALUES($1,$2,$3,$4,$5,$6,$7,$1)`, id, in.QuoteID, session.Account.ID, snap.Quote.BatchID, snap.MerchantContext, receipt, encoded)
		return map[string]any{"order_id": id, "quote": snap, "snapshot_hash": hex.EncodeToString(hash), "receipt": receipt, "accepted_terms": true, "state": state}, err
	})
	if err != nil {
		if errors.Is(err, checkout.ErrPending) {
			pending, readErr := s.Order(ctx, session, id)
			if readErr == nil {
				return pending, false, err
			}
		}
		return checkout.StoredOrder{}, false, err
	}
	order, err := s.Order(ctx, session, id)
	return order, !same, err
}

func quoteUnbound(ctx context.Context, tx pgx.Tx, quote, order string) error {
	var used bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.checkout_orders WHERE quote_id=$1 AND id<>$2)", quote, order).Scan(&used); err != nil {
		return err
	}
	if used {
		return checkout.ErrConflict
	}
	return nil
}

func loadOrder(ctx context.Context, tx pgx.Tx, id string, lock bool) (checkout.StoredOrder, error) {
	var v checkout.StoredOrder
	var snapshot, state, hash []byte
	var confirmed bool
	suffix := ""
	if lock {
		suffix = " FOR UPDATE OF c"
	}
	err := tx.QueryRow(ctx, `SELECT c.id,q.snapshot,q.snapshot_hash,c.purchase_state,c.receipt,c.dispatch_state,c.provider_order_id,c.revision,c.created_at,c.updated_at,c.payment_status,c.reconciliation_state,c.review_reasons,o.state='confirmed',o.epoch FROM app.checkout_orders c JOIN app.payment_quotes q ON q.id=c.quote_id JOIN app.financial_operations o ON o.id=c.change_operation_id WHERE c.id=$1`+suffix, id).Scan(&v.Order.ID, &snapshot, &hash, &state, &v.Receipt, &v.DispatchState, &v.Order.ProviderOrderID, &v.Order.Revision, &v.Order.CreatedAt, &v.Order.UpdatedAt, &v.Order.PaymentStatus, &v.Order.ReconciliationState, &v.Order.ReviewReasons, &confirmed, &v.Epoch)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, checkout.ErrNotFound
	}
	if err != nil {
		return v, err
	}
	digest := sha256.Sum256(snapshot)
	if hex.EncodeToString(digest[:]) != hex.EncodeToString(hash) || json.Unmarshal(snapshot, &v.Snapshot) != nil || json.Unmarshal(state, &v.State) != nil {
		return v, checkout.ErrRecovery
	}
	v.SnapshotHash = hex.EncodeToString(hash)
	v.Confirmed = confirmed
	v.Order.Quote = v.Snapshot.Quote
	v.Order.Quote.ServerNow = time.Now().UTC()
	v.Order.Status = "created"
	if v.Order.ReviewReasons == nil {
		v.Order.ReviewReasons = []string{}
	}
	if v.DispatchState == "associated" {
		v.Order.Status = "awaiting_payment"
	}
	if v.DispatchState == "unknown" && !v.State.Financial.Captured {
		v.Order.PaymentStatus = "unknown"
	}
	if v.DispatchState == "rejected" {
		v.Order.Status = "canceled"
	}
	if !time.Now().Before(v.Order.Quote.ExpiresAt) && !v.State.Financial.Captured {
		v.Order.Status = "expired"
	}
	if v.State.Financial.Captured {
		v.Order.Status = "paid"
		confirmedAt := v.State.Financial.PurchaseConfirmedAt
		v.Order.PurchaseConfirmedAt = &confirmedAt
		expiry, err := entitlements.AccessExpiresAt(confirmedAt)
		if err != nil {
			return v, checkout.ErrRecovery
		}
		v.Order.AccessExpiresAt = &expiry
		enrollment := string(v.State.Access.EnrollmentState)
		if enrollment == string(entitlements.Active) && !time.Now().Before(expiry) {
			enrollment = string(entitlements.Expired)
		}
		v.Order.EnrollmentState = &enrollment
	}
	if len(v.Order.ReviewReasons) > 0 {
		v.Order.Status = "review_required"
	}
	if !confirmed {
		v.Order.ReconciliationState = "pending"
		v.Order.EnrollmentState = nil
		v.Order.Status = "review_required"
	}
	return v, nil
}
func (s *PaymentStore) Order(ctx context.Context, session identity.Session, id string) (checkout.StoredOrder, error) {
	if !canonicalID(id) {
		return checkout.StoredOrder{}, checkout.ErrValidation
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (checkout.StoredOrder, error) {
		if err := lockAnchors(ctx, tx, false, session.Account.ID); err != nil {
			return checkout.StoredOrder{}, err
		}
		if err := s.student(ctx, tx, session, false); err != nil {
			return checkout.StoredOrder{}, err
		}
		v, err := loadOrder(ctx, tx, id, false)
		if errors.Is(err, checkout.ErrNotFound) {
			v, err = loadReservedOrder(ctx, tx, id, session.Account.ID)
		}
		if err != nil {
			return v, err
		}
		if v.Snapshot.Quote.StudentID != session.Account.ID {
			return checkout.StoredOrder{}, checkout.ErrNotFound
		}
		return v, nil
	})
}

func loadReservedOrder(ctx context.Context, tx pgx.Tx, id, owner string) (checkout.StoredOrder, error) {
	var v checkout.StoredOrder
	var quote string
	err := tx.QueryRow(ctx, `SELECT a.quote_id,o.created_at,o.epoch FROM app.checkout_attempts a JOIN app.financial_operations o ON o.id=a.operation_id WHERE o.id=$1 AND a.student_id=$2 AND o.kind='order_create' AND o.state<>'confirmed'`, id, owner).Scan(&quote, &v.Order.CreatedAt, &v.Epoch)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, checkout.ErrNotFound
	}
	if err != nil {
		return v, err
	}
	snapshot, hash, err := loadQuote(ctx, tx, quote)
	if err != nil {
		return v, err
	}
	v.Snapshot = snapshot
	v.SnapshotHash = hex.EncodeToString(hash)
	v.Order.ID = id
	v.Order.Quote = snapshot.Quote
	v.Order.Quote.ServerNow = time.Now().UTC()
	v.Order.Status = "created"
	v.Order.PaymentStatus = "created"
	v.Order.ReconciliationState = "pending"
	v.Order.ReviewReasons = []string{}
	v.Order.Revision = 1
	v.Order.UpdatedAt = v.Order.CreatedAt
	v.DispatchState = "pending"
	v.Receipt = "lb_" + strings.ReplaceAll(id, "-", "")
	return v, nil
}
func (s *PaymentStore) Orders(ctx context.Context, session identity.Session, limit int, after string) (checkout.OrderPage, error) {
	if limit < 1 || limit > 100 || (after != "" && !canonicalID(after)) {
		return checkout.OrderPage{}, checkout.ErrValidation
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (checkout.OrderPage, error) {
		page := checkout.OrderPage{Orders: []checkout.Order{}}
		if err := lockAnchors(ctx, tx, false, session.Account.ID); err != nil {
			return page, err
		}
		if err := s.student(ctx, tx, session, false); err != nil {
			return page, err
		}
		rows, err := tx.Query(ctx, "SELECT id::text FROM app.checkout_orders WHERE student_id=$1 AND ($2='' OR id>nullif($2,'')::uuid) ORDER BY id LIMIT $3", session.Account.ID, after, limit+1)
		if err != nil {
			return page, err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return page, err
		}
		if len(ids) > limit {
			ids = ids[:limit]
			cursor := ids[limit-1]
			page.NextCursor = &cursor
		}
		for _, id := range ids {
			v, err := loadOrder(ctx, tx, id, false)
			if err != nil {
				return page, err
			}
			page.Orders = append(page.Orders, v.Order)
		}
		return page, nil
	})
}
