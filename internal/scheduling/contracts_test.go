package scheduling

import (
	"encoding/json"
	"testing"
)

func TestClassWirePreservesUnknownEvidenceAndClosedActions(t *testing.T) {
	data, err := json.Marshal(Class{State: ReconciliationPending, Blockers: []string{"provider_outcome_unknown"}})
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(data, &wire); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"actual_started_at", "actual_ended_at", "substitute_id", "replaces_id", "replacement_id", "recording_evidence_at", "last_operation_id"} {
		value, present := wire[name]
		if !present || value != nil {
			t.Fatalf("%s must be explicitly nullable", name)
		}
	}
	for name, value := range wire["allowed_actions"].(map[string]any) {
		if value != false {
			t.Fatalf("%s unexpectedly enabled", name)
		}
	}
	capacity := wire["capacity"].(map[string]any)
	if capacity["purchased"] != nil || capacity["entitled_students"] != nil {
		t.Fatal("unknown capacity became zero")
	}
}
