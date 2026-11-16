package live

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestProviderCredentialsAreExcludedFromEvidenceJSON(t *testing.T) {
	for _, value := range []any{
		MeetingSnapshot{Password: "private-meeting-password"},
		Registrant{Token: "private-registration-token"},
		StartCredential{Value: "private-start-credential"},
	} {
		body, err := json.Marshal(value)
		if err != nil || strings.Contains(string(body), "private-") {
			t.Fatalf("credential encoded: %v", err)
		}
	}
}

func TestProviderUnknownMutationIsDistinctFromReadFailure(t *testing.T) {
	if !errors.Is(&ProviderError{OutcomeUnknown: true}, ErrProviderUncertain) {
		t.Fatal("unknown mutation classification lost")
	}
	if !errors.Is(&ProviderError{RetryableRead: true}, ErrUnavailable) {
		t.Fatal("read failure classification lost")
	}
	if errors.Is(&ProviderError{RetryableRead: true}, ErrProviderUncertain) {
		t.Fatal("read failure invented a mutation")
	}
}
