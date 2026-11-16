// Package entitlements resolves learning access from authoritative persisted state.
// Payment events must update that state through guarded, separately persisted transitions.
package entitlements

import (
	"errors"
	"time"
)

type State string

const (
	PendingAdmission State = "pending_admission"
	Active           State = "active"
	Suspended        State = "suspended"
	Revoked          State = "revoked"
	Expired          State = "expired"
)

type Subject struct {
	ID                                      string
	Active, SessionCurrent, ProfileComplete bool
}

type Enrollment struct {
	StudentID, BatchID  string
	State               State
	PurchaseConfirmedAt time.Time
}

// Publication refers to the requested learning resource, not whether sales are open.
type Resource struct {
	BatchID            string
	Published, Visible bool
}

type Request struct {
	Subject    Subject
	Enrollment Enrollment
	Resource   Resource
	Now        time.Time
}

type Reason string

const (
	Allowed             Reason = "allowed"
	AccountUnavailable  Reason = "account_unavailable"
	OwnershipMismatch   Reason = "ownership_mismatch"
	BatchMismatch       Reason = "batch_mismatch"
	EnrollmentInactive  Reason = "enrollment_inactive"
	ResourceUnavailable Reason = "resource_unavailable"
	InvalidPurchase     Reason = "invalid_purchase"
	AccessExpired       Reason = "access_expired"
)

type Decision struct {
	Allowed   bool
	Reason    Reason
	ExpiresAt time.Time
}

var ErrInvalidPurchase = errors.New("invalid purchase timestamp")

func AccessExpiresAt(purchase time.Time) (time.Time, error) {
	purchase = purchase.UTC()
	if purchase.IsZero() || purchase.Year() < 1 || purchase.Year() > 9994 {
		return time.Time{}, ErrInvalidPurchase
	}
	year, month, day := purchase.Date()
	year += 5
	lastDay := time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
	if day > lastDay {
		day = lastDay
	}
	return time.Date(year, month, day, purchase.Hour(), purchase.Minute(), purchase.Second(), purchase.Nanosecond(), time.UTC), nil
}

func Resolve(r Request) Decision {
	deny := func(reason Reason) Decision { return Decision{Reason: reason} }
	if r.Subject.ID == "" || !r.Subject.Active || !r.Subject.SessionCurrent || !r.Subject.ProfileComplete {
		return deny(AccountUnavailable)
	}
	if r.Enrollment.StudentID != r.Subject.ID {
		return deny(OwnershipMismatch)
	}
	if r.Resource.BatchID == "" || r.Enrollment.BatchID != r.Resource.BatchID {
		return deny(BatchMismatch)
	}
	if r.Enrollment.State != Active {
		return deny(EnrollmentInactive)
	}
	expiry, err := AccessExpiresAt(r.Enrollment.PurchaseConfirmedAt)
	if err != nil || r.Now.IsZero() || r.Now.Before(r.Enrollment.PurchaseConfirmedAt) {
		return deny(InvalidPurchase)
	}
	if !r.Resource.Published || !r.Resource.Visible {
		return deny(ResourceUnavailable)
	}
	if !r.Now.Before(expiry) {
		return Decision{Reason: AccessExpired, ExpiresAt: expiry}
	}
	return Decision{Allowed: true, Reason: Allowed, ExpiresAt: expiry}
}
