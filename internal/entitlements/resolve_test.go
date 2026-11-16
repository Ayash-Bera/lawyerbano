package entitlements

import (
	"testing"
	"time"
)

func TestAccessExpiresAtCalendarBoundary(t *testing.T) {
	for _, tc := range []struct{ purchase, expiry string }{
		{"2024-02-29T12:34:56.123456789Z", "2029-02-28T12:34:56.123456789Z"},
		{"2026-11-16T05:00:00Z", "2031-11-16T05:00:00Z"},
		{"2024-03-01T01:00:00+05:30", "2029-02-28T19:30:00Z"},
	} {
		purchase, _ := time.Parse(time.RFC3339Nano, tc.purchase)
		got, err := AccessExpiresAt(purchase)
		if err != nil || got.Format(time.RFC3339Nano) != tc.expiry {
			t.Errorf("purchase %s: got %v, %v", tc.purchase, got, err)
		}
	}
	for _, invalid := range []time.Time{{}, time.Date(9998, 1, 1, 0, 0, 0, 0, time.UTC)} {
		if _, err := AccessExpiresAt(invalid); err == nil {
			t.Errorf("accepted invalid date %v", invalid)
		}
	}
}

func TestResolveCurrentEntitlement(t *testing.T) {
	purchase := time.Date(2024, 2, 29, 12, 0, 0, 0, time.UTC)
	expiry := time.Date(2029, 2, 28, 12, 0, 0, 0, time.UTC)
	base := Request{
		Now:        purchase.Add(time.Hour),
		Subject:    Subject{ID: "student", Active: true, SessionCurrent: true, ProfileComplete: true},
		Enrollment: Enrollment{StudentID: "student", BatchID: "batch", State: Active, PurchaseConfirmedAt: purchase},
		Resource:   Resource{BatchID: "batch", Published: true, Visible: true},
	}
	for _, tc := range []struct {
		name   string
		change func(*Request)
		want   bool
		reason Reason
	}{
		{"active including recorded partial keep", nil, true, Allowed},
		{"one ns before expiry", func(r *Request) { r.Now = expiry.Add(-time.Nanosecond) }, true, Allowed},
		{"exclusive expiry", func(r *Request) { r.Now = expiry }, false, AccessExpired},
		{"after expiry", func(r *Request) { r.Now = expiry.Add(time.Second) }, false, AccessExpired},
		{"full refund revoked", func(r *Request) { r.Enrollment.State = Revoked }, false, EnrollmentInactive},
		{"audited suspension", func(r *Request) { r.Enrollment.State = Suspended }, false, EnrollmentInactive},
		{"pending admission", func(r *Request) { r.Enrollment.State = PendingAdmission }, false, EnrollmentInactive},
		{"expired state", func(r *Request) { r.Enrollment.State = Expired }, false, EnrollmentInactive},
		{"unknown state", func(r *Request) { r.Enrollment.State = "unknown" }, false, EnrollmentInactive},
		{"other learner", func(r *Request) { r.Enrollment.StudentID = "other" }, false, OwnershipMismatch},
		{"other batch", func(r *Request) { r.Resource.BatchID = "other" }, false, BatchMismatch},
		{"hidden recording", func(r *Request) { r.Resource.Visible = false }, false, ResourceUnavailable},
		{"unpublished", func(r *Request) { r.Resource.Published = false }, false, ResourceUnavailable},
		{"disabled account", func(r *Request) { r.Subject.Active = false }, false, AccountUnavailable},
		{"stale session", func(r *Request) { r.Subject.SessionCurrent = false }, false, AccountUnavailable},
		{"incomplete profile", func(r *Request) { r.Subject.ProfileComplete = false }, false, AccountUnavailable},
		{"future purchase", func(r *Request) { r.Now = purchase.Add(-time.Second) }, false, InvalidPurchase},
		{"missing purchase", func(r *Request) { r.Enrollment.PurchaseConfirmedAt = time.Time{} }, false, InvalidPurchase},
		{"missing clock", func(r *Request) { r.Now = time.Time{} }, false, InvalidPurchase},
		{"missing batch", func(r *Request) { r.Resource.BatchID = "" }, false, BatchMismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := base
			if tc.change != nil {
				tc.change(&r)
			}
			got := Resolve(r)
			if got.Allowed != tc.want || got.Reason != tc.reason {
				t.Fatalf("got %+v, want allowed=%v reason=%s", got, tc.want, tc.reason)
			}
			if got.Allowed && !got.ExpiresAt.Equal(expiry) {
				t.Fatalf("expiry changed: %v", got.ExpiresAt)
			}
			if r.Enrollment.PurchaseConfirmedAt != base.Enrollment.PurchaseConfirmedAt && tc.name != "missing purchase" {
				t.Fatal("purchase mutated")
			}
		})
	}
}
