package db

import (
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"testing"
	"time"
)

func TestFrozenScheduleChanges(t *testing.T) {
	start := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	close := start.Add(-time.Hour)
	end := start.Add(time.Hour)
	q := checkout.QuoteSnapshot{Quote: checkout.Quote{FirstClassAt: start, SalesCloseAt: close, ScheduleDisclosure: "Ten sessions"}, LastClassAt: &end}
	o := payments.OfferState{StartsAt: start, SalesCloseAt: close, HasHeldClasses: true}
	if scheduleChanged(q, o, "Ten sessions", &end, start.Add(time.Hour)) {
		t.Fatal("normal progress was a material change")
	}
	if !scheduleChanged(q, o, "Five sessions", &end, start.Add(time.Hour)) {
		t.Fatal("same dates hid changed schedule")
	}
	if !scheduleChanged(q, o, "Ten sessions", &end, start.Add(-time.Hour)) {
		t.Fatal("early class was not held for review")
	}
	changedEnd := end.Add(time.Hour)
	if !scheduleChanged(q, o, "Ten sessions", &changedEnd, start.Add(time.Hour)) {
		t.Fatal("changed final boundary ignored")
	}
}
