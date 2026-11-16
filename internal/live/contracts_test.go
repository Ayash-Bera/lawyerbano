package live

import (
	"encoding/json"
	"testing"
	"time"
)

func TestJoinWireKeepsSeparateCredentialAndPermitLifetimes(t *testing.T) {
	if PermitLifetime != time.Minute || SDKTokenLifetime != 30*time.Minute || StudentEarlyEntry != 15*time.Minute {
		t.Fatal("live timing contract changed")
	}
	data, err := json.Marshal(JoinCredentials{Role: "student"})
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(data, &wire); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"zak", "registrant_token"} {
		value, present := wire[name]
		if !present || value != nil {
			t.Fatalf("%s must be explicitly nullable", name)
		}
	}
}

func TestLiveOperationUnknownAssociationIsExplicit(t *testing.T) {
	data, err := json.Marshal(Operation{Status: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(data, &wire); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"resource_id", "resource_kind", "error_code"} {
		value, present := wire[name]
		if !present || value != nil {
			t.Fatalf("%s must be explicitly nullable", name)
		}
	}
}
