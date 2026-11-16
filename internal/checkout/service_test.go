package checkout

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
)

type serviceRepository struct {
	Repository
	order             StoredOrder
	claimed, rejected bool
	claimError        error
	associations      int
	observations      []payments.VerifiedObservation
}

func (r *serviceRepository) Observe(_ context.Context, _ string, v payments.VerifiedObservation) error {
	r.observations = append(r.observations, v)
	return nil
}

func (r *serviceRepository) CheckHistory(context.Context) error { return nil }
func (r *serviceRepository) PrepareOrder(context.Context, identity.Session, string, CreateRequest) (StoredOrder, bool, error) {
	return r.order, true, nil
}
func (r *serviceRepository) Order(context.Context, identity.Session, string) (StoredOrder, error) {
	return r.order, nil
}
func (r *serviceRepository) LoadForReconciliation(context.Context, string) (StoredOrder, error) {
	return r.order, nil
}
func (r *serviceRepository) ClaimDispatch(context.Context, identity.Session, string) (bool, error) {
	if r.claimError != nil {
		return false, r.claimError
	}
	if r.claimed {
		return false, nil
	}
	r.claimed = true
	r.order.DispatchState = "unknown"
	return true, nil
}
func (r *serviceRepository) AuthorizeDispatch(context.Context, identity.Session, string) (StoredOrder, error) {
	return r.order, nil
}
func (r *serviceRepository) Associate(_ context.Context, _ string, o payments.ProviderOrder) error {
	r.associations++
	r.order.Order.ProviderOrderID = &o.ID
	r.order.State.Financial.ProviderOrderID = o.ID
	r.order.DispatchState = "associated"
	return nil
}
func (r *serviceRepository) RecordDispatchFailure(_ context.Context, _ string, definitive bool) error {
	r.rejected = definitive
	return nil
}

type serviceProvider struct {
	Provider
	createError  error
	creates      int
	pages        []payments.OrderPage
	queries      []int
	fetchPayment func() payments.ProviderPayment
	order        payments.ProviderOrder
}

func (p *serviceProvider) VerifyCheckout(string, string, string) error { return nil }
func (p *serviceProvider) FetchOrder(context.Context, string) (payments.ProviderOrder, error) {
	return p.order, nil
}
func (p *serviceProvider) FetchPayment(context.Context, string) (payments.ProviderPayment, error) {
	return p.fetchPayment(), nil
}
func (p *serviceProvider) ListPaymentRefunds(context.Context, string, payments.PageQuery) (payments.RefundPage, error) {
	return payments.RefundPage{Items: []payments.ProviderRefund{}, Complete: true}, nil
}

func TestCaptureTimingUsesValidatedResponseTime(t *testing.T) {
	r, p, order := dispatchFixture()
	r.order.Order.ProviderOrderID = &order.ID
	p.order = order
	cutoff := time.Now().UTC().Add(time.Minute)
	clock := cutoff.Add(-time.Second)
	p.fetchPayment = func() payments.ProviderPayment {
		clock = cutoff.Add(time.Second)
		return payments.ProviderPayment{ID: "pay_delayed", OrderID: order.ID, MerchantContext: order.MerchantContext, Total: order.Total, Status: "captured", Captured: true}
	}
	s := NewService(r, p)
	s.now = func() time.Time { return clock }
	_, err := s.Verify(context.Background(), identity.Session{}, "local", Verification{OrderID: order.ID, PaymentID: "pay_delayed", Signature: "test-only"})
	if err != nil || len(r.observations) != 1 {
		t.Fatal("observation missing", err)
	}
	if got := r.observations[0].CaptureTiming.CapturedBy; !got.Equal(cutoff.Add(time.Second)) {
		t.Fatal("request start used as capture bound", got)
	}
}

func (p *serviceProvider) CreateOrder(context.Context, payments.CreateOrderRequest) (payments.ProviderOrder, error) {
	p.creates++
	return payments.ProviderOrder{}, p.createError
}
func (p *serviceProvider) FindOrdersByReceipt(_ context.Context, q payments.ReceiptQuery) (payments.OrderPage, error) {
	p.queries = append(p.queries, q.Page.Skip)
	if len(p.pages) == 0 {
		return payments.OrderPage{}, errors.New("read unavailable")
	}
	v := p.pages[0]
	p.pages = p.pages[1:]
	return v, nil
}
func dispatchFixture() (*serviceRepository, *serviceProvider, payments.ProviderOrder) {
	q := Quote{ID: "quote", StudentID: "student", TotalPaise: 11800, Currency: "INR", ExpiresAt: time.Now().Add(time.Minute)}
	r := &serviceRepository{order: StoredOrder{Order: Order{ID: "local", Quote: q}, Snapshot: QuoteSnapshot{Quote: q, MerchantContext: "acc:test"}, Receipt: "original", DispatchState: "prepared"}}
	p := &serviceProvider{createError: &payments.ProviderError{Kind: payments.Rejected, HTTPStatus: 400, Code: "BAD_REQUEST_ERROR"}}
	o := payments.ProviderOrder{ID: "order_existing", Receipt: "original", MerchantContext: "acc:test", Total: payments.Money{AmountPaise: 11800, Currency: "INR"}, Status: "created"}
	return r, p, o
}
func TestDuplicateReceiptReconcilesOriginalWithoutReplacement(t *testing.T) {
	r, p, o := dispatchFixture()
	p.pages = []payments.OrderPage{{Items: []payments.ProviderOrder{o}, Complete: true}}
	s := NewService(r, p)
	got, err := s.Create(context.Background(), identity.Session{}, "local", CreateRequest{})
	if err != nil || got.ProviderOrderID == nil || *got.ProviderOrderID != o.ID || r.rejected || p.creates != 1 || r.associations != 1 {
		t.Fatalf("original order recovery: creates=%d rejected=%v associations=%d error=%v", p.creates, r.rejected, r.associations, err)
	}
	_, err = s.Create(context.Background(), identity.Session{}, "local", CreateRequest{})
	if err != nil || p.creates != 1 {
		t.Fatal("existing order was dispatched again", p.creates, err)
	}
}
func TestReceiptSearchRequiresCompleteUniqueExactAssociation(t *testing.T) {
	for _, name := range []string{"zero", "later duplicate", "conflicting amount", "incomplete", "broken cursor"} {
		t.Run(name, func(t *testing.T) {
			r, p, o := dispatchFixture()
			switch name {
			case "zero":
				p.pages = []payments.OrderPage{{Complete: true}}
			case "later duplicate":
				p.pages = []payments.OrderPage{{Items: []payments.ProviderOrder{o}, HasMore: true, NextSkip: 1}, {Items: []payments.ProviderOrder{o}, Complete: true}}
			case "conflicting amount":
				o.Total.AmountPaise++
				p.pages = []payments.OrderPage{{Items: []payments.ProviderOrder{o}, Complete: true}}
			case "incomplete":
				p.pages = []payments.OrderPage{{Items: []payments.ProviderOrder{o}, HasMore: true, NextSkip: 1}}
			case "broken cursor":
				p.pages = []payments.OrderPage{{Items: []payments.ProviderOrder{o}, HasMore: true, NextSkip: 0}}
			}
			s := NewService(r, p)
			_, err := s.Create(context.Background(), identity.Session{}, "local", CreateRequest{})
			if !errors.Is(err, ErrPending) || r.rejected || r.associations != 0 || p.creates != 1 {
				t.Fatal("ambiguous association released", err, r.rejected, r.associations, p.creates)
			}
			_, _ = s.Create(context.Background(), identity.Session{}, "local", CreateRequest{})
			if p.creates != 1 {
				t.Fatal("unknown operation dispatched again")
			}
		})
	}
}
func TestClaimReceiptFailurePreventsProviderDispatch(t *testing.T) {
	r, p, _ := dispatchFixture()
	r.claimError = ErrPending
	_, err := NewService(r, p).Create(context.Background(), identity.Session{}, "local", CreateRequest{})
	if !errors.Is(err, ErrPending) || p.creates != 0 {
		t.Fatal("dispatched before receipt", err, p.creates)
	}
}
