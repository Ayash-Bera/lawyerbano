package db

import (
	"crypto/sha256"
	"encoding/json"
	"strings"
	"testing"
)

func TestRecoveryFinancialEncodedBounds(t *testing.T) {
	const id = "a85d9161-56ac-48e4-9928-9092d31dcf9a"
	digest := sha256.Sum256([]byte("original"))
	encode := func(n int) ([]byte, error) {
		return encodeFinancialIntent(id, "report_result", id, "", 1, digest, json.RawMessage(`"`+strings.Repeat("x", n)+`"`))
	}
	empty, err := encode(0)
	if err != nil {
		t.Fatal(err)
	}
	n := (128 << 10) - len(empty)
	if exact, err := encode(n); err != nil || len(exact) != 128<<10 {
		t.Fatal("exact intent bound", len(exact), err)
	}
	if _, err := encode(n + 1); err == nil {
		t.Fatal("oversize encoded intent accepted")
	}
	o := financialOperation{Epoch: 1, Intent: []byte(`{"epoch":1}`)}
	result := func(n int) []byte { return []byte(`{"data":"` + strings.Repeat("x", n) + `"}`) }
	o.Result = result(0)
	n = (128 << 10) - len(financeReceipt(o))
	o.Result = result(n)
	if len(financeReceipt(o)) != 128<<10 || !boundedFinancialResult(o, o.Result) {
		t.Fatal("exact applied receipt bound refused")
	}
	if boundedFinancialResult(o, result(n+1)) {
		t.Fatal("oversize applied receipt accepted")
	}
}

func TestRecoveryFinancialProofTransitions(t *testing.T) {
	makeProof := func(state string) (reviewProof, financialOperation) {
		o := financialOperation{ID: "own", Kind: "order_create", ActorID: "actor", State: state, Epoch: 1, Intent: []byte(`{"epoch":1}`), Hash: []byte("original")}
		if state != "prepared" {
			o.Result = []byte(`{"data":{}}`)
		}
		return reviewProof{verified: true, own: o.ID, security: securityHistory{Epoch: 1, Originals: []securityOriginal{{ID: "security", Result: []byte(`{}`)}}}, financial: financialHistory{Epoch: 1, Revision: 1, Operations: []financialOperation{o, {ID: "prior", State: "confirmed", Result: []byte(`{}`)}}}}, o
	}
	for _, state := range []string{"prepared", "applied", "confirmed"} {
		t.Run(state, func(t *testing.T) {
			before, original := makeProof(state)
			after, _ := makeProof(state)
			if !reviewTransition(before, after, original) {
				t.Fatal("unchanged resume refused")
			}
			original.State, original.Result = "confirmed", []byte(`{"data":{}}`)
			after.financial.Operations[0] = original
			after.financial.Revision++
			if !reviewTransition(before, after, original) {
				t.Fatal("original confirmation refused")
			}
			after.financial.Operations[1].Result = []byte(`{ }`)
			if reviewTransition(before, after, original) {
				t.Fatal("prior original bytes replaced")
			}
		})
	}
	for _, mutate := range []func(*reviewProof){
		func(p *reviewProof) { p.security.Originals[0].Result = []byte(`{ }`) },
		func(p *reviewProof) { p.financial.Operations[0].ActorID = "replacement" },
		func(p *reviewProof) { p.financial.Operations[0].Hash = []byte("replacement") },
		func(p *reviewProof) { p.financial.Operations = p.financial.Operations[:1] },
		func(p *reviewProof) { p.financial.Epoch++ },
		func(p *reviewProof) { p.verified = false },
	} {
		before, original := makeProof("prepared")
		after, _ := makeProof("prepared")
		mutate(&after)
		if reviewTransition(before, after, original) {
			t.Fatal("substituted proof accepted")
		}
	}
}
