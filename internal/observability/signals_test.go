package observability

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestSignalEvidenceAndRouting(t *testing.T) {
	now := time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC)
	key := Key{QueueFailures, Main}
	rule := Rule{Key: key, Threshold: 2, MaxAge: time.Minute, Approved: true, ResponderRef: "operations-primary", EscalationRef: "operations-secondary", Runbook: Incident}
	for _, tc := range []struct {
		name                string
		samples             []Observation
		evidence, condition string
	}{
		{"missing", nil, "missing", "unknown"},
		{"zero", []Observation{{key, 0, now, true}}, "fresh", "below_threshold"},
		{"reached", []Observation{{key, 2, now, true}}, "fresh", "threshold_reached"},
		{"stale", []Observation{{key, 2, now.Add(-2 * time.Minute), true}}, "stale", "unknown"},
		{"incomplete", []Observation{{key, 0, now, false}}, "incomplete", "unknown"},
		{"future", []Observation{{key, 0, now.Add(time.Second), true}}, "invalid", "unknown"},
		{"negative", []Observation{{key, -1, now, true}}, "invalid", "unknown"},
		{"duplicate", []Observation{{key, 0, now, true}, {key, 2, now, true}}, "invalid", "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := Evaluate(now, tc.samples, []Rule{rule})
			if err != nil {
				t.Fatal(err)
			}
			r := s.Signals[1]
			if len(s.Signals) != MaxObservations || r.Evidence != tc.evidence || r.Condition != tc.condition || r.Routing != "configured" || !s.AdvisoryOnly || s.ExternalDelivery != "not_configured" {
				t.Fatalf("unexpected snapshot: %+v", s)
			}
			if r.Evidence == "invalid" && r.Value != nil {
				t.Fatal("invalid data exposed")
			}
		})
	}
	rule.Approved = false
	s, _ := Evaluate(now, []Observation{{key, 2, now, true}}, []Rule{rule})
	if s.Signals[1].Routing != "unconfigured" || s.Signals[1].Runbook != "" || s.Signals[1].Condition != "threshold_reached" {
		t.Fatal("unapproved routing altered evidence", s)
	}
	s, _ = Evaluate(now, []Observation{{key, 0, now, true}}, nil)
	if s.Signals[1].Evidence != "unconfigured" || s.Signals[1].Condition != "unknown" {
		t.Fatal("unconfigured rule reported clear")
	}
}

func TestStaleWorkerIsVisibleWithoutSuccessClaim(t *testing.T) {
	now := time.Now()
	key := Key{WorkerHeartbeat, Main}
	s, err := Evaluate(now, []Observation{{key, 1, now.Add(-10 * time.Minute), true}}, []Rule{{Key: key, Threshold: 30, MaxAge: time.Minute}})
	if err != nil || s.Signals[2].Evidence != "stale" || s.Signals[2].Condition != "threshold_reached" {
		t.Fatal(s, err)
	}
	if s.Signals[3].Evidence != "missing" {
		t.Fatal("main heartbeat hid missing scanner")
	}
}

func TestSignalBoundsAndRedaction(t *testing.T) {
	now := time.Now()
	bad := Observation{Key{Signal("https://source.invalid?token=secret"), Platform}, 1, now, true}
	if _, err := Evaluate(now, []Observation{bad}, nil); err == nil {
		t.Fatal("unbounded label accepted")
	}
	if _, err := Evaluate(now, make([]Observation, MaxObservations+1), nil); err == nil {
		t.Fatal("unbounded samples accepted")
	}
	key := Key{QueueAge, Main}
	rule := Rule{Key: key, Threshold: 10, MaxAge: time.Minute, Approved: true, ResponderRef: "person@example.invalid", EscalationRef: "raw-token", Runbook: Runbook("https://provider.invalid?secret=value")}
	s, err := Evaluate(now, nil, []Rule{rule})
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"example.invalid", "raw-token", "provider.invalid", "secret", "person"} {
		if strings.Contains(string(b), forbidden) {
			t.Fatal("configuration diagnostic leaked")
		}
	}
	if s.Signals[0].Routing != "unconfigured" {
		t.Fatal("invalid route configured")
	}
	if ValidateRules([]Rule{rule, rule}) == nil {
		t.Fatal("duplicate rule accepted")
	}
}
