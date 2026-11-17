package db

import (
	"context"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/entitlements"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/jackc/pgx/v5"
)

func (s *LiveStore) liveEntitledCountAt(ctx context.Context, tx pgx.Tx, batchID string, p learningProof) (*int, error) {
	if s == nil || s.payments == nil || s.payments.accounts == nil || tx == nil || ctx == nil || !canonicalID(batchID) {
		return nil, live.ErrRecovery
	}
	current := func() error {
		epoch, revision, err := s.payments.lock(ctx, tx)
		if err != nil {
			return err
		}
		if epoch != p.Finance.Epoch || revision != p.Finance.Revision || epoch != p.Security.Epoch {
			return live.ErrRecovery
		}
		if err = exportSecurityCurrent(ctx, tx, p.Security); err != nil {
			return err
		}
		return learningFinanceCurrent(ctx, tx, p.Finance)
	}
	if err := current(); err != nil {
		return nil, err
	}
	type enrollment struct {
		account, order, payment, change, course string
		purchased, expires                      time.Time
		state                                   entitlements.State
	}
	rows, err := tx.Query(ctx, `SELECT e.student_id,e.order_id,e.payment_id,e.change_operation_id,b.course_id,
 e.purchase_confirmed_at,e.access_expires_at,e.state
 FROM app.purchase_enrollments e JOIN app.batches b ON b.id=e.batch_id
 WHERE e.batch_id=$1 ORDER BY e.student_id LIMIT 501 FOR SHARE OF e,b`, batchID)
	if err != nil {
		return nil, err
	}
	var cohort []enrollment
	for rows.Next() {
		var e enrollment
		if err = rows.Scan(&e.account, &e.order, &e.payment, &e.change, &e.course, &e.purchased, &e.expires, &e.state); err != nil {
			rows.Close()
			return nil, err
		}
		cohort = append(cohort, e)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(cohort) > 500 {
		return nil, nil
	}
	for _, e := range cohort {
		o, err := loadOrder(ctx, tx, e.order, true)
		if err != nil {
			return nil, err
		}
		var student, batch, merchant, change string
		if err = tx.QueryRow(ctx, `SELECT student_id,batch_id,merchant_context,change_operation_id
 FROM app.checkout_orders WHERE id=$1`, e.order).Scan(&student, &batch, &merchant, &change); err != nil {
			return nil, err
		}
		expiry, expiryErr := entitlements.AccessExpiresAt(e.purchased)
		if expiryErr != nil || !expiry.Equal(e.expires) || change != e.change || !o.Confirmed || o.Epoch != p.Finance.Epoch ||
			student != e.account || batch != batchID || merchant != o.Snapshot.MerchantContext ||
			o.Order.Quote.StudentID != e.account || o.Order.Quote.BatchID != batchID || o.Order.Quote.CourseID != e.course ||
			!o.State.Financial.Captured || e.payment == "" || o.State.Financial.CapturedPaymentID != e.payment ||
			!o.State.Financial.PurchaseConfirmedAt.Equal(e.purchased) || o.State.Access.EnrollmentState != e.state {
			return nil, live.ErrRecovery
		}
		switch e.state {
		case entitlements.PendingAdmission, entitlements.Active, entitlements.Suspended, entitlements.Revoked, entitlements.Expired:
		default:
			return nil, live.ErrRecovery
		}
		original, err := scanFinancial(tx.QueryRow(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE id=$1", e.order))
		if err != nil {
			return nil, err
		}
		if err = learningOriginalPurchase(original, o); err != nil {
			return nil, err
		}
		op, err := scanFinancial(tx.QueryRow(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE id=$1", e.change))
		if err != nil {
			return nil, err
		}
		if err = learningPurchaseReceipt(op, o); err != nil {
			return nil, err
		}
	}
	if err = current(); err != nil {
		return nil, err
	}
	var now time.Time
	if err = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return nil, err
	}
	accounts := make(map[string]struct{}, len(cohort))
	for _, e := range cohort {
		if e.state == entitlements.Active && !now.Before(e.purchased) && now.Before(e.expires) {
			accounts[e.account] = struct{}{}
		}
	}
	n := len(accounts)
	return &n, nil
}
