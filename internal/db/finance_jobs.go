package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var eventKey = regexp.MustCompile(`^[A-Za-z0-9_-]{1,200}$`)

func (s *PaymentStore) QueueReconciliation(ctx context.Context, session identity.Session, id, key string) error {
	if !canonicalID(id) || !canonicalID(key) {
		return checkout.ErrValidation
	}
	return withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := lockAnchors(ctx, tx, false, session.Account.ID); err != nil {
			return err
		}
		if err := s.student(ctx, tx, session, false); err != nil {
			return err
		}
		var owner string
		if err := tx.QueryRow(ctx, "SELECT student_id FROM app.checkout_orders WHERE id=$1", id).Scan(&owner); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return checkout.ErrNotFound
			}
			return err
		}
		if owner != session.Account.ID {
			return checkout.ErrNotFound
		}
		tag, err := tx.Exec(ctx, `INSERT INTO app.payment_reconcile_requests(id,student_id,order_id) VALUES($1,$2,$3) ON CONFLICT(id) DO NOTHING`, key, owner, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			var bound bool
			if err = tx.QueryRow(ctx, "SELECT student_id=$2 AND order_id=$3 FROM app.payment_reconcile_requests WHERE id=$1", key, owner, id).Scan(&bound); err != nil {
				return err
			}
			if !bound {
				return checkout.ErrConflict
			}
			return nil
		}
		_, err = tx.Exec(ctx, "SELECT app.enqueue_payment_job('payment_reconcile',$1)", id)
		return err
	})
}

func (s *PaymentStore) Intake(parent context.Context, eventID string, v payments.VerifiedWebhook) (bool, error) {
	merchant := s.options.MerchantContext
	if v.Binding != nil {
		merchant = v.Binding.MerchantContext
	}
	if !eventKey.MatchString(eventID) || !s.paymentEventBinding(merchant, v) || (v.Binding != nil && v.EventID != eventID) {
		return false, checkout.ErrValidation
	}
	body, err := json.Marshal(v)
	if err != nil {
		return false, err
	}
	if len(body) > 256<<10 {
		return false, checkout.ErrValidation
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	type result struct{ duplicate, conflict bool }
	value, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (result, error) {
		id := uuid.NewString()
		tag, err := tx.Exec(ctx, `INSERT INTO app.payment_events(id,merchant_context,event_id,body_hash,verified_event) VALUES($1,$2,$3,$4,$5) ON CONFLICT(merchant_context,event_id) DO NOTHING`, id, merchant, eventID, v.BodySHA256[:], body)
		if err != nil {
			return result{}, err
		}
		var hash []byte
		var conflict bool
		if err = tx.QueryRow(ctx, "SELECT id,body_hash,conflict FROM app.payment_events WHERE merchant_context=$1 AND event_id=$2 FOR UPDATE", merchant, eventID).Scan(&id, &hash, &conflict); err != nil {
			return result{}, err
		}
		if conflict {
			return result{conflict: true}, nil
		}
		if !bytes.Equal(hash, v.BodySHA256[:]) {
			if _, err = tx.Exec(ctx, "SELECT revision FROM app.financial_guard WHERE singleton FOR UPDATE"); err != nil {
				return result{}, err
			}
			_, err = tx.Exec(ctx, "UPDATE app.payment_events SET conflict=true WHERE id=$1", id)
			if err == nil {
				err = bumpFinance(ctx, tx)
			}
			return result{conflict: true}, err
		}
		if tag.RowsAffected() > 0 {
			if _, err = tx.Exec(ctx, "SELECT app.enqueue_payment_job('payment_event',$1)", id); err != nil {
				return result{}, err
			}
		}
		return result{duplicate: tag.RowsAffected() == 0}, nil
	})
	if err != nil {
		return false, err
	}
	if value.conflict {
		return false, checkout.ErrConflict
	}
	return value.duplicate, nil
}

func (s *PaymentStore) paymentEventBinding(merchant string, event payments.VerifiedWebhook) bool {
	if event.Binding == nil {
		return merchant != "" && merchant == s.options.MerchantContext && event.AccountID == strings.Split(merchant, ":")[0]
	}
	b := *event.Binding
	if b.Provider != "cashfree" || b.Validate() != nil || b.MerchantContext != merchant || !eventKey.MatchString(event.EventID) {
		return false
	}
	allowed := false
	for _, configured := range s.options.GatewayBindings {
		allowed = allowed || configured == b
	}
	if !allowed || event.AccountID != strings.Split(merchant, ":")[1] || len(event.OrderID) < 3 || len(event.OrderID) > 45 || !eventKey.MatchString(event.OrderID) {
		return false
	}
	if event.Order != nil && (!payments.SameGateway(&b, event.Order.Binding) || event.Order.MerchantContext != merchant || event.Order.ID != event.OrderID) {
		return false
	}
	if event.Payment != nil && (!payments.SameGateway(&b, event.Payment.Binding) || event.Payment.MerchantContext != merchant || event.Payment.OrderID != event.OrderID) {
		return false
	}
	return event.Refund == nil || payments.SameGateway(&b, event.Refund.Binding)
}

func (s *PaymentStore) EventOrder(ctx context.Context, id string) (string, error) {
	if !canonicalID(id) {
		return "", checkout.ErrValidation
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (string, error) {
		var raw []byte
		var conflict bool
		var merchant string
		if err := tx.QueryRow(ctx, "SELECT verified_event,conflict,merchant_context FROM app.payment_events WHERE id=$1", id).Scan(&raw, &conflict, &merchant); err != nil {
			return "", err
		}
		if conflict {
			return "", checkout.ErrConflict
		}
		var event payments.VerifiedWebhook
		if json.Unmarshal(raw, &event) != nil || !s.paymentEventBinding(merchant, event) {
			return "", checkout.ErrRecovery
		}
		providerID := event.OrderID
		if event.Order != nil {
			if providerID != "" && providerID != event.Order.ID {
				return "", checkout.ErrConflict
			}
			providerID = event.Order.ID
		}
		if event.Payment != nil {
			if providerID != "" && providerID != event.Payment.OrderID {
				return "", checkout.ErrConflict
			}
			providerID = event.Payment.OrderID
		}
		if event.Refund != nil && event.Binding == nil {
			if event.Payment != nil && event.Refund.PaymentID != event.Payment.ID {
				return "", checkout.ErrConflict
			}
			rows, err := tx.Query(ctx, `SELECT DISTINCT o.provider_order_id FROM app.payment_observations p JOIN app.financial_operations evidence ON evidence.id=p.id AND evidence.state='confirmed' JOIN app.checkout_orders o ON o.id=p.order_id AND o.merchant_context=p.merchant_context JOIN app.financial_operations current ON current.id=o.change_operation_id AND current.state='confirmed' WHERE p.merchant_context=$1 AND p.payment_id=$2 AND o.provider_order_id IS NOT NULL
 UNION SELECT a.provider_order_id FROM app.assessment_orders a JOIN app.financial_operations f ON f.id=a.change_operation_id AND f.state='confirmed' WHERE a.merchant_context=$1 AND a.payment_id=$2 AND a.provider_order_id IS NOT NULL LIMIT 2`, merchant, event.Refund.PaymentID)
			if err != nil {
				return "", err
			}
			ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return "", err
			}
			if len(ids) == 0 {
				return "", checkout.ErrPending
			}
			if len(ids) != 1 || (providerID != "" && providerID != ids[0]) {
				return "", checkout.ErrConflict
			}
			providerID = ids[0]
		}
		if providerID == "" {
			return "", checkout.ErrPending
		}
		rows, err := tx.Query(ctx, "SELECT id::text FROM app.checkout_orders WHERE provider_order_id=$1 AND merchant_context=$2 UNION ALL SELECT id::text FROM app.assessment_orders WHERE provider_order_id=$1 AND merchant_context=$2 LIMIT 2", providerID, merchant)
		if err != nil {
			return "", err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return "", err
		}
		if len(ids) == 0 {
			return "", checkout.ErrPending
		}
		if len(ids) != 1 {
			return "", checkout.ErrConflict
		}
		return ids[0], nil
	})
}
func (s *PaymentStore) CompleteEvent(ctx context.Context, id string) error {
	return withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var raw []byte
		var merchant string
		var conflict bool
		if err := tx.QueryRow(ctx, "SELECT verified_event,merchant_context,conflict FROM app.payment_events WHERE id=$1 FOR UPDATE", id).Scan(&raw, &merchant, &conflict); err != nil {
			return err
		}
		var event payments.VerifiedWebhook
		if conflict || json.Unmarshal(raw, &event) != nil || !s.paymentEventBinding(merchant, event) {
			return checkout.ErrConflict
		}
		tag, err := tx.Exec(ctx, "UPDATE app.payment_events SET processed_at=clock_timestamp() WHERE id=$1 AND merchant_context=$2 AND NOT conflict", id, merchant)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return checkout.ErrConflict
		}
		return nil
	})
}

func (s *PaymentStore) EnqueueReconciliation(ctx context.Context) error {
	return withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `WITH due AS (SELECT id FROM app.checkout_orders WHERE dispatch_state IN ('unknown','associated') AND (reconcile_enqueued_at IS NULL OR reconcile_enqueued_at<clock_timestamp()-interval '5 minutes') ORDER BY reconcile_enqueued_at NULLS FIRST,id LIMIT 100 FOR UPDATE SKIP LOCKED), marked AS (UPDATE app.checkout_orders o SET reconcile_enqueued_at=clock_timestamp() FROM due WHERE o.id=due.id RETURNING o.id) SELECT app.enqueue_payment_job('payment_reconcile',id) FROM marked`)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `WITH due AS (SELECT id FROM app.assessment_orders WHERE dispatch_state IN ('unknown','associated') AND (reconcile_enqueued_at IS NULL OR reconcile_enqueued_at<clock_timestamp()-interval '5 minutes') ORDER BY reconcile_enqueued_at NULLS FIRST,id LIMIT 100 FOR UPDATE SKIP LOCKED), marked AS (UPDATE app.assessment_orders o SET reconcile_enqueued_at=clock_timestamp() FROM due WHERE o.id=due.id RETURNING o.id) SELECT app.enqueue_payment_job('payment_reconcile',id) FROM marked`); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `WITH due AS (SELECT id FROM app.payment_events WHERE processed_at IS NULL AND NOT conflict AND (reconcile_enqueued_at IS NULL OR reconcile_enqueued_at<clock_timestamp()-interval '5 minutes') ORDER BY reconcile_enqueued_at NULLS FIRST,id LIMIT 100 FOR UPDATE SKIP LOCKED), marked AS (UPDATE app.payment_events e SET reconcile_enqueued_at=clock_timestamp() FROM due WHERE e.id=due.id RETURNING e.id) SELECT app.enqueue_payment_job('payment_event',id) FROM marked`)
		return err
	})
}

var _ checkout.Repository = (*PaymentStore)(nil)
