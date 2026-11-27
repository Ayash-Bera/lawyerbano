package recovery

import (
	"context"
	"errors"
	"fmt"
)

type RestoreSourceReason string

const (
	RestoreSourceMissing      RestoreSourceReason = "original_inventory_missing"
	RestoreSourceBinding      RestoreSourceReason = "journal_binding_invalid"
	RestoreSourceUnsupported  RestoreSourceReason = "original_unsupported"
	RestoreSourceBounds       RestoreSourceReason = "source_bound_exceeded"
	RestoreSourceMembership   RestoreSourceReason = "inventory_membership_mismatch"
	RestoreSourceChanged      RestoreSourceReason = "inventory_changed"
	RestoreSourceJournal      RestoreSourceReason = "journal_verification_unavailable"
	RestoreSourceContext      RestoreSourceReason = "source_context_ended"
	RestoreSourceInvalid      RestoreSourceReason = "restore_request_invalid"
	RestoreSourceCheckpoint   RestoreSourceReason = "authenticated_checkpoint_missing"
	RestoreSourceRegistration RestoreSourceReason = "registered_schema_authority_missing"
	RestoreSourceLedger       RestoreSourceReason = "held_ledger_authority_missing"
)

type RestoreSourceRefusal struct {
	Ledger RestoreLedger
	Reason RestoreSourceReason
}

func (e *RestoreSourceRefusal) Error() string {
	return fmt.Sprintf("restore source refused: %s (%s)", e.Reason, e.Ledger)
}

func (*RestoreSourceRefusal) Unwrap() error { return ErrHeld }

// Source fixtures cannot establish checkpoint, registration or held ledger authority.
// This adapter deliberately has no successful proof path, including its zero value.
type SourceOnlyRestoreReadiness struct{}

var _ RestoreContractProofs = SourceOnlyRestoreReadiness{}
var _ RestoreRegistrationAuthority = SourceOnlyRestoreReadiness{}

func sourceRestoreRefusal(ctx context.Context, a RestoreAuthorization, ledger RestoreLedger, reason RestoreSourceReason) error {
	if ctx == nil || a.Contract.validate() != nil {
		return &RestoreSourceRefusal{Ledger: ledger, Reason: RestoreSourceInvalid}
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(&RestoreSourceRefusal{Ledger: ledger, Reason: RestoreSourceContext}, err)
	}
	return &RestoreSourceRefusal{Ledger: ledger, Reason: reason}
}

func (SourceOnlyRestoreReadiness) VerifyRestoreCheckpoint(ctx context.Context, a RestoreAuthorization) error {
	return sourceRestoreRefusal(ctx, a, "", RestoreSourceCheckpoint)
}

func (SourceOnlyRestoreReadiness) CheckRestoreRegistration(ctx context.Context, a RestoreAuthorization) error {
	return sourceRestoreRefusal(ctx, a, "", RestoreSourceRegistration)
}

func (SourceOnlyRestoreReadiness) VerifyRestoreLedger(ctx context.Context, a RestoreAuthorization, snapshot RestoreLedgerSnapshot) error {
	if ctx == nil || a.Contract.validate() != nil {
		return &RestoreSourceRefusal{Ledger: snapshot.Ledger, Reason: RestoreSourceInvalid}
	}
	for _, expected := range a.Contract.Ledgers {
		if snapshot == expected {
			return sourceRestoreRefusal(ctx, a, snapshot.Ledger, RestoreSourceLedger)
		}
	}
	return &RestoreSourceRefusal{Ledger: snapshot.Ledger, Reason: RestoreSourceInvalid}
}
