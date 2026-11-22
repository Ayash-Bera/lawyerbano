package notifications

import (
	"testing"
	"time"
)

func TestIdentityRejectsUnknownSourcesAndPreservesRecipient(t *testing.T) {
	event := "11111111-1111-4111-8111-111111111111"
	recipient := "22222222-2222-4222-8222-222222222222"
	a, err := Identity(PurchaseEffect, event, recipient)
	if err != nil || a == "" {
		t.Fatal(a, err)
	}
	b, _ := Identity(PurchaseEffect, event, recipient)
	c, _ := Identity(AnnouncementPublication, event, recipient)
	d, _ := Identity(PurchaseEffect, event, "33333333-3333-4333-8333-333333333333")
	if a != b || a == c || a == d {
		t.Fatal("identity lost source or recipient")
	}
	for _, kind := range []SourceKind{"", "invoice", "feedback", "purchase"} {
		if _, err := Identity(kind, event, recipient); err == nil {
			t.Fatal("uncommitted source accepted", kind)
		}
	}
	if _, err := Identity(PurchaseEffect, "not-a-uuid", recipient); err == nil {
		t.Fatal("invalid event")
	}
}
func TestPromotionConsentAndRollingCap(t *testing.T) {
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	last := now.Add(-24 * time.Hour)
	tests := []struct {
		name     string
		category Category
		pref     Preferences
		epoch    int64
		last     *time.Time
		want     string
	}{
		{"operational default", Operational, Preferences{}, 2, nil, ""},
		{"default optout", Promotional, Preferences{ConsentEpoch: 2}, 2, nil, "opted_out"},
		{"restored consent", Promotional, Preferences{PromotionsInApp: true, ConsentEpoch: 1}, 2, nil, "consent_epoch"},
		{"fresh consent", Promotional, Preferences{PromotionsInApp: true, ConsentEpoch: 2}, 2, nil, ""},
		{"exact boundary", Promotional, Preferences{PromotionsInApp: true, ConsentEpoch: 2}, 2, &last, ""},
		{"inside window", Promotional, Preferences{PromotionsInApp: true, ConsentEpoch: 2}, 2, &now, "frequency_cap"},
		{"unknown", Category(""), Preferences{}, 2, nil, "unclassified"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := PromotionDecision(tt.category, tt.pref, tt.epoch, tt.last, now); got != tt.want {
				t.Fatalf("got %s want %s", got, tt.want)
			}
		})
	}
}
func TestQueryAndPreferenceValidation(t *testing.T) {
	for _, q := range []Query{{Limit: 0}, {Limit: 51}, {Limit: 20, After: "foreign-text"}} {
		if q.Validate() == nil {
			t.Fatal("invalid query accepted", q)
		}
	}
	if (Query{Limit: 20}).Validate() != nil {
		t.Fatal("default page rejected")
	}
	for _, c := range []PreferenceChange{{}, {Key: "11111111-1111-4111-8111-111111111111", ExpectedRevision: 0}, {Key: "11111111-1111-4111-8111-111111111111", ExpectedRevision: 1 << 53}} {
		if c.Validate() == nil {
			t.Fatal("invalid CAS accepted", c)
		}
	}
}
