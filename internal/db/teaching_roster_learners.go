package db

import (
	"context"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/entitlements"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/teaching"
	"github.com/jackc/pgx/v5"
)

func (s *TeachingStore) BatchRoster(ctx context.Context, session identity.Session, batch string, q teaching.Query) (teaching.RosterPage, error) {
	return s.roster(ctx, session, batch, "", q)
}

func (s *TeachingStore) ClassRoster(ctx context.Context, session identity.Session, batch, class string, q teaching.Query) (teaching.RosterPage, error) {
	if !canonicalID(class) {
		return teaching.RosterPage{}, teaching.ErrValidation
	}
	return s.roster(ctx, session, batch, class, q)
}

func (s *TeachingStore) roster(ctx context.Context, session identity.Session, batch, class string, q teaching.Query) (teaching.RosterPage, error) {
	var zero teaching.RosterPage
	if ctx == nil || !canonicalID(batch) || q.Validate() != nil {
		return zero, teaching.ErrValidation
	}
	p, err := s.proof(ctx, class != "")
	if err != nil {
		return zero, err
	}
	var cut *teachingCut
	return teachingTx(ctx, s.access.pool, &cut, func(ctx context.Context, tx pgx.Tx) (teaching.RosterPage, error) {
		page := teaching.RosterPage{Page: teaching.Page[teaching.Learner]{Items: []teaching.Learner{}}, BatchID: batch}
		if class != "" {
			page.ClassID = &class
		}
		if err := s.currentProof(ctx, tx, p); err != nil {
			return zero, err
		}
		a, err := s.access.accounts.currentActor(ctx, tx, session, false)
		if err != nil {
			return zero, err
		}
		if err = teachingRole(a); err != nil {
			return zero, err
		}
		rows, err := tx.Query(ctx, `SELECT e.student_id FROM app.purchase_enrollments e
 WHERE e.batch_id=$1 AND ($2='' OR e.student_id>NULLIF($2,'')::uuid)
 AND e.state='active' AND e.purchase_confirmed_at<=clock_timestamp() AND e.access_expires_at>clock_timestamp()
 ORDER BY e.student_id LIMIT $3`, batch, q.After, q.Limit+1)
		if err != nil {
			return zero, err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return zero, err
		}
		var classes []string
		if class != "" {
			var exists bool
			if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.classes WHERE id=$1 AND batch_id=$2)`, class, batch).Scan(&exists); err != nil {
				return zero, err
			}
			if !exists {
				return zero, teaching.ErrNotFound
			}
			classes = []string{class}
		}
		if err = s.locks(ctx, tx, session, classes, ids); err != nil {
			return zero, err
		}
		cut, err = s.cut(ctx, tx, session)
		if err != nil {
			return zero, err
		}
		if class != "" {
			_, err = s.class(ctx, tx, cut, class, batch)
		} else {
			_, err = s.batch(ctx, tx, cut, batch)
		}
		if err != nil {
			return zero, err
		}
		for _, id := range ids {
			learner, err := teachingLearner(ctx, tx, id, batch, p.learning, cut)
			if err != nil {
				return zero, err
			}
			page.Items = append(page.Items, learner)
		}
		if err = s.currentProof(ctx, tx, p); err != nil {
			return zero, err
		}
		if len(page.Items) > q.Limit {
			page.Items = page.Items[:q.Limit]
			page.NextCursor = &page.Items[q.Limit-1].AccountID
		}
		if err = cut.finish(ctx, tx); err != nil {
			return zero, err
		}
		return page, nil
	})
}

func teachingLearner(ctx context.Context, tx pgx.Tx, id, batch string, p learningProof, cut *teachingCut) (teaching.Learner, error) {
	var out teaching.Learner
	var order, payment, change, course string
	var bought, expires time.Time
	var state entitlements.State
	err := tx.QueryRow(ctx, `SELECT e.student_id,a.name,e.order_id,e.payment_id,e.change_operation_id,b.course_id,e.purchase_confirmed_at,e.access_expires_at,e.state
 FROM app.purchase_enrollments e JOIN app.accounts a ON a.id=e.student_id JOIN app.batches b ON b.id=e.batch_id
 WHERE e.student_id=$1 AND e.batch_id=$2 FOR SHARE OF e,a,b`, id, batch).Scan(&out.AccountID, &out.Name, &order, &payment, &change, &course, &bought, &expires, &state)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, live.ErrRecovery
	}
	if err != nil {
		return out, err
	}
	o, err := loadOrder(ctx, tx, order, true)
	if err != nil {
		return out, err
	}
	var orderStudent, orderBatch, orderMerchant, orderChange string
	if err = tx.QueryRow(ctx, `SELECT student_id,batch_id,merchant_context,change_operation_id FROM app.checkout_orders WHERE id=$1`, order).Scan(&orderStudent, &orderBatch, &orderMerchant, &orderChange); err != nil {
		return out, err
	}
	expiry, expiryErr := entitlements.AccessExpiresAt(bought)
	if expiryErr != nil || !expires.Equal(expiry) || !o.Confirmed || o.Epoch != p.Finance.Epoch ||
		orderStudent != id || orderBatch != batch || orderMerchant != o.Snapshot.MerchantContext || orderChange != change ||
		o.Order.Quote.StudentID != id || o.Order.Quote.BatchID != batch || o.Order.Quote.CourseID != course ||
		!o.State.Financial.Captured || payment == "" || o.State.Financial.CapturedPaymentID != payment ||
		!o.State.Financial.PurchaseConfirmedAt.Equal(bought) || o.State.Access.EnrollmentState != state {
		return out, live.ErrRecovery
	}
	original, err := scanFinancial(tx.QueryRow(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE id=$1", order))
	if err != nil {
		return out, err
	}
	if err = learningOriginalPurchase(original, o); err != nil {
		return out, err
	}
	current, err := scanFinancial(tx.QueryRow(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE id=$1", change))
	if err != nil {
		return out, err
	}
	if err = learningPurchaseReceipt(current, o); err != nil {
		return out, err
	}
	if state != entitlements.Active {
		return out, identity.ErrForbidden
	}
	cut.enrollments = append(cut.enrollments, teachingWindow{bought, &expires})
	return out, nil
}
