package media

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
)

func TestMediaWireKeepsReadinessAndVisibilitySeparate(t *testing.T) {
	raw, err := json.Marshal(Recording{State: Ready, Visible: false, Parts: []Part{}})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if json.Unmarshal(raw, &fields) != nil || fields["state"] != "ready" || fields["visible"] != false {
		t.Fatal("visibility collapsed into readiness")
	}
	for _, name := range []string{"duration_seconds", "available_at", "expires_at", "operation_id"} {
		value, present := fields[name]
		if !present || value != nil {
			t.Fatalf("missing explicit nullable %s", name)
		}
	}
	for _, forbidden := range []string{"uid", "source_key", "download_url", "token", "bucket", "provider_account_id"} {
		if _, exists := fields[forbidden]; exists {
			t.Fatal("private metadata in public recording")
		}
	}
}

func TestMediaPrivateCredentialsStayOutOfDiagnosticsAndMetadata(t *testing.T) {
	for _, value := range []any{PrivateSourceURL{URL: "synthetic-secret"}, SignedPlayback{Value: "synthetic-secret"}} {
		raw, err := json.Marshal(value)
		if err != nil || strings.Contains(string(raw), "synthetic-secret") || strings.Contains(fmt.Sprint(value), "synthetic-secret") {
			t.Fatal("private credential exposed")
		}
		if strings.Contains(fmt.Sprintf("%#v", value), "synthetic-secret") || strings.Contains(slog.AnyValue(value).Resolve().String(), "synthetic-secret") {
			t.Fatal("structured credential diagnostic exposed")
		}
	}
	grant := PlaybackGrant{PlayerURL: "synthetic-secret"}
	if strings.Contains(fmt.Sprint(grant), "synthetic-secret") {
		t.Fatal("grant diagnostic exposed credential")
	}
	raw, err := json.Marshal(grant)
	if err != nil || !strings.Contains(string(raw), "synthetic-secret") {
		t.Fatal("authorized grant wire lost player credential")
	}
}

func TestMediaErrorsPreserveRecoveryAndUnknownMutationContracts(t *testing.T) {
	if ErrValidation != checkout.ErrValidation || ErrConflict != checkout.ErrConflict || ErrRecovery != checkout.ErrRecovery || ErrPending != checkout.ErrPending {
		t.Fatal("shared critical error identity changed")
	}
	if !errors.Is(&ProviderError{OutcomeUnknown: true}, ErrProviderUncertain) || !errors.Is(&ProviderError{RetryableRead: true}, ErrUnavailable) {
		t.Fatal("provider error classification lost")
	}
	if strings.Contains((&ProviderError{Code: "sensitive-provider-code"}).Error(), "sensitive") {
		t.Fatal("provider detail in diagnostic")
	}
	providerErr := &ProviderError{Code: "synthetic-secret"}
	if strings.Contains(fmt.Sprintf("%#v", providerErr), "synthetic-secret") || strings.Contains(slog.AnyValue(providerErr).Resolve().String(), "synthetic-secret") {
		t.Fatal("structured provider diagnostic exposed detail")
	}
}

func TestTransferBatchWirePreservesLegacyShapes(t *testing.T) {
	for _, value := range []any{TransferWork{Step: TransferBegin}, TransferCheckpoint{Step: TransferBegin}} {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"Batch", "Parts", "PrefixSHA256"} {
			if _, present := fields[name]; present {
				t.Fatalf("legacy wire acquired %s", name)
			}
		}
	}
	w := transferBatchFixture(t, 33, 33, 33)
	cp := transferBatchCheckpoint(t, w, 33)
	for _, value := range []any{w, cp} {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		var restored any
		switch value.(type) {
		case Work:
			restored = new(Work)
		case TransferCheckpoint:
			restored = new(TransferCheckpoint)
		}
		if err := json.Unmarshal(raw, restored); err != nil {
			t.Fatal(err)
		}
		again, err := json.Marshal(restored)
		if err != nil || string(again) != string(raw) {
			t.Fatal("batch identity changed through private persistence codec")
		}
	}
}
