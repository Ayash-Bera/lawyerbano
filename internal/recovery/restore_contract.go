package recovery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

type RestoreLedger string

const (
	RestoreSecurity    RestoreLedger = "security"
	RestoreFinance     RestoreLedger = "finance"
	RestoreLive        RestoreLedger = "live"
	RestoreCertificate RestoreLedger = "certificate"
)

type RestoreLedgerSnapshot struct {
	Ledger             RestoreLedger `json:"ledger"`
	Epoch              int64         `json:"epoch"`
	Revision           int64         `json:"revision"`
	Operations         int           `json:"operations"`
	Receipts           int           `json:"receipts"`
	ReservedOperations int           `json:"reserved_operations"`
	ReservedReceipts   int           `json:"reserved_receipts"`
	InventoryDigest    string        `json:"inventory_digest"`
}

type RestoreContract struct {
	Version      int                     `json:"version"`
	Binding      Binding                 `json:"binding"`
	OperationID  string                  `json:"operation_id"`
	Checkpoint   CheckpointRef           `json:"checkpoint"`
	Target       string                  `json:"target"`
	Hold         Head                    `json:"hold"`
	Phase        string                  `json:"phase"`
	SourceEpoch  int64                   `json:"source_epoch"`
	SchemaDigest string                  `json:"schema_digest"`
	Ledgers      []RestoreLedgerSnapshot `json:"ledgers"`
	Quarantine   []QuarantinedRecord     `json:"quarantine"`
}

type RestoreAuthorization struct {
	Control  VerifiedControl
	Contract RestoreContract
}

// Implementations must authenticate the checkpoint and independently enumerate every ledger receipt.
type RestoreContractProofs interface {
	VerifyRestoreCheckpoint(context.Context, RestoreAuthorization) error
	VerifyRestoreLedger(context.Context, RestoreAuthorization, RestoreLedgerSnapshot) error
}

// Registration authority covers the exact checkpoint, target and all four ledgers, including certificate.
type RestoreRegistrationAuthority interface {
	CheckRestoreRegistration(context.Context, RestoreAuthorization) error
}

func (r RestoreContract) validate() error {
	if r.Version != 1 || r.Binding.Validate() != nil || !validID(r.OperationID) || !r.Checkpoint.valid(false) ||
		!strings.HasPrefix(r.Target, "drill-") || !validID(strings.TrimPrefix(r.Target, "drill-")) ||
		r.Hold.Generation < 1 || r.Hold.Generation > MaxControlEvents || !validDigest(r.Hold.Digest) ||
		r.Phase != "restored_held" || r.SourceEpoch < 1 || !validDigest(r.SchemaDigest) || len(r.Ledgers) != 4 ||
		r.Quarantine == nil || len(r.Quarantine) > MaxRetentionObjects {
		return ErrHeld
	}
	for i, ledger := range []RestoreLedger{RestoreSecurity, RestoreFinance, RestoreLive, RestoreCertificate} {
		s := r.Ledgers[i]
		if s.Ledger != ledger || s.Epoch != r.SourceEpoch || s.Revision < 1 || !validDigest(s.InventoryDigest) ||
			s.Operations < 0 || s.Operations > MaxActiveOperations || s.Receipts != 2*s.Operations ||
			s.ReservedOperations < 0 || s.ReservedOperations > MaxActiveOperations-s.Operations ||
			s.ReservedReceipts != 2*s.ReservedOperations || s.Receipts+s.ReservedReceipts > MaxActiveReceipts {
			return ErrHeld
		}
	}
	previous := ""
	for _, q := range r.Quarantine {
		key := q.Source + "\x00" + q.Key
		if !journalName.MatchString(q.Source) || len(q.Key) < 1 || len(q.Key) > 256 || !utf8.ValidString(q.Key) ||
			strings.ContainsRune(q.Key, '\x00') || !validDigest(q.Digest) || key <= previous {
			return ErrHeld
		}
		switch q.Classification {
		case "restored_job", "restored_lease", "restored_grant", "unknown_effect", "uncovered_scope":
		default:
			return ErrHeld
		}
		previous = key
	}
	_, err := Canonical(r, MaxManifestBytes)
	return err
}

func cloneRestoreAuthorization(a RestoreAuthorization) RestoreAuthorization {
	a.Control.Event.Scopes = slices.Clone(a.Control.Event.Scopes)
	a.Contract.Ledgers = slices.Clone(a.Contract.Ledgers)
	a.Contract.Quarantine = slices.Clone(a.Contract.Quarantine)
	return a
}

func restoreContractCurrent(ctx context.Context, a RestoreAuthorization) error {
	if err := ctx.Err(); err != nil {
		return errors.Join(ErrHeld, err)
	}
	now := time.Now()
	e := a.Control.Event
	if now.Before(e.StartedAt) || !now.Before(e.Deadline) {
		return ErrHeld
	}
	return nil
}

// CheckRestoreContract is a read-only preflight. It grants no restore, activation or reservation release.
func CheckRestoreContract(parent context.Context, control *ControlVerifier, proofs RestoreContractProofs, registration RestoreRegistrationAuthority, request RestoreContract) error {
	if parent == nil || control == nil || proofs == nil || registration == nil || request.validate() != nil {
		return ErrHeld
	}
	a := cloneRestoreAuthorization(RestoreAuthorization{Contract: request})
	if err := parent.Err(); err != nil {
		return errors.Join(ErrHeld, err)
	}
	hold, err := control.Current(parent)
	if err != nil {
		return fmt.Errorf("read restore hold: %w", errors.Join(ErrHeld, err))
	}
	e := hold.Event
	if hold.Head != a.Contract.Hold || e.Binding != a.Contract.Binding || e.OperationID != a.Contract.OperationID ||
		e.Target != a.Contract.Target || e.Mode != Maintenance || e.CheckpointID != a.Contract.Checkpoint.ID ||
		e.CheckpointDigest != a.Contract.Checkpoint.Digest {
		return ErrHeld
	}
	a.Control = hold
	ctx, cancel := context.WithDeadline(parent, e.Deadline)
	defer cancel()
	check := func(label string, fn func() error) error {
		if err := restoreContractCurrent(ctx, a); err != nil {
			return err
		}
		if err := fn(); err != nil {
			return fmt.Errorf("%s: %w", label, errors.Join(ErrHeld, err))
		}
		return restoreContractCurrent(ctx, a)
	}
	authorize := func() error { return registration.CheckRestoreRegistration(ctx, cloneRestoreAuthorization(a)) }
	if err = check("check restore registration", authorize); err != nil {
		return err
	}
	if err = check("verify restore checkpoint", func() error {
		return proofs.VerifyRestoreCheckpoint(ctx, cloneRestoreAuthorization(a))
	}); err != nil {
		return err
	}
	for _, snapshot := range a.Contract.Ledgers {
		if err = check("verify restore ledger", func() error {
			return proofs.VerifyRestoreLedger(ctx, cloneRestoreAuthorization(a), snapshot)
		}); err != nil {
			return err
		}
	}
	if err = check("recheck restore registration", authorize); err != nil {
		return err
	}
	current, err := control.Current(ctx)
	if err != nil || current.Head != hold.Head {
		return fmt.Errorf("recheck restore hold: %w", errors.Join(ErrHeld, err))
	}
	return restoreContractCurrent(ctx, a)
}
