package db

import (
	"encoding/json"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
)

func TestRecoveryReviewHistoryCut(t *testing.T) {
	makeProof := func() reviewProof {
		return reviewProof{verified: true, security: securityHistory{Epoch: 1, Records: []recovery.Evidence{{Body: json.RawMessage(`{"epoch":1}`)}}}, financial: financialHistory{Epoch: 1, Revision: 2, Operations: []financialOperation{{ID: "original", State: "confirmed"}}}}
	}
	p := makeProof()
	want, err := p.historyCut()
	if err != nil || len(want.HistorySHA256) != 64 {
		t.Fatal(want, err)
	}
	p.own = "another-original-retry"
	if got, err := p.historyCut(); err != nil || got != want {
		t.Fatal("retry context changed original inventory cut", got, err)
	}
	for name, change := range map[string]func(*reviewProof){
		"security receipt": func(p *reviewProof) { p.security.Records[0].Body = json.RawMessage(`{"epoch":1,"changed":true}`) },
		"original result":  func(p *reviewProof) { p.financial.Operations[0].Result = []byte(`{"original":"changed"}`) },
		"revision":         func(p *reviewProof) { p.financial.Revision++ },
	} {
		t.Run(name, func(t *testing.T) {
			p := makeProof()
			change(&p)
			if got, err := p.historyCut(); err != nil || got == want {
				t.Fatal("changed full inventory retained cut", got, err)
			}
		})
	}
	for name, change := range map[string]func(*reviewProof){
		"unverified":     func(p *reviewProof) { p.verified = false },
		"pending":        func(p *reviewProof) { p.financial.Operations[0].State = "applied" },
		"epoch mismatch": func(p *reviewProof) { p.security.Epoch++ },
	} {
		t.Run(name, func(t *testing.T) {
			p := makeProof()
			change(&p)
			if _, err := p.historyCut(); err == nil {
				t.Fatal("ineligible cut accepted")
			}
		})
	}
}
