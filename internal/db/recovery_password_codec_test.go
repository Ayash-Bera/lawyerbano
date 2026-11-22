package db

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/passwordchange"
)

type passwordCapture struct{ command passwordchange.Command }

func (s *passwordCapture) ApplyPasswordChanged(_ context.Context, a passwordchange.Accepted) (passwordchange.Outcome, error) {
	s.command = a.Command()
	return passwordchange.Confirmed, nil
}

func TestPasswordResultOriginalEncoding(t *testing.T) {
	sink := &passwordCapture{}
	key := identity.Key{Issuer: "https://password.example/", Subject: "auth0|codec"}
	if code := passwordDelivery(t, sink, key, time.Now().Add(-time.Hour), time.Now()); code != 204 {
		t.Fatal(code)
	}
	c := sink.command
	request, _ := json.Marshal(c)
	hash := sha256.Sum256(append([]byte(passwordchange.Kind+"|||"), request...))
	intent, _ := json.Marshal(map[string]any{"operation_id": c.OperationID, "kind": c.Kind, "actor_id": "", "target_id": "", "epoch": 1, "request_sha256": hex.EncodeToString(hash[:]), "request": c})
	result, _ := json.Marshal(operationResult{PasswordFloor: &passwordFloorEvidence{Version: 1, Issuer: c.Issuer, Subject: c.Subject, SemanticSHA256: c.SemanticSHA256, ResetAt: c.ResetAt}})
	original := operation{ID: c.OperationID, Kind: c.Kind, Epoch: 1, Hash: hash[:], Intent: intent, Result: result, State: "confirmed"}
	if _, err := passwordResult(original); err != nil {
		t.Fatal("original encoding refused", err)
	}
	for _, test := range []struct {
		name   string
		mutate func(*operation)
	}{
		{"wrong kind", func(o *operation) { o.Kind = "security_snapshot" }},
		{"unknown state", func(o *operation) { o.State = "unknown" }},
		{"prepared result", func(o *operation) { o.State = "prepared" }},
		{"intent whitespace", func(o *operation) { o.Intent = append(append([]byte{}, o.Intent...), ' ') }},
		{"intent second value", func(o *operation) { o.Intent = append(append([]byte{}, o.Intent...), []byte(`{}`)...) }},
		{"intent duplicate", func(o *operation) {
			o.Intent = []byte(strings.Replace(string(o.Intent), `"epoch":1`, `"epoch":1,"epoch":1`, 1))
		}},
		{"result whitespace", func(o *operation) { o.Result = append(append([]byte{}, o.Result...), ' ') }},
		{"result second value", func(o *operation) { o.Result = append(append([]byte{}, o.Result...), []byte(`{}`)...) }},
		{"result duplicate", func(o *operation) {
			o.Result = []byte(strings.Replace(string(o.Result), `"version":1`, `"version":1,"version":1`, 1))
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			o := original
			test.mutate(&o)
			if _, err := passwordResult(o); err == nil {
				t.Fatal("substituted original encoding accepted")
			}
		})
	}
	original.State, original.Result = "prepared", nil
	if _, err := passwordResult(original); err != nil {
		t.Fatal("original prepared intent refused", err)
	}
}
