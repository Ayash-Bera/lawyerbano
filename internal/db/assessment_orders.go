package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type assessmentOrderCreated struct {
	ID, AccountID, AttemptID, Merchant, Receipt string
	Choice                                      assessments.Choice
	CreatedAt, ExpiresAt                        time.Time
	Epoch                                       int64
	Gateway                                     *payments.GatewayBinding `json:",omitempty"`
	Customer                                    *payments.Customer       `json:",omitempty"`
}
type assessmentOrderState struct {
	OrderID                                      string
	Revision                                     int64
	Status, Dispatch, ProviderOrderID, PaymentID string
	RefundedPaise                                int64
	Observation                                  *payments.VerifiedObservation `json:",omitempty"`
	PaymentSessionID                             string                        `json:",omitempty"`
}
type assessmentStoredOrder struct {
	Created    assessmentOrderCreated
	State      assessmentOrderState
	View       assessments.Order
	CapturedBy time.Time
	CapturedAt time.Time
	Ambiguous  bool
	WasPaid    bool
}

func (s *AssessmentStore) orderAt(ctx context.Context, tx pgx.Tx, id string) (assessmentStoredOrder, error) {
	var v assessmentStoredOrder
	var snapshot, gateway, customer []byte
	var change string
	c, st := &v.Created, &v.State
	err := tx.QueryRow(ctx, `SELECT id,account_id,coalesce(attempt_id::text,''),merchant_context,receipt,snapshot,created_at,expires_at,coalesce(provider_order_id,''),dispatch_state,status,coalesce(payment_id,''),refunded_paise,revision,change_operation_id,gateway,payment_customer,coalesce(payment_session_id,'') FROM app.assessment_orders WHERE id=$1 FOR UPDATE`, id).Scan(&c.ID, &c.AccountID, &c.AttemptID, &c.Merchant, &c.Receipt, &snapshot, &c.CreatedAt, &c.ExpiresAt, &st.ProviderOrderID, &st.Dispatch, &st.Status, &st.PaymentID, &st.RefundedPaise, &st.Revision, &change, &gateway, &customer, &st.PaymentSessionID)
	if err != nil {
		return v, assessmentMissing(err)
	}
	st.OrderID = id
	if json.Unmarshal(snapshot, &c.Choice) != nil || c.Choice.Validate() != nil {
		return v, checkout.ErrRecovery
	}
	if len(gateway) > 0 {
		if json.Unmarshal(gateway, &c.Gateway) != nil || c.Gateway == nil || c.Gateway.Validate() != nil || c.Gateway.Provider != "cashfree" || c.Gateway.MerchantContext != c.Merchant || json.Unmarshal(customer, &c.Customer) != nil || c.Customer == nil || c.Customer.ID != c.AccountID || !payments.ValidCustomerPhone(c.Customer.Phone) {
			return v, checkout.ErrRecovery
		}
	} else if len(customer) > 0 || st.PaymentSessionID != "" {
		return v, checkout.ErrRecovery
	}
	if err = tx.QueryRow(ctx, "SELECT epoch FROM app.financial_operations WHERE id=$1", id).Scan(&c.Epoch); err != nil {
		return v, err
	}
	if err = assessmentReceipt(ctx, tx, id, "assessment_order", *c); err != nil {
		return v, err
	}
	var epoch int64
	if err = tx.QueryRow(ctx, "SELECT epoch FROM app.recovery_barrier WHERE singleton").Scan(&epoch); err != nil || epoch != c.Epoch {
		return v, checkout.ErrRecovery
	}
	own, _ := ctx.Value(assessmentOperationContext{}).(string)
	rows, err := tx.Query(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE order_id=$1 AND NOT (id::text=$2 AND state='prepared') AND kind IN ('assessment_dispatch','assessment_associate','assessment_observe','assessment_revoke','assessment_unsent') ORDER BY id", id, own)
	if err != nil {
		return v, err
	}
	ops, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (financialOperation, error) { return scanFinancial(row) })
	if err != nil {
		return v, err
	}
	expected := assessmentOrderState{OrderID: id, Revision: 1, Status: "pending", Dispatch: "prepared"}
	latest := id
	for _, op := range ops {
		if validateCertificateReadFinancialOriginal(op) != nil {
			return v, checkout.ErrRecovery
		}
		var result financialResult
		if json.Unmarshal(op.Result, &result) != nil {
			return v, checkout.ErrRecovery
		}
		if result.Error != "" {
			continue
		}
		var state assessmentOrderState
		if json.Unmarshal(result.Data, &state) != nil || state.OrderID != id || state.Revision < 2 {
			return v, checkout.ErrRecovery
		}
		v.WasPaid = v.WasPaid || state.Status == "paid"
		if observed := state.Observation; observed != nil && observed.Payment.Captured && (observed.Payment.Status == "captured" || observed.Payment.Status == "refunded") {
			if st.PaymentID != "" && observed.Payment.ID != st.PaymentID {
				v.Ambiguous = true
			}
			timing := observed.CaptureTiming
			if observed.Payment.ID == st.PaymentID && observed.Payment.CapturedAt != nil {
				at := *observed.Payment.CapturedAt
				if at.IsZero() || at.Before(observed.Payment.CreatedAt) || (!v.CapturedAt.IsZero() && !v.CapturedAt.Equal(at)) {
					return v, checkout.ErrRecovery
				}
				v.CapturedAt = at
			}
			if observed.Payment.ID == st.PaymentID && timing.Kind == payments.ServerObserved && timing.Reference != "" && !timing.CapturedBy.IsZero() && (v.CapturedBy.IsZero() || timing.CapturedBy.Before(v.CapturedBy)) {
				v.CapturedBy = timing.CapturedBy
			}
		}
		if state.Revision > expected.Revision {
			expected = state
			latest = op.ID
		} else if state.Revision == expected.Revision {
			return v, checkout.ErrRecovery
		}
	}
	failed := expected.Observation != nil && expected.Observation.Payment.Status == "failed"
	expected.Observation = nil
	if !sameRecoveryHistory(expected, *st) || change != latest {
		return v, checkout.ErrRecovery
	}
	rows, err = tx.Query(ctx, "SELECT offer_id::text,title,amount_paise FROM app.assessment_order_items WHERE order_id=$1 ORDER BY offer_id", id)
	if err != nil {
		return v, err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (assessments.Item, error) {
		var i assessments.Item
		e := row.Scan(&i.OfferID, &i.Title, &i.AmountPaise)
		return i, e
	})
	if err != nil {
		return v, err
	}
	if len(items) != len(c.Choice.Items) {
		return v, checkout.ErrRecovery
	}
	for _, i := range items {
		found := false
		for _, want := range c.Choice.Items {
			if i == want {
				found = true
			}
		}
		if !found {
			return v, checkout.ErrRecovery
		}
	}
	v.View = assessments.Order{ID: id, Choice: c.Choice, Status: st.Status, CreatedAt: c.CreatedAt, ExpiresAt: c.ExpiresAt}
	if err = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&v.View.ServerNow); err != nil {
		return v, err
	}
	v.View.PaymentState = st.Status
	switch {
	case st.Status == "revoked" && st.RefundedPaise > 0:
		v.View.PaymentState = "refunded"
	case st.Status == "pending" && !v.View.ServerNow.Before(c.ExpiresAt):
		v.View.PaymentState = "expired"
	case st.Status == "pending" && failed:
		v.View.PaymentState = "failed"
	case st.Status == "pending" && st.Dispatch == "unknown" && st.ProviderOrderID == "":
		v.View.PaymentState = "processing"
	}
	if st.Status == "pending" && st.ProviderOrderID != "" && v.View.ServerNow.Before(c.ExpiresAt) {
		v.View.Checkout = &checkout.CheckoutParameters{KeyID: s.payments.options.KeyID, ProviderOrderID: st.ProviderOrderID, AmountPaise: c.Choice.TotalPaise, Currency: c.Choice.Currency, ExpiresAt: c.ExpiresAt}
		if c.Gateway != nil {
			if st.PaymentSessionID == "" {
				v.View.Checkout = nil
			} else {
				v.View.Checkout.KeyID = ""
				v.View.Checkout.Provider = c.Gateway.Provider
				v.View.Checkout.APIVersion = c.Gateway.APIVersion
				v.View.Checkout.Environment = c.Gateway.Environment
				v.View.Checkout.PaymentSessionID = st.PaymentSessionID
			}
		}
	}
	refund, e := s.refundAt(ctx, tx, id)
	if e != nil {
		return v, e
	}
	if refund != nil && v.View.Status == "paid" {
		switch refund.State {
		case "approved", "pending", "failed":
			v.View.Status = "held"
			v.View.PaymentState = "held"
		case "processed":
			v.View.Status = "revoked"
			v.View.PaymentState = "refunded"
		}
	}
	return v, nil
}
func (s *AssessmentStore) Prepare(ctx context.Context, session identity.Session, key string, in assessments.CreateOrder) (out assessments.Order, err error) {
	if !canonicalID(key) || in.Validate() != nil {
		return out, assessments.ErrValidation
	}
	if in.AttemptID != "" {
		return s.replayLegacyOrder(ctx, session, key, in)
	}
	data, err := s.change(ctx, session, key, "assessment_order", key, in, false, func(ctx context.Context, tx pgx.Tx) (any, error) {
		if e := s.payments.student(ctx, tx, session, true); e != nil {
			return nil, e
		}
		var existing string
		e := tx.QueryRow(ctx, "SELECT id::text FROM app.assessment_orders WHERE account_id=$1 AND choice_id=$2 ORDER BY created_at,id LIMIT 1", session.Account.ID, in.ChoiceID).Scan(&existing)
		if e == nil {
			prior, e := s.orderAt(ctx, tx, existing)
			return prior.Created, e
		}
		if !errors.Is(e, pgx.ErrNoRows) {
			return nil, e
		}
		if s.payments.options.RequireAssessmentGateway && s.payments.options.AssessmentGateway == nil {
			return nil, checkout.ErrUnavailable
		}
		c, e := s.choiceAt(ctx, tx, in.ChoiceID, true)
		if e != nil {
			return nil, e
		}
		maximum := s.payments.options.MaximumPaise
		if s.payments.options.AssessmentGateway != nil {
			maximum = s.payments.options.AssessmentMaximumPaise
		}
		if c.TotalPaise > maximum {
			return nil, assessments.ErrValidation
		}
		for _, i := range c.Items {
			offer, e := s.offerAt(ctx, tx, i.OfferID, true)
			if e != nil {
				return nil, e
			}
			usage, e := s.attemptUsageAt(ctx, tx, session.Account.ID, offer.SubjectID)
			if e != nil {
				return nil, e
			}
			if usage.Count >= offer.MaxAttempts {
				return nil, assessments.ErrLimit
			}
			var exists bool
			if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.assessment_order_items i JOIN app.assessment_orders o ON o.id=i.order_id WHERE o.account_id=$1 AND i.offer_id=$2)`, session.Account.ID, i.OfferID).Scan(&exists); e != nil {
				return nil, e
			}
			if exists {
				return nil, checkout.ErrPurchaseExists
			}
		}
		created := assessmentOrderCreated{ID: key, AccountID: session.Account.ID, Merchant: s.payments.options.MerchantContext, Receipt: "a_" + strings.ReplaceAll(key, "-", ""), Choice: c}
		var gateway, customer any
		if binding := s.payments.options.AssessmentGateway; binding != nil {
			if !s.payments.options.AssessmentEnabled || binding.Provider != "cashfree" || binding.Validate() != nil {
				return nil, checkout.ErrUnavailable
			}
			a, e := s.payments.accounts.currentActor(ctx, tx, session, false)
			if e != nil {
				return nil, e
			}
			phone := in.CustomerPhone
			if phone == "" {
				phone = strings.TrimPrefix(a.Phone, "+91")
			}
			if !payments.ValidCustomerPhone(phone) {
				return nil, assessments.ErrValidation
			}
			copy := *binding
			created.Gateway, created.Merchant = &copy, binding.MerchantContext
			created.Customer = &payments.Customer{ID: a.ID, Name: a.Name, Email: a.Email, Phone: phone}
			gateway, customer = assessmentText(created.Gateway), assessmentText(created.Customer)
		}
		if e = tx.QueryRow(ctx, "SELECT clock_timestamp(),epoch FROM app.recovery_barrier WHERE singleton").Scan(&created.CreatedAt, &created.Epoch); e != nil {
			return nil, e
		}
		created.ExpiresAt = created.CreatedAt.Add(20 * time.Minute)
		_, e = tx.Exec(ctx, `INSERT INTO app.assessment_orders(id,account_id,choice_id,snapshot,merchant_context,receipt,created_at,expires_at,change_operation_id,gateway,payment_customer) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$1,$9,$10)`, key, session.Account.ID, c.ID, assessmentText(c), created.Merchant, created.Receipt, created.CreatedAt, created.ExpiresAt, gateway, customer)
		if e != nil {
			return nil, e
		}
		for _, i := range c.Items {
			if _, e = tx.Exec(ctx, "INSERT INTO app.assessment_order_items(order_id,offer_id,title,amount_paise) VALUES($1,$2,$3,$4)", key, i.OfferID, i.Title, i.AmountPaise); e != nil {
				return nil, e
			}
		}
		return created, nil
	})
	if err != nil {
		return out, err
	}
	var created assessmentOrderCreated
	if json.Unmarshal(data, &created) != nil || !canonicalID(created.ID) {
		return out, checkout.ErrRecovery
	}
	return s.Order(ctx, session, created.ID)
}

func (s *AssessmentStore) replayLegacyOrder(ctx context.Context, session identity.Session, key string, in assessments.CreateOrder) (out assessments.Order, err error) {
	err = s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if e := s.actor(ctx, tx, session, false); e != nil {
			return e
		}
		v, e := s.orderAt(ctx, tx, key)
		if e != nil {
			return e
		}
		if v.Created.AccountID != session.Account.ID {
			return assessments.ErrNotFound
		}
		if v.Created.AttemptID != in.AttemptID || v.Created.Choice.ID != in.ChoiceID {
			return assessments.ErrConflict
		}
		op, e := scanFinancial(tx.QueryRow(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE id=$1", key))
		if e != nil {
			return e
		}
		var intent struct{ Request json.RawMessage }
		if op.ActorID != session.Account.ID || op.OrderID != key || validateCertificateReadFinancialOriginal(op) != nil || json.Unmarshal(op.Intent, &intent) != nil {
			return checkout.ErrRecovery
		}
		// Preserve the original v1 bytes and hash without reserving any new operation.
		if !bytes.Equal(intent.Request, assessmentJSON(in)) {
			return assessments.ErrConflict
		}
		out = v.View
		return nil
	})
	return
}
func (s *AssessmentStore) Orders(ctx context.Context, session identity.Session) (out []assessments.Order, err error) {
	out = []assessments.Order{}
	err = s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if e := s.actor(ctx, tx, session, false); e != nil {
			return e
		}
		rows, e := tx.Query(ctx, "SELECT id::text FROM app.assessment_orders WHERE account_id=$1 ORDER BY created_at DESC,id LIMIT 100", session.Account.ID)
		if e != nil {
			return e
		}
		ids, e := pgx.CollectRows(rows, pgx.RowTo[string])
		if e != nil {
			return e
		}
		for _, id := range ids {
			v, e := s.orderAt(ctx, tx, id)
			if e != nil {
				return e
			}
			out = append(out, v.View)
		}
		return nil
	})
	return
}
func (s *AssessmentStore) Order(ctx context.Context, session identity.Session, id string) (out assessments.Order, err error) {
	if !canonicalID(id) {
		return out, assessments.ErrValidation
	}
	err = s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if e := s.actor(ctx, tx, session, false); e != nil {
			return e
		}
		v, e := s.orderAt(ctx, tx, id)
		if e != nil {
			return e
		}
		if v.Created.AccountID != session.Account.ID {
			return assessments.ErrNotFound
		}
		out = v.View
		return nil
	})
	return
}
func assessmentWork(v assessmentStoredOrder) assessments.PaymentWork {
	return assessments.PaymentWork{Order: v.View, AccountID: v.Created.AccountID, Receipt: v.Created.Receipt, Merchant: v.Created.Merchant, ProviderOrderID: v.State.ProviderOrderID, Dispatch: v.State.Dispatch, Epoch: v.Created.Epoch, Binding: v.Created.Gateway, Customer: v.Created.Customer}
}
func (s *AssessmentStore) Work(ctx context.Context, id string) (out assessments.PaymentWork, err error) {
	if !canonicalID(id) {
		return out, assessments.ErrValidation
	}
	err = s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		v, e := s.orderAt(ctx, tx, id)
		if e != nil {
			return e
		}
		out = assessmentWork(v)
		return nil
	})
	return
}
func assessmentWriteState(ctx context.Context, tx pgx.Tx, key string, state assessmentOrderState) error {
	_, err := tx.Exec(ctx, `UPDATE app.assessment_orders SET status=$2,dispatch_state=$3,provider_order_id=nullif($4,''),payment_id=nullif($5,''),refunded_paise=$6,revision=$7,change_operation_id=$8,payment_session_id=nullif($9,'') WHERE id=$1`, state.OrderID, state.Status, state.Dispatch, state.ProviderOrderID, state.PaymentID, state.RefundedPaise, state.Revision, key, state.PaymentSessionID)
	return err
}
func (s *AssessmentStore) Claim(ctx context.Context, session identity.Session, id string) (work assessments.PaymentWork, claimed bool, err error) {
	if _, err = s.Order(ctx, session, id); err != nil {
		return
	}
	key := uuid.NewString()
	// Each contender owns a distinct journal operation. A replay cannot claim twice.
	_, err = s.change(ctx, session, key, "assessment_dispatch", id, struct{ ID string }{id}, false, func(ctx context.Context, tx pgx.Tx) (any, error) {
		if e := s.payments.student(ctx, tx, session, true); e != nil {
			return nil, e
		}
		v, e := s.orderAt(ctx, tx, id)
		if e != nil {
			return nil, e
		}
		if v.Created.AccountID != session.Account.ID {
			return nil, assessments.ErrNotFound
		}
		if _, e = s.choiceAt(ctx, tx, v.Created.Choice.ID, true); e != nil {
			return nil, e
		}
		if v.State.Status != "pending" || v.State.Dispatch != "prepared" || !v.View.ServerNow.Before(v.Created.ExpiresAt) {
			return nil, assessments.ErrConflict
		}
		v.State.Dispatch = "unknown"
		v.State.Revision++
		claimed = true
		return v.State, assessmentWriteState(ctx, tx, key, v.State)
	})
	if errors.Is(err, assessments.ErrConflict) {
		err = nil
		claimed = false
	}
	if err != nil {
		claimed = false
		return
	}
	work, err = s.Work(ctx, id)
	return
}
func (s *AssessmentStore) paymentChange(ctx context.Context, id, kind string, body any, apply func(context.Context, pgx.Tx, assessmentStoredOrder) (assessmentOrderState, error)) error {
	work, err := s.Work(ctx, id)
	if err != nil {
		return err
	}
	key := uuid.NewString()
	_, err = s.payments.critical(ctx, key, kind, work.AccountID, id, body, nil, func(ctx context.Context, tx pgx.Tx) (any, error) {
		ctx = context.WithValue(ctx, assessmentOperationContext{}, key)
		v, e := s.orderAt(ctx, tx, id)
		if e != nil {
			return nil, e
		}
		state, e := apply(ctx, tx, v)
		if e != nil {
			return nil, e
		}
		state.Revision = v.State.Revision + 1
		return state, assessmentWriteState(ctx, tx, key, state)
	})
	return err
}
func (s *AssessmentStore) Associate(ctx context.Context, id string, p payments.ProviderOrder) error {
	return s.paymentChange(ctx, id, "assessment_associate", p, func(_ context.Context, _ pgx.Tx, v assessmentStoredOrder) (assessmentOrderState, error) {
		st := v.State
		if st.Dispatch == "prepared" || !assessments.Matches(assessmentWork(v), p) || (st.ProviderOrderID != "" && st.ProviderOrderID != p.ID) {
			return st, assessments.ErrConflict
		}
		st.ProviderOrderID = p.ID
		if v.Created.Gateway != nil {
			if (p.Status == "created" && p.PaymentSessionID == "") || len(p.PaymentSessionID) > 4096 {
				return st, assessments.ErrConflict
			}
			st.PaymentSessionID = p.PaymentSessionID
		}
		st.Dispatch = "associated"
		return st, nil
	})
}
func (s *AssessmentStore) Observe(ctx context.Context, id string, observation payments.VerifiedObservation) error {
	return s.paymentChange(ctx, id, "assessment_observe", observation, func(_ context.Context, _ pgx.Tx, v assessmentStoredOrder) (assessmentOrderState, error) {
		st := v.State
		w := assessmentWork(v)
		p := observation.Payment
		if !assessments.Matches(w, observation.Order) || !payments.SameGateway(w.Binding, p.Binding) || observation.Order.ID != st.ProviderOrderID || p.OrderID != st.ProviderOrderID || p.ID == "" || p.MerchantContext != w.Merchant || p.Total.AmountPaise != w.Order.Choice.TotalPaise || p.Total.Currency != w.Order.Choice.Currency {
			return st, assessments.ErrConflict
		}
		if timing := observation.CaptureTiming; timing.Kind != payments.ServerObserved || timing.Reference == "" || timing.CapturedBy.IsZero() || timing.CapturedBy.After(v.View.ServerNow) {
			observation.CaptureTiming = payments.CaptureEvidence{}
		}
		if w.Binding != nil && observation.Order.Status != "paid" {
			observation.CaptureTiming = payments.CaptureEvidence{}
		}
		st.Observation = &observation
		if st.Status == "revoked" {
			if p.Captured && (p.Status == "captured" || p.Status == "refunded") && p.ID == st.PaymentID && observation.RefundsComplete {
				var sum int64
				seen := map[string]bool{}
				for _, r := range observation.Refunds {
					if !payments.SameGateway(w.Binding, r.Binding) || r.ID == "" || seen[r.ID] || r.PaymentID != p.ID || r.Total.Currency != p.Total.Currency || r.Total.AmountPaise <= 0 || r.Total.AmountPaise > p.Total.AmountPaise-sum {
						return st, assessments.ErrConflict
					}
					seen[r.ID] = true
					if r.Status == "processed" {
						sum += r.Total.AmountPaise
					}
				}
				if sum != observation.ProcessedRefundPaise || sum != p.AmountRefundedPaise {
					return st, assessments.ErrConflict
				}
				if sum < st.RefundedPaise {
					return st, nil
				}
				st.RefundedPaise = sum
			}
			return st, nil
		}
		if !p.Captured || (p.Status != "captured" && p.Status != "refunded") {
			return st, nil
		}
		if st.PaymentID != "" && st.PaymentID != p.ID {
			st.Status = "held"
			return st, nil
		}
		st.PaymentID = p.ID
		if !observation.RefundsComplete {
			st.Status = "held"
			return st, nil
		}
		sum := int64(0)
		seen := map[string]bool{}
		for _, r := range observation.Refunds {
			if !payments.SameGateway(w.Binding, r.Binding) || r.ID == "" || seen[r.ID] || r.PaymentID != p.ID || r.Total.Currency != p.Total.Currency || r.Total.AmountPaise <= 0 || r.Total.AmountPaise > p.Total.AmountPaise-sum {
				return st, assessments.ErrConflict
			}
			seen[r.ID] = true
			if r.Status == "processed" {
				sum += r.Total.AmountPaise
			}
		}
		if sum != observation.ProcessedRefundPaise || sum != p.AmountRefundedPaise || sum < st.RefundedPaise {
			st.Status = "held"
			return st, nil
		}
		st.RefundedPaise = sum
		if sum > 0 || p.Status == "refunded" {
			st.Status = "revoked"
			return st, nil
		}
		if w.Binding != nil && observation.Order.Status != "paid" {
			st.Status = "held"
			return st, nil
		}
		if v.Ambiguous {
			st.Status = "held"
			return st, nil
		}
		if st.Status == "paid" {
			return st, nil
		}
		capture := v.CapturedBy
		if timing := observation.CaptureTiming; timing.Kind == payments.ServerObserved && timing.Reference != "" && !timing.CapturedBy.IsZero() && !timing.CapturedBy.After(v.View.ServerNow) && (capture.IsZero() || timing.CapturedBy.Before(capture)) {
			capture = timing.CapturedBy
		}
		if capture.IsZero() || capture.After(v.View.ServerNow) || !capture.Before(v.Created.ExpiresAt) {
			st.Status = "held"
			return st, nil
		}
		st.Status = "paid"
		return st, nil
	})
}
