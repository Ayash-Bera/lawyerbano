package payments

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestProviderErrorPreservesCauseWithoutExposingProviderPayload(t *testing.T) {
	cause := errors.Join(context.DeadlineExceeded, errors.New("private provider payload"))
	err := &ProviderError{Kind: OutcomeUnknown, HTTPStatus: 503, Code: "SERVER_ERROR", Cause: cause}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("provider boundary lost the cancellation cause")
	}
	if strings.Contains(err.Error(), "private provider payload") {
		t.Fatal("provider error exposed raw upstream content")
	}
	var typed *ProviderError
	if !errors.As(err, &typed) || typed.Kind != OutcomeUnknown || typed.HTTPStatus != 503 {
		t.Fatal("provider error lost its typed outcome")
	}
}
