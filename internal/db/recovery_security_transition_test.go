package db

import (
	"crypto/sha256"
	"encoding/json"
	"strings"
	"testing"
)

func TestSecurityEncodedBounds(t *testing.T) {
	const id = "21e021d4-c148-47fb-8f78-84c08198a7d5"
	hash := sha256.Sum256([]byte("original"))
	encode := func(n int) ([]byte, error) {
		return encodeSecurityIntent(id, "profile", id, "", 1, hash, json.RawMessage(`"`+strings.Repeat("x", n)+`"`))
	}
	empty, err := encode(0)
	if err != nil {
		t.Fatal(err)
	}
	n := (128 << 10) - len(empty)
	if raw, err := encode(n); err != nil || len(raw) != 128<<10 {
		t.Fatal("exact intent bound", len(raw), err)
	}
	if _, err := encode(n + 1); err == nil {
		t.Fatal("one over intent bound")
	}
	o := operation{Epoch: 1, Intent: []byte(`{"epoch":1}`)}
	result := func(n int) []byte { return []byte(`{"data":"` + strings.Repeat("x", n) + `"}`) }
	o.Result = result(0)
	n = (128 << 10) - len(securityReceipt(o))
	o.Result = result(n)
	if !boundedSecurityResult(o) || len(securityReceipt(o)) != 128<<10 {
		t.Fatal("exact applied bound")
	}
	o.Result = result(n + 1)
	if boundedSecurityResult(o) {
		t.Fatal("one over applied bound")
	}
}

func TestSecurityTransitionOriginalRows(t *testing.T) {
	makeProof := func(state string) (securityProof, operation) {
		o := operation{ID: "original", Kind: "profile", ActorID: "actor", Epoch: 1, State: state, Intent: []byte(`{"epoch":1}`), Hash: []byte("original")}
		if state != "prepared" {
			o.Result = []byte(`{}`)
		}
		return securityProof{verified: true, own: o.ID, history: securityHistory{Epoch: 1, Originals: []securityOriginal{o, {ID: "prior", State: "confirmed", Result: []byte(`{}`)}}}}, o
	}
	for _, state := range []string{"prepared", "applied", "confirmed"} {
		before, original := makeProof(state)
		after, _ := makeProof(state)
		if !securityTransition(before, after, original) {
			t.Fatal("unchanged", state)
		}
		if state == "prepared" {
			original.State, original.Result = "applied", []byte(`{}`)
		} else {
			original.State = "confirmed"
		}
		after.history.Originals[0] = original
		if !securityTransition(before, after, original) {
			t.Fatal("declared transition", state)
		}
	}
	for _, change := range []func(*securityProof){
		func(p *securityProof) { p.history.Originals[1].Result = []byte(`{ }`) },
		func(p *securityProof) { p.history.Originals[0].ActorID = "replacement" },
		func(p *securityProof) { p.history.Originals[0].Hash = []byte("replacement") },
		func(p *securityProof) { p.history.Originals = p.history.Originals[:1] },
		func(p *securityProof) { p.history.Epoch++ },
		func(p *securityProof) { p.verified = false },
		func(p *securityProof) { p.history.Originals = append(p.history.Originals, p.history.Originals[0]) },
	} {
		before, original := makeProof("prepared")
		after, _ := makeProof("prepared")
		change(&after)
		if securityTransition(before, after, original) {
			t.Fatal("substitution accepted")
		}
	}
}
