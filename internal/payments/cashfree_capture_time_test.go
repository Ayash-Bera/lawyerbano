package payments

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCashfreeCaptureCompletionEvidence(t *testing.T) {
	p := cashfreeFixture(t, nil)
	for _, tc := range []struct {
		name, completion, status string
		valid, present           bool
	}{
		{"missing", "", "SUCCESS", true, false},
		{"completed", "2026-12-30T09:02:00Z", "SUCCESS", true, true},
		{"before initiation", "2026-12-30T09:00:00Z", "SUCCESS", false, false},
		{"malformed", "invalid", "SUCCESS", false, false},
		{"failed terminal", "2026-12-30T09:02:00Z", "FAILED", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var raw map[string]any
			decoder := json.NewDecoder(strings.NewReader(strings.Replace(cfPayment, "SUCCESS", tc.status, 1)))
			decoder.UseNumber()
			if err := decoder.Decode(&raw); err != nil {
				t.Fatal(err)
			}
			if tc.completion != "" {
				raw["payment_completion_time"] = tc.completion
			}
			v, err := p.decodePayment(raw, cfOrderID, false)
			if (err == nil) != tc.valid || (err == nil && (v.CapturedAt != nil) != tc.present) {
				t.Fatal(v.CapturedAt, err)
			}
			if !tc.present && err == nil {
				encoded, _ := json.Marshal(v)
				if strings.Contains(string(encoded), "CapturedAt") {
					t.Fatal("absent evidence changed old receipt shape")
				}
			}
			if tc.present {
				webhook, e := p.decodePayment(raw, cfOrderID, true)
				if e != nil || webhook.CapturedAt != nil {
					t.Fatal("webhook established exact capture", e)
				}
			}
		})
	}
}
