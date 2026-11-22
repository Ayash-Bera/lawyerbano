package jobs

import (
	"errors"
	"testing"
)

func TestAttachmentDeliveryContracts(t *testing.T) {
	const key = "e82a51ca-0aa6-48ad-80ba-d80b2a058635"
	for _, kind := range []string{"attachment_finalize", "attachment_scan"} {
		t.Run(kind, func(t *testing.T) {
			message, err := Decode(91, []byte(`{"kind":"`+kind+`","operation_key":"`+key+`"}`))
			if err != nil || message.ID != 91 || message.Kind != kind || message.OperationKey != key {
				t.Fatal("supported attachment delivery lost its binding", message, err)
			}
		})
	}
	for _, raw := range []string{
		`{"kind":"attachment_cleanup","operation_key":"` + key + `"}`,
		`{"kind":"attachment_finalize","operation_key":"` + key + `","generation":1}`,
		`{"kind":"attachment_scan","operation_key":"` + key + `","read_count":1}`,
		`{"kind":"attachment_scan","operation_key":"` + key + `"} {}`,
		`{"kind":"attachment_scan","operation_key":"` + key + `"} null`,
		`{"kind":"attachment_finalize","kind":"attachment_scan","operation_key":"` + key + `"}`,
		`{"Kind":"attachment_scan","operation_key":"` + key + `"}`,
		`{"kind":"attachment_scan","operation_key":"` + key + `","operation_key":"` + key + `"}`,
		`{"kind":"attachment_scan","operation_key":"00000000-0000-0000-0000-000000000000"}`,
	} {
		message, err := Decode(91, []byte(raw))
		if !errors.Is(err, ErrInvalidContract) || message.ID != 91 {
			t.Fatal("unsupported attachment contract admitted", raw, message, err)
		}
	}
}

func TestJobEnvelopeRejectsTrailingAndAmbiguousFields(t *testing.T) {
	for _, raw := range []string{
		`{"kind":"prune_rate_windows","operation_key":"local"} {}`,
		`{"kind":"prune_rate_windows","operation_key":"local"} null`,
		`{"kind":"prune_rate_windows","operation_key":"local","kind":"prune_rate_windows"}`,
		`{"Kind":"prune_rate_windows","operation_key":"local"}`,
	} {
		message, err := Decode(17, []byte(raw))
		if !errors.Is(err, ErrInvalidContract) || message.ID != 17 {
			t.Fatal("ambiguous job envelope admitted", raw, message, err)
		}
	}
}
