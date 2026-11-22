package db

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
)

func TestPasswordFloorOriginalTime(t *testing.T) {
	floor := time.Date(2026, 11, 22, 10, 0, 0, 500000000, time.UTC)
	for _, test := range []struct {
		name, reset string
		want        bool
	}{
		{"before", "2026-11-22T10:00:00.499Z", false},
		{"equal", "2026-11-22T10:00:00.500Z", true},
		{"after", "2026-11-22T10:00:01Z", true},
		{"absent", "", false},
		{"unknown", "new-reset", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := passwordFloorAllows(test.reset, &floor); got != test.want {
				t.Fatal(got)
			}
		})
	}
	for _, test := range []struct {
		name   string
		issued time.Time
		want   bool
	}{
		{"zero", time.Time{}, false},
		{"before", floor.Add(-time.Second), false},
		{"same second", floor.Add(400 * time.Millisecond), false},
		{"next second", floor.Add(500 * time.Millisecond), true},
		{"future", time.Now().Add(time.Hour), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := passwordIssuedAfterFloor(test.issued, &floor); got != test.want {
				t.Fatal(got)
			}
		})
	}
	if passwordIssuedAfterFloor(time.Time{}, nil) {
		t.Fatal("missing original claim accepted")
	}
}

func TestRecoverySecurityProofInventory(t *testing.T) {
	intent := recovery.Evidence{OperationID: "original", Kind: "password_changed", Stage: "intent", Body: json.RawMessage(`{"epoch":1}`)}
	other := recovery.Evidence{OperationID: "prior", Kind: "security_snapshot", Stage: "applied", Body: json.RawMessage(`{"epoch":1,"result":{}}`)}
	p := securityProof{own: "original", history: securityHistory{Epoch: 1, Originals: []securityOriginal{{ID: "original", State: "prepared"}}, Records: []recovery.Evidence{other, intent}}}
	j := &reviewTestJournal{records: map[string]recovery.Evidence{"priorapplied": other}}
	if err := verifySecurityProof(context.Background(), j, p); err != nil {
		t.Fatal("original pending intent must remain resumable", err)
	}
	delete(j.records, "priorapplied")
	if verifySecurityProof(context.Background(), j, p) == nil {
		t.Fatal("missing unrelated evidence accepted")
	}
	j.records["priorapplied"] = other
	j.records["originalintent"] = intent
	if err := verifySecurityProof(context.Background(), j, p); err != nil {
		t.Fatal(err)
	}
	j.records["extra"] = other
	if verifySecurityProof(context.Background(), j, p) == nil {
		t.Fatal("unaccounted evidence accepted")
	}
	delete(j.records, "extra")
	delete(j.records, "originalintent")
	p.history.Originals[0].State = "confirmed"
	if verifySecurityProof(context.Background(), j, p) == nil {
		t.Fatal("missing confirmed original evidence accepted")
	}
	if checkSecurityProofCurrent(context.Background(), nil, securityProof{}) == nil {
		t.Fatal("zero proof accepted")
	}
}
