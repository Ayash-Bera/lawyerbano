package config

import (
	"strings"
	"testing"
	"time"
)

func TestOperationsConfigBounds(t *testing.T) {
	for _, tc := range []struct {
		name, capacity, timeout, interval string
		want                              Operations
	}{
		{"defaults", "", "", "", Operations{64, 2 * time.Second, 5 * time.Second}},
		{"minimum", "1", "1", "1000", Operations{1, time.Millisecond, time.Second}},
		{"maximum", "256", "5000", "60000", Operations{256, 5 * time.Second, time.Minute}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := values()
			m["OPERATIONS_RECORDER_CAPACITY"] = tc.capacity
			m["OPERATIONS_RECORDER_TIMEOUT_MS"] = tc.timeout
			m["OPERATIONS_QUEUE_SAMPLE_INTERVAL_MS"] = tc.interval
			reads := map[string]int{}
			got, err := Parse(func(key string) string { reads[key]++; return m[key] })
			if err != nil || got.Operations != tc.want {
				t.Fatalf("operations config: %+v, %v", got.Operations, err)
			}
			for key, count := range reads {
				if strings.HasPrefix(key, "OPERATIONS_") && count != 1 {
					t.Fatal("configuration reread", key, count)
				}
			}
		})
	}
	for key, rejected := range map[string][]string{
		"OPERATIONS_RECORDER_CAPACITY":        {"0", "257", "-1", "+1", " 1", "1.5", "private-value", "9999999999999999999999"},
		"OPERATIONS_RECORDER_TIMEOUT_MS":      {"0", "5001"},
		"OPERATIONS_QUEUE_SAMPLE_INTERVAL_MS": {"999", "60001"},
	} {
		for _, value := range rejected {
			m := values()
			m[key] = value
			if _, err := Parse(func(key string) string { return m[key] }); err == nil || strings.Contains(err.Error(), "private-value") {
				t.Fatal("invalid configuration accepted or disclosed", key)
			}
		}
	}
}
