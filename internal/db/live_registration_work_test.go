package db

import (
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
)

func TestLiveRegistrationResultBoundary(t *testing.T) {
	now := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	w := live.RegistrationWork{Action: "create", Email: "learner@example.test"}
	for _, tc := range []struct {
		name   string
		work   live.RegistrationWork
		result live.RegistrationResult
		valid  bool
	}{
		{"pending", w, live.RegistrationResult{Outcome: "pending", RegistrantID: "reg-one", Email: w.Email, Status: "pending", ObservedAt: now}, true},
		{"approved", w, live.RegistrationResult{Outcome: "approved", RegistrantID: "reg-one", Email: w.Email, Status: "approved", ObservedAt: now}, true},
		{"create_denied", w, live.RegistrationResult{Outcome: "canceled", RegistrantID: "reg-one", Email: w.Email, Status: "denied", ObservedAt: now}, true},
		{"create_reconcile_denied", live.RegistrationWork{Action: "create", Email: w.Email, Reconciliation: true}, live.RegistrationResult{Outcome: "canceled", RegistrantID: "reg-one", Email: w.Email, Status: "denied", ObservedAt: now}, true},
		{"cancel_denied", live.RegistrationWork{Action: "cancel", Email: w.Email, RegistrantID: "reg-one"}, live.RegistrationResult{Outcome: "canceled", RegistrantID: "reg-one", Email: w.Email, Status: "denied", ObservedAt: now}, true},
		{"cancel_absent", live.RegistrationWork{Action: "cancel", Email: w.Email, RegistrantID: "reg-one"}, live.RegistrationResult{Outcome: "canceled", RegistrantID: "reg-one", Email: w.Email, Status: "absent", ObservedAt: now}, true},
		{"approve_denied", live.RegistrationWork{Action: "approve", Email: w.Email, RegistrantID: "reg-one"}, live.RegistrationResult{Outcome: "canceled", RegistrantID: "reg-one", Email: w.Email, Status: "denied", ObservedAt: now}, false},
		{"uncertain", w, live.RegistrationResult{Outcome: "unknown", ReasonCode: "provider_uncertain", ObservedAt: now}, true},
		{"held", w, live.RegistrationResult{Outcome: "held", ReasonCode: "binding_conflict", ObservedAt: now}, true},
		{"unknown_identity", w, live.RegistrationResult{Outcome: "unknown", ReasonCode: "provider_uncertain", RegistrantID: "reg-one", ObservedAt: now}, false},
		{"foreign_email", w, live.RegistrationResult{Outcome: "pending", RegistrantID: "reg-one", Email: "other@example.test", Status: "pending", ObservedAt: now}, false},
		{"opaque_byte_bound", w, live.RegistrationResult{Outcome: "pending", RegistrantID: strings.Repeat("界", 100), Email: w.Email, Status: "pending", ObservedAt: now}, false},
		{"future", w, live.RegistrationResult{Outcome: "unknown", ReasonCode: "provider_uncertain", ObservedAt: now.Add(time.Nanosecond)}, false},
		{"zero_clock", w, live.RegistrationResult{Outcome: "unknown", ReasonCode: "provider_uncertain"}, false},
		{"reason", w, live.RegistrationResult{Outcome: "unknown", ReasonCode: "private-provider-diagnostic", ObservedAt: now}, false},
		{"cancel_wrong_action", w, live.RegistrationResult{Outcome: "canceled", RegistrantID: "reg-one", Email: w.Email, Status: "absent", ObservedAt: now}, false},
		{"pending_approval", live.RegistrationWork{Action: "approve", Email: w.Email, RegistrantID: "reg-one"}, live.RegistrationResult{Outcome: "pending", RegistrantID: "reg-one", Email: w.Email, Status: "pending", ObservedAt: now}, false},
		{"changed_registrant", live.RegistrationWork{Action: "approve", Email: w.Email, RegistrantID: "reg-one"}, live.RegistrationResult{Outcome: "approved", RegistrantID: "reg-other", Email: w.Email, Status: "approved", ObservedAt: now}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateRegistrationResult(tc.work, tc.result, now); (err == nil) != tc.valid {
				t.Fatalf("result acceptance=%v: %v", err == nil, err)
			}
		})
	}
}
