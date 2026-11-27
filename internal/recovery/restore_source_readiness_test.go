package recovery

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func TestRestoreSourceReadinessCannotAuthorize(t *testing.T) {
	v, _, request, proofs, _, _ := restoreContractFixture(t)
	ctx := context.Background()
	if err := CheckRestoreContract(ctx, v, proofs, proofs, request); err != nil {
		t.Fatal("positive contract fixture", err)
	}
	adapter := SourceOnlyRestoreReadiness{}
	for _, tc := range []struct {
		name         string
		proofs       RestoreContractProofs
		registration RestoreRegistrationAuthority
		reason       RestoreSourceReason
	}{
		{"registration", proofs, adapter, RestoreSourceRegistration},
		{"checkpoint", adapter, proofs, RestoreSourceCheckpoint},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proofs.calls = nil
			err := CheckRestoreContract(ctx, v, tc.proofs, tc.registration, request)
			var refusal *RestoreSourceRefusal
			if !errors.Is(err, ErrHeld) || !errors.As(err, &refusal) || refusal.Reason != tc.reason {
				t.Fatal("source fixture granted authority", err)
			}
			if tc.name == "registration" && len(proofs.calls) != 0 {
				t.Fatal("proof entered without registration")
			}
			if tc.name == "checkpoint" && !reflect.DeepEqual(proofs.calls, []string{"registration"}) {
				t.Fatal("ledger entered without checkpoint")
			}
		})
	}
	a := RestoreAuthorization{Contract: request}
	for _, ledger := range request.Ledgers {
		err := adapter.VerifyRestoreLedger(ctx, a, ledger)
		var refusal *RestoreSourceRefusal
		if !errors.Is(err, ErrHeld) || !errors.As(err, &refusal) || refusal.Reason != RestoreSourceLedger || refusal.Ledger != ledger.Ledger {
			t.Fatal("source fixture became held ledger proof", err)
		}
	}
	proofs.calls = nil
	if err := CheckRestoreContract(ctx, v, proofs, proofs, request); err != nil {
		t.Fatal("restored independent fixture ports", err)
	}
}

func TestRestoreSourceReadinessInvalidAndCancelled(t *testing.T) {
	_, _, request, _, _, _ := restoreContractFixture(t)
	adapter := SourceOnlyRestoreReadiness{}
	a := RestoreAuthorization{Contract: request}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := adapter.VerifyRestoreCheckpoint(ctx, a)
	var refusal *RestoreSourceRefusal
	if !errors.As(err, &refusal) || refusal.Reason != RestoreSourceContext || !errors.Is(err, context.Canceled) || !errors.Is(err, ErrHeld) {
		t.Fatal("cancelled readiness", err)
	}
	changed := request.Ledgers[0]
	changed.Revision++
	for _, err := range []error{
		adapter.VerifyRestoreLedger(context.Background(), a, changed),
		adapter.CheckRestoreRegistration(context.Background(), RestoreAuthorization{}),
		adapter.VerifyRestoreCheckpoint(nil, a),
	} {
		if !errors.As(err, &refusal) || refusal.Reason != RestoreSourceInvalid || !errors.Is(err, ErrHeld) {
			t.Fatal("invalid readiness", err)
		}
	}
}
