package assessments

import (
	"encoding/json"
	"strings"
	"testing"
)

func commercialFixture() Choice {
	c := Choice{ID: "90100000-0000-4000-8000-000000000001", Version: 1, Title: "NONPRODUCTION resource choice", Kind: "single", Currency: "INR", TotalPaise: 39900, Terms: "Original fixture terms", Nonproduction: true,
		Items: []Item{{OfferID: "90100000-0000-4000-8000-000000000002", Title: "Original assessment", AmountPaise: 29900}}, Commercial: &Commercial{Version: 1, Tier: "resources"}}
	for n, kind := range []string{"legal_bundle", "dictionary", "bare_acts"} {
		id := []string{"90100000-0000-4000-8000-000000000003", "90100000-0000-4000-8000-000000000004", "90100000-0000-4000-8000-000000000005"}[n]
		amount := int64(3333)
		if n == 0 {
			amount++
		}
		c.Commercial.Resources = append(c.Commercial.Resources, ResourceInclusion{Resource: Resource{ID: id, Version: 1, Title: "NONPRODUCTION original fixture", Kind: kind, ReceiptID: id, Filename: "fixture.txt", MediaType: "text/plain", Bytes: 40, SHA256: strings.Repeat("ab", 32), Nonproduction: true}, AmountPaise: amount})
	}
	return c
}

func TestCommercialChoiceBoundaries(t *testing.T) {
	if commercialFixture().Validate() != nil {
		t.Fatal("valid resource tier denied")
	}
	for name, mutate := range map[string]func(*Choice){
		"client price":           func(c *Choice) { c.TotalPaise = 399 },
		"allocation":             func(c *Choice) { c.Commercial.Resources[0].AmountPaise-- },
		"fake assessment bundle": func(c *Choice) { c.Kind = "bundle" },
		"missing dictionary":     func(c *Choice) { c.Commercial.Resources[1].Kind = "bare_acts" },
		"duplicate asset":        func(c *Choice) { c.Commercial.Resources[1].ID = c.Commercial.Resources[0].ID },
		"wrong fixture":          func(c *Choice) { c.Commercial.Resources[0].Nonproduction = false },
		"raw path":               func(c *Choice) { c.Commercial.Resources[0].Filename = "../file" },
		"bad receipt":            func(c *Choice) { c.Commercial.Resources[0].ReceiptID = "missing" },
		"active HTML":            func(c *Choice) { c.Commercial.Resources[0].MediaType = "text/html" },
		"unsupported version":    func(c *Choice) { c.Commercial.Version = 2 },
	} {
		t.Run(name, func(t *testing.T) {
			c := commercialFixture()
			mutate(&c)
			if c.Validate() == nil {
				t.Fatal("invalid commercial snapshot accepted")
			}
		})
	}
	c := commercialFixture()
	c.TotalPaise, c.Commercial.Tier, c.Commercial.Resources = 29900, "certificate", nil
	if c.Validate() != nil {
		t.Fatal("certificate tier denied")
	}
}

func TestCommercialLegacyChoiceBytes(t *testing.T) {
	raw := `{"id":"90100000-0000-4000-8000-000000000001","version":1,"title":"Original","kind":"single","currency":"INR","total_paise":99900,"items":[{"offer_id":"90100000-0000-4000-8000-000000000002","title":"Original","amount_paise":99900}],"terms":"Original terms","nonproduction":true}`
	var c Choice
	if json.Unmarshal([]byte(raw), &c) != nil || c.Validate() != nil || c.Commercial != nil {
		t.Fatal("legacy choice rejected")
	}
	b, err := json.Marshal(c)
	if err != nil || string(b) != raw {
		t.Fatal("legacy receipt bytes changed")
	}
}
