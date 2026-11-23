package jobs

import (
	"errors"
	"testing"
)

func TestCertificateJobClosedEnvelope(t *testing.T) {
	const task = "5120b388-c557-4b01-9889-fcc8b2b54814"
	for _, kind := range []string{"certificate_evaluate", "certificate_render"} {
		t.Run(kind, func(t *testing.T) {
			original := `{"kind":"` + kind + `","operation_key":"` + task + `"}`
			positive := func(raw string) {
				t.Helper()
				message, err := Decode(37, []byte(raw))
				if err != nil || message != (Message{ID: 37, Kind: kind, OperationKey: task}) {
					t.Fatal("original task envelope", message, err)
				}
			}
			positive(original)
			positive(`{"operation_key":"` + task + `","kind":"` + kind + `"}`)
			for name, raw := range map[string]string{
				"missing_task":    `{"kind":"` + kind + `"}`,
				"unknown_field":   `{"kind":"` + kind + `","operation_key":"` + task + `","issue_id":"` + task + `"}`,
				"delivery_field":  `{"kind":"` + kind + `","operation_key":"` + task + `","read_count":1}`,
				"duplicate_kind":  `{"kind":"` + kind + `","kind":"` + kind + `","operation_key":"` + task + `"}`,
				"duplicate_task":  `{"kind":"` + kind + `","operation_key":"` + task + `","operation_key":"` + task + `"}`,
				"trailing_object": original + `{}`,
				"trailing_value":  original + `true`,
				"array":           `[` + original + `]`,
				"null_task":       `{"kind":"` + kind + `","operation_key":null}`,
				"numeric_task":    `{"kind":"` + kind + `","operation_key":37}`,
				"nil_uuid":        `{"kind":"` + kind + `","operation_key":"00000000-0000-0000-0000-000000000000"}`,
				"uppercase_uuid":  `{"kind":"` + kind + `","operation_key":"5120B388-C557-4B01-9889-FCC8B2B54814"}`,
				"path":            `{"kind":"` + kind + `","operation_key":"certificates/v1/` + task + `"}`,
				"unknown_kind":    `{"kind":"` + kind + `_next","operation_key":"` + task + `"}`,
			} {
				t.Run(name, func(t *testing.T) {
					if _, err := Decode(37, []byte(raw)); !errors.Is(err, ErrInvalidContract) {
						t.Fatal("invalid envelope accepted", err)
					}
				})
			}
			positive(original)
		})
	}
}
