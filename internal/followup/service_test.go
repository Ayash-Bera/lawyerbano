package followup

import (
	"context"
	"strings"
	"testing"
)

func TestClassificationPreservesCaptureAndUncertainty(t *testing.T) {
	for _, tc := range []struct {
		name     string
		evidence Evidence
		want     string
	}{
		{"no orders", Evidence{Verified: true}, "no_captured_purchase"},
		{"captured", Evidence{Verified: true, Captured: true}, "captured"},
		{"refunded capture", Evidence{Verified: true, Captured: true, Refunded: true}, "captured"},
		{"pending", Evidence{Verified: true, Pending: true}, "pending"},
		{"unknown", Evidence{Verified: true, Unknown: true}, "unknown"},
		{"held", Evidence{Verified: true, Review: true}, "review_required"},
		{"unverified absence", Evidence{}, "unknown"},
		{"unverified projection", Evidence{Captured: true}, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Classify(tc.evidence); got != tc.want {
				t.Fatalf("got %s want %s", got, tc.want)
			}
		})
	}
}

func TestQueryBoundsAndScope(t *testing.T) {
	good := Query{Scope: Scope{Kind: "platform"}, Limit: 25}
	if ValidateQuery(good) != nil {
		t.Fatal("valid query denied")
	}
	for _, mutate := range []func(*Query){func(q *Query) { q.Limit = 101 }, func(q *Query) { q.Q = strings.Repeat("x", 121) }, func(q *Query) { q.Scope = Scope{Kind: "batch", ID: "foreign"} }, func(q *Query) { q.State = "paid" }, func(q *Query) { q.After = "bad" }, func(q *Query) { q.Type = "payload" }, func(q *Query) { q.Severity = "secret" }} {
		q := good
		mutate(&q)
		if ValidateQuery(q) == nil {
			t.Fatalf("accepted invalid filter: %+v", q)
		}
	}
}

func TestContactCSVProtectsFormulasAndMinimizesFields(t *testing.T) {
	rows := []Contact{{SourceID: "callback:00000000-0000-4000-8000-000000000001", Name: "\ufeff =2+2", Phone: "+919999999999", Email: "＠evil@example.com", Purpose: "callback_request"}}
	data, err := ContactCSV(context.Background(), rows)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"'\ufeff =2+2", "'+919999999999", "'＠evil@example.com", "source_id,name,phone,email,contact_purpose"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("missing protected cell %q", want)
		}
	}
	if _, err = ContactCSV(context.Background(), make([]Contact, ExportMaxRows+1)); err == nil {
		t.Fatal("unbounded export")
	}
}
