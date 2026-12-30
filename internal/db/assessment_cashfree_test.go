package db_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
)

var fixtureCashfreeBinding = payments.GatewayBinding{Provider: "cashfree", APIVersion: "2026-01-01", Environment: "sandbox", MerchantContext: "cashfree:fixture:sandbox:2026-01-01"}

type cashfreeFixtureRecord struct {
	request payments.CreateOrderRequest
	order   payments.ProviderOrder
	payment payments.ProviderPayment
	refunds []payments.ProviderRefund
	creates int
}
type cashfreeFixtureProvider struct {
	payments.Provider
	mu                      sync.Mutex
	orders                  map[string]*cashfreeFixtureRecord
	creates, reads          int
	lostCreate, unavailable bool
}

func newCashfreeFixtureProvider() *cashfreeFixtureProvider {
	return &cashfreeFixtureProvider{orders: map[string]*cashfreeFixtureRecord{}}
}
func (p *cashfreeFixtureProvider) CreateOrder(_ context.Context, request payments.CreateOrderRequest) (payments.ProviderOrder, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.creates++
	if existing := p.orders[request.Receipt]; existing != nil {
		existing.creates++
		return existing.order, nil
	}
	b := fixtureCashfreeBinding
	o := payments.ProviderOrder{ID: request.Receipt, Receipt: request.Receipt, MerchantContext: b.MerchantContext, Binding: &b, Total: request.Total, Status: "created", PaymentSessionID: "session_" + request.LocalOrderID}
	o.CheckoutIdentity = &payments.CheckoutIdentity{LocalOrderID: request.LocalOrderID, QuoteID: request.QuoteID, CustomerID: request.Customer.ID, CustomerPhone: request.Customer.Phone, ExpiresAt: request.ExpiresAt.Truncate(time.Second)}
	p.orders[o.ID] = &cashfreeFixtureRecord{request: request, order: o, creates: 1}
	if p.lostCreate {
		return payments.ProviderOrder{}, &payments.ProviderError{Kind: payments.OutcomeUnknown}
	}
	return o, nil
}
func (p *cashfreeFixtureProvider) FetchOrder(_ context.Context, id string) (payments.ProviderOrder, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reads++
	if p.unavailable {
		return payments.ProviderOrder{}, payments.ErrInvalidProviderResponse
	}
	if o := p.orders[id]; o != nil {
		return o.order, nil
	}
	return payments.ProviderOrder{}, payments.ErrInvalidProviderResponse
}
func (p *cashfreeFixtureProvider) FindOrdersByReceipt(ctx context.Context, q payments.ReceiptQuery) (payments.OrderPage, error) {
	o, e := p.FetchOrder(ctx, q.Receipt)
	if e != nil {
		return payments.OrderPage{}, e
	}
	return payments.OrderPage{Items: []payments.ProviderOrder{o}, Complete: true}, nil
}
func (p *cashfreeFixtureProvider) ListOrderPayments(_ context.Context, id string, _ payments.PageQuery) (payments.PaymentPage, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reads++
	if p.unavailable || p.orders[id] == nil {
		return payments.PaymentPage{}, payments.ErrInvalidProviderResponse
	}
	items := []payments.ProviderPayment{}
	if v := p.orders[id].payment; v.ID != "" {
		items = append(items, v)
	}
	return payments.PaymentPage{Items: items, Complete: true}, nil
}
func (p *cashfreeFixtureProvider) ListOrderPaymentStates(ctx context.Context, id string, page payments.PageQuery) (payments.PaymentPage, error) {
	return p.ListOrderPayments(ctx, id, page)
}
func (p *cashfreeFixtureProvider) ListOrderPaymentRefunds(_ context.Context, id, payment string, _ payments.PageQuery) (payments.RefundPage, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reads++
	if p.unavailable || p.orders[id] == nil || p.orders[id].payment.ID != payment {
		return payments.RefundPage{}, payments.ErrInvalidProviderResponse
	}
	return payments.RefundPage{Items: append([]payments.ProviderRefund{}, p.orders[id].refunds...), Complete: true}, nil
}
func (p *cashfreeFixtureProvider) setState(id, state string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	o := p.orders["a_"+strings.ReplaceAll(id, "-", "")]
	if o == nil {
		return assessments.ErrNotFound
	}
	b := fixtureCashfreeBinding
	switch state {
	case "pending", "cancel":
		o.payment = payments.ProviderPayment{}
	case "failed":
		o.payment = payments.ProviderPayment{ID: "payment_" + id, OrderID: o.order.ID, MerchantContext: b.MerchantContext, Binding: &b, Total: o.order.Total, Status: "failed"}
	case "success", "inconsistent":
		o.order.Status = "paid"
		if state == "inconsistent" {
			o.order.Status = "created"
		}
		o.payment = payments.ProviderPayment{ID: "payment_" + id, OrderID: o.order.ID, MerchantContext: b.MerchantContext, Binding: &b, Total: o.order.Total, Status: "captured", Captured: true}
	case "refund":
		if !o.payment.Captured {
			return assessments.ErrConflict
		}
		o.payment.AmountRefundedPaise = 100
		o.refunds = []payments.ProviderRefund{{ID: "refund_" + id, PaymentID: o.payment.ID, Binding: &b, Total: payments.Money{AmountPaise: 100, Currency: "INR"}, Status: "processed"}}
	default:
		return assessments.ErrValidation
	}
	return nil
}
func cashfreeFixtureStore(f assessmentFixture) assessmentFixture {
	b := fixtureCashfreeBinding
	f.store = db.NewPaymentStore(f.pool, f.accounts, f.journal, db.PaymentOptions{MerchantContext: "acc_test:test", KeyID: "rzp_test_local", MaximumPaise: 1000000, AssessmentGateway: &b, AssessmentEnabled: true, AssessmentMaximumPaise: 1000000, RequireAssessmentGateway: true, GatewayBindings: []payments.GatewayBinding{b}})
	f.api = db.NewAssessmentStore(f.store, false)
	return f
}
func cashfreeFixtureService(t *testing.T, f assessmentFixture, p *cashfreeFixtureProvider) *assessments.Service {
	t.Helper()
	r, e := payments.NewGatewayRegistry(payments.GatewayEntry{Binding: fixtureCashfreeBinding, Provider: p})
	if e != nil {
		t.Fatal(e)
	}
	return assessments.NewGatewayService(f.api, r)
}

func TestCashfreeAssessmentPaymentLifecycle(t *testing.T) {
	f := cashfreeFixtureStore(newAssessmentFixture(t))
	p := newCashfreeFixtureProvider()
	s := cashfreeFixtureService(t, f, p)
	id := uuid.NewString()
	in := assessments.CreateOrder{ChoiceID: f.choice.ID, AcceptTerms: true, CustomerPhone: "9876543210"}
	o, e := s.Create(f.ctx, f.session, id, in)
	if e != nil || o.Checkout == nil || o.Checkout.Provider != "cashfree" || o.Checkout.KeyID != "" || o.Checkout.PaymentSessionID == "" {
		t.Fatal("cashfree checkout", o, e)
	}
	w, e := f.api.Work(f.ctx, id)
	if e != nil || w.Customer == nil || w.Customer.ID != f.session.Account.ID || w.Customer.Phone != in.CustomerPhone || !payments.SameGateway(w.Binding, &fixtureCashfreeBinding) {
		t.Fatal("immutable customer mapping", e)
	}
	if _, e = s.Create(f.ctx, f.session, id, in); e != nil || p.creates != 1 {
		t.Fatal("duplicate create", e, p.creates)
	}
	in.CustomerPhone = "9999999999"
	if _, e = s.Create(f.ctx, f.session, id, in); e == nil {
		t.Fatal("changed request replay")
	}
	if _, e = s.Verify(f.ctx, f.session, id, checkout.Verification{OrderID: o.Checkout.ProviderOrderID, PaymentID: "browser-payment", Signature: "browser-success"}); !errors.Is(e, assessments.ErrValidation) {
		t.Fatal("browser result trusted", e)
	}
	for _, state := range []string{"pending", "failed", "cancel", "inconsistent"} {
		if e = p.setState(id, state); e != nil {
			t.Fatal(e)
		}
		if _, e = s.ReconcileAccount(f.ctx, f.session, id); e != nil {
			t.Fatal(state, e)
		}
		if a, e := f.api.Start(f.ctx, f.session, uuid.NewString(), assessments.Start{OfferID: f.offers[0].ID, Name: "Cashfree learner"}); !errors.Is(e, assessments.ErrAccess) || len(a.Questions) > 0 {
			t.Fatal("unconfirmed questions", state, e)
		}
	}
	other := f.actor(t, "student")
	reads := p.reads
	if _, e = s.ReconcileAccount(f.ctx, other, id); !errors.Is(e, assessments.ErrNotFound) || p.reads != reads {
		t.Fatal("foreign provider access", e)
	}
	if e = p.setState(id, "success"); e != nil {
		t.Fatal(e)
	}
	o, e = s.ReconcileAccount(f.ctx, f.session, id)
	if e != nil || o.Status != "paid" {
		t.Fatal("capture", o, e)
	}
	items, e := f.api.Entitlements(f.ctx, f.session)
	if e != nil || len(items) != 2 || items[0].Passed || items[1].Passed || items[0].State != "active" || items[1].State != "active" {
		t.Fatal("item access without automatic passes", items, e)
	}
	f.pass(t, f.offers[0].ID)
	c, e := f.api.Issue(f.ctx, f.session, f.offers[0].ID, uuid.NewString())
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.api.Issue(f.ctx, f.session, f.offers[1].ID, uuid.NewString()); !errors.Is(e, assessments.ErrConflict) {
		t.Fatal("unpassed second certificate", e)
	}
	if e = p.setState(id, "refund"); e != nil {
		t.Fatal(e)
	}
	if e = s.Reconcile(f.ctx, id); e != nil {
		t.Fatal(e)
	}
	items, e = f.api.Entitlements(f.ctx, f.session)
	if e != nil || items[0].State != "refunded" || items[1].State != "refunded" {
		t.Fatal("refund item revocation", items, e)
	}
	public, e := f.api.PublicCertificate(f.ctx, c.ID)
	if e != nil || public.Status != "revoked" || public.Name != "" {
		t.Fatal("public refund revocation", public, e)
	}
}

func TestCashfreeAssessmentCheckoutGates(t *testing.T) {
	f := newAssessmentFixture(t)
	p := newCashfreeFixtureProvider()
	for _, tc := range []struct {
		name    string
		binding *payments.GatewayBinding
		enabled bool
		maximum int64
		phone   string
		want    error
	}{
		{"missing gateway", nil, true, 1000000, "", checkout.ErrUnavailable},
		{"unreleased", &fixtureCashfreeBinding, false, 1000000, "", checkout.ErrUnavailable},
		{"provider maximum", &fixtureCashfreeBinding, true, 1, "", assessments.ErrValidation},
		{"invalid customer phone", &fixtureCashfreeBinding, true, 1000000, "+919876543210", assessments.ErrValidation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := db.NewPaymentStore(f.pool, f.accounts, f.journal, db.PaymentOptions{MerchantContext: "acc_test:test", MaximumPaise: 1000000, RequireAssessmentGateway: true, AssessmentGateway: tc.binding, AssessmentEnabled: tc.enabled, AssessmentMaximumPaise: tc.maximum})
			current := f
			current.api = db.NewAssessmentStore(store, false)
			id := uuid.NewString()
			_, err := cashfreeFixtureService(t, current, p).Create(f.ctx, f.session, id, assessments.CreateOrder{ChoiceID: f.choice.ID, AcceptTerms: true, CustomerPhone: tc.phone})
			if !errors.Is(err, tc.want) || p.creates != 0 {
				t.Fatal("checkout gate", err, p.creates)
			}
			var count int
			if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.assessment_orders WHERE id=$1", id).Scan(&count); err != nil || count != 0 {
				t.Fatal("denied checkout reserved an order", count, err)
			}
		})
	}
}

func TestCashfreeAssessmentRecoveryAndBinding(t *testing.T) {
	f := cashfreeFixtureStore(newAssessmentFixture(t))
	p := newCashfreeFixtureProvider()
	p.lostCreate = true
	p.unavailable = true
	s := cashfreeFixtureService(t, f, p)
	id := uuid.NewString()
	in := assessments.CreateOrder{ChoiceID: f.choice.ID, AcceptTerms: true}
	o, e := s.Create(f.ctx, f.session, id, in)
	if !errors.Is(e, checkout.ErrPaymentUnavailable) || o.ID != id || p.creates != 1 {
		t.Fatal("unknown outcome", o, e)
	}
	p.unavailable = false
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for n := 0; n < 2; n++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, e := s.Create(f.ctx, f.session, id, in); errs <- e }()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		if e != nil && !errors.Is(e, checkout.ErrRecovery) && !errors.Is(e, checkout.ErrPending) {
			t.Fatal("concurrent recovery", e)
		}
	}
	if recovered, e := s.Create(f.ctx, f.session, id, in); e != nil || recovered.Checkout == nil {
		t.Fatal("original retry after concurrent recovery", e)
	}
	if p.creates != 1 {
		t.Fatal("recovery recreated provider order", p.creates)
	}
	empty, _ := payments.NewGatewayRegistry()
	if e = assessments.NewGatewayService(f.api, empty).Reconcile(f.ctx, id); !errors.Is(e, payments.ErrProviderDisabled) {
		t.Fatal("missing original provider fallback", e)
	}
	for _, query := range []string{`UPDATE app.assessment_orders SET gateway='{}' WHERE id=$1`, `UPDATE app.assessment_orders SET payment_customer=jsonb_set(payment_customer,'{Phone}','"9999999999"') WHERE id=$1`, `UPDATE app.assessment_orders SET merchant_context='acc_test:test' WHERE id=$1`} {
		if _, e = f.owner.Exec(f.ctx, query, id); e == nil {
			t.Fatal("immutable payment terms changed")
		}
	}
	down, e := os.ReadFile("migrations/000054_assessment_gateways.down.sql")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.owner.Exec(f.ctx, string(down)); e == nil {
		t.Fatal("gateway history downgraded")
	}
}

func TestCashfreeAssessmentEvents(t *testing.T) {
	f := cashfreeFixtureStore(newAssessmentFixture(t))
	p := newCashfreeFixtureProvider()
	s := cashfreeFixtureService(t, f, p)
	id := uuid.NewString()
	o, e := s.Create(f.ctx, f.session, id, assessments.CreateOrder{ChoiceID: f.choice.ID, AcceptTerms: true})
	if e != nil {
		t.Fatal(e)
	}
	b := fixtureCashfreeBinding
	event := payments.VerifiedWebhook{AccountID: "fixture", Binding: &b, OrderID: o.Checkout.ProviderOrderID, EventID: "cf_fixture_refund", Type: "refund.processed", BodySHA256: sha256.Sum256([]byte("original signed fixture")), Refund: &payments.ProviderRefund{ID: "refund_fixture", PaymentID: "payment_" + id, Binding: &b, Total: payments.Money{AmountPaise: 100, Currency: "INR"}, Status: "processed"}}
	if _, e = f.store.Intake(f.ctx, "unsigned_other_key", event); !errors.Is(e, checkout.ErrValidation) {
		t.Fatal("unsigned event key", e)
	}
	if duplicate, e := f.store.Intake(f.ctx, event.EventID, event); e != nil || duplicate {
		t.Fatal("delayed refund intake", e)
	}
	if duplicate, e := f.store.Intake(f.ctx, event.EventID, event); e != nil || !duplicate {
		t.Fatal("duplicate event", e)
	}
	var key string
	if e = f.pool.QueryRow(f.ctx, "SELECT id FROM app.payment_events WHERE event_id=$1", event.EventID).Scan(&key); e != nil {
		t.Fatal(e)
	}
	if got, e := f.store.EventOrder(f.ctx, key); e != nil || got != id {
		t.Fatal("refund before payment observation routing", got, e)
	}
	if current, e := f.api.Order(f.ctx, f.session, id); e != nil || current.Status != "pending" {
		t.Fatal("webhook granted access", current, e)
	}
	other := b
	other.MerchantContext = "cashfree:other:sandbox:2026-01-01"
	event.Binding = &other
	if _, e = f.store.Intake(f.ctx, event.EventID, event); !errors.Is(e, checkout.ErrValidation) {
		t.Fatal("foreign merchant event", e)
	}
	event.Binding = &b
	event.BodySHA256 = sha256.Sum256([]byte("changed signed fixture"))
	if _, e = f.store.Intake(f.ctx, event.EventID, event); !errors.Is(e, checkout.ErrConflict) {
		t.Fatal("event collision", e)
	}
	if _, e = f.api.Work(f.ctx, id); e == nil {
		t.Fatal("collision did not hold financial authority")
	}
}

func TestCashfreeHistoricalMigration(t *testing.T) {
	f := newAssessmentFixture(t)
	o, _ := f.paid(t)
	var before []byte
	if e := f.pool.QueryRow(f.ctx, "SELECT result_body FROM app.financial_operations WHERE id=$1", o.ID).Scan(&before); e != nil {
		t.Fatal(e)
	}
	for _, path := range []string{"migrations/000054_assessment_gateways.down.sql", "migrations/000054_assessment_gateways.up.sql"} {
		body, e := os.ReadFile(path)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = f.owner.Exec(f.ctx, string(body)); e != nil {
			t.Fatal("legacy migration roundtrip", e)
		}
	}
	f = cashfreeFixtureStore(f)
	if got, e := f.api.Order(f.ctx, f.session, o.ID); e != nil || got.Status != "paid" {
		t.Fatal("legacy receipt compatibility", got, e)
	}
	var after []byte
	if e := f.pool.QueryRow(f.ctx, "SELECT result_body FROM app.financial_operations WHERE id=$1", o.ID).Scan(&after); e != nil || string(after) != string(before) {
		t.Fatal("historical bytes rewritten", e)
	}
	p := newCashfreeFixtureProvider()
	if e := cashfreeFixtureService(t, f, p).Reconcile(f.ctx, o.ID); !errors.Is(e, payments.ErrProviderDisabled) || p.reads != 0 {
		t.Fatal("historical order switched provider", e)
	}
}
