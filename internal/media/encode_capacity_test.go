package media

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"
)

func TestEncodingCapacityRoundsUsageUpAndLimitDown(t *testing.T) {
	for _, tc := range []struct {
		limit, used         string
		wantLimit, wantUsed int64
	}{
		{"1", "0", 60000, 0}, {"1.00001", "0.00001", 60000, 1}, {"1.5", "1.49999", 90000, 90000},
	} {
		l, u, err := NormalizeEncodingMinutes(tc.limit, tc.used)
		if err != nil || l != tc.wantLimit || u != tc.wantUsed {
			t.Fatal("fractional duration undercounted")
		}
	}
	for _, bad := range []string{"", "-1", "NaN", "Infinity", "1e3", "1/2", ".5", "1.", "9223372036854775807"} {
		if _, _, err := NormalizeEncodingMinutes(bad, "0"); err == nil {
			t.Fatal("invalid duration accepted")
		}
	}
}

func TestEncodingCapacityPreservesOutstandingAndFailedGenerations(t *testing.T) {
	c := EncodingCapacity{Version: 1, Policy: EncodingCapacityPolicy, AccountID: "account", Environment: "test", ObservationSHA256: strings.Repeat("a", 64), StorageLimitMillis: 100, StorageUsedMillis: 30, EncodingLimitSlots: 3, EncodingUsedSlots: 1, ObservedAt: observed}
	reserved, required := EncodingReservation{40, 1}, EncodingReservation{30, 1}
	if CheckEncodingCapacity(c, "account", "test", reserved, required, observed) != nil {
		t.Fatal("exact capacity equality refused")
	}
	for _, r := range []EncodingReservation{{41, 1}, {40, 2}, {math.MaxInt64, 1}} {
		if !errors.Is(CheckEncodingCapacity(c, "account", "test", r, required, observed), ErrCapacity) {
			t.Fatal("capacity oversubscription accepted")
		}
	}
	if CheckEncodingCapacity(c, "other", "test", reserved, required, observed) == nil || CheckEncodingCapacity(c, "account", "test", reserved, required, observed.Add(31*time.Second)) == nil {
		t.Fatal("foreign or stale headroom accepted")
	}
	c.Policy = "storage_bytes"
	if CheckEncodingCapacity(c, "account", "test", reserved, required, observed) == nil {
		t.Fatal("byte proof reused as duration capacity")
	}
}
