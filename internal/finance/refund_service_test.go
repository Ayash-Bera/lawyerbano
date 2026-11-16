package finance

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
)

type refundServiceFixture struct {
	payments.RefundProvider
	dispatch                      RefundDispatch
	consumed                      map[string]bool
	requests                      []payments.RefundRequest
	createErr, claimErr, finalErr error
	claimStatus                   string
	reads, records                int
}

func (f *refundServiceFixture) ClaimRefundDispatch(_ context.Context, _ identity.Session, _ string, key string, _ RevisionRequest) (Operation, error) {
	return Operation{OperationID: key, Status: f.claimStatus}, f.claimErr
}
func (f *refundServiceFixture) AuthorizeRefundDispatch(_ context.Context, _ identity.Session, _ string, key string) (RefundDispatch, error) {
	if f.consumed[key] {
		return RefundDispatch{}, ErrRefundState
	}
	f.consumed[key] = true
	d := f.dispatch
	d.ClaimToken = key
	return d, nil
}
func (f *refundServiceFixture) CreateRefund(_ context.Context, in payments.RefundRequest) (payments.RefundDetails, error) {
	f.requests = append(f.requests, in)
	return payments.RefundDetails{Refund: payments.ProviderRefund{ID: "rfnd_fixture", PaymentID: in.PaymentID, Total: in.Total, Status: "pending"}, MerchantContext: f.dispatch.MerchantContext, Receipt: in.Receipt}, f.createErr
}
func (f *refundServiceFixture) RecordRefundSubmission(context.Context, string, string, payments.RefundDetails) error {
	f.records++
	return nil
}
func (f *refundServiceFixture) FinanceOperation(_ context.Context, _ identity.Session, key string) (Operation, error) {
	return Operation{OperationID: key, Status: "confirmed"}, f.finalErr
}
func (f *refundServiceFixture) Reconcile(context.Context, string) error { f.reads++; return nil }
func refundExecutionFixture() *refundServiceFixture {
	id := uuid.NewString()
	request := payments.RefundRequest{PaymentID: "pay_fixture", IdempotencyKey: uuid.NewString(), Receipt: id, Total: payments.Money{AmountPaise: 5000, Currency: "INR"}}
	body, _ := payments.RefundPayload(request)
	return &refundServiceFixture{dispatch: RefundDispatch{RefundID: id, OrderID: uuid.NewString(), MerchantContext: "acc_local:test", Request: request, Payload: body, ExpiresAt: time.Now().Add(time.Minute)}, consumed: map[string]bool{}, claimStatus: "confirmed"}
}
func TestRefundExecutionRetainsKeyAcrossUnknownAndNewClaim(t *testing.T) {
	for _, code := range []int{0, 400, 409, 503} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			f := refundExecutionFixture()
			kind := payments.OutcomeUnknown
			if code == 400 {
				kind = payments.Rejected
			}
			f.createErr = &payments.ProviderError{Kind: kind, HTTPStatus: code}
			s := NewRefundService(f, f, f)
			key := uuid.NewString()
			for i := 0; i < 2; i++ {
				op, err := s.Execute(context.Background(), identity.Session{}, f.dispatch.RefundID, key, RevisionRequest{ExpectedRevision: 2})
				if !errors.Is(err, checkout.ErrPending) || op.OperationID != key {
					t.Fatal(op, err)
				}
			}
			if len(f.requests) != 1 || f.records != 0 || f.reads != 1 {
				t.Fatal("replay dispatched again", len(f.requests), f.records, f.reads)
			}
			_, err := s.Execute(context.Background(), identity.Session{}, f.dispatch.RefundID, uuid.NewString(), RevisionRequest{ExpectedRevision: 3})
			if !errors.Is(err, checkout.ErrPending) || len(f.requests) != 2 || f.requests[0] != f.requests[1] {
				t.Fatal("new claim changed provider operation", f.requests, err)
			}
			body, _ := payments.RefundPayload(f.requests[1])
			if !bytes.Equal(body, f.dispatch.Payload) {
				t.Fatal("payload changed")
			}
		})
	}
}
func TestRefundExecutionRequiresConfirmedClaimAndFinalAuthority(t *testing.T) {
	for _, scenario := range []string{"pending", "corrupt payload", "expired", "final stale", "success"} {
		t.Run(scenario, func(t *testing.T) {
			f := refundExecutionFixture()
			switch scenario {
			case "pending":
				f.claimStatus = "pending"
			case "corrupt payload":
				f.dispatch.Payload = []byte("{}")
			case "expired":
				f.dispatch.ExpiresAt = time.Now().Add(-time.Second)
			case "final stale":
				f.finalErr = identity.ErrSessionStale
			}
			op, err := NewRefundService(f, f, f).Execute(context.Background(), identity.Session{}, f.dispatch.RefundID, uuid.NewString(), RevisionRequest{ExpectedRevision: 2})
			if scenario == "success" {
				if err != nil || f.records != 1 || f.reads != 1 || len(f.requests) != 1 {
					t.Fatal(op, err)
				}
				return
			}
			if scenario == "final stale" {
				if !errors.Is(err, identity.ErrSessionStale) || op.OperationID != "" {
					t.Fatal("stale receipt exposed", op, err)
				}
				return
			}
			if len(f.requests) != 0 || f.records != 0 {
				t.Fatal("unconfirmed or changed dispatch", scenario)
			}
		})
	}
}
