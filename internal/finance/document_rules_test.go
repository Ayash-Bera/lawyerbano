package finance

import (
	"encoding/json"
	"strings"
	"testing"
)

func testDocumentContent() DocumentContent {
	return DocumentContent{
		Seller:        DocumentParty{Name: "TEST Seller", AddressLines: []string{"TEST Address"}, TaxIdentifier: "TEST-ID"},
		Buyer:         DocumentParty{Name: "TEST Buyer", AddressLines: []string{}, TaxIdentifier: ""},
		Lines:         []DocumentLine{{Description: "TEST ONLY", QuantityDisplay: "1", UnitPricePaise: 100, NetPaise: 100, TaxLines: []DocumentTaxLine{{Label: "TEST tax", RateDisplay: "supplied", AmountPaise: 18}}, TotalPaise: 118}},
		SubtotalPaise: 100, TaxLines: []DocumentTaxLine{{Label: "TEST tax", RateDisplay: "supplied", AmountPaise: 18}}, TotalPaise: 118, Currency: "INR", Notes: []string{},
	}
}

func TestDocumentContentChecksExactRepresentation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*DocumentContent)
		valid  bool
	}{
		{"approved", func(*DocumentContent) {}, true},
		{"zero groups preserved", func(v *DocumentContent) {
			v.TaxLines = append(v.TaxLines, DocumentTaxLine{Label: "zero"})
			v.Lines[0].TaxLines = append(v.Lines[0].TaxLines, DocumentTaxLine{Label: "zero"})
		}, true},
		{"unicode code points", func(v *DocumentContent) { v.Buyer.Name = strings.Repeat("ক", 200) }, true},
		{"upper bound", func(v *DocumentContent) {
			v.Lines[0].NetPaise = 9000000000000000
			v.Lines[0].UnitPricePaise = 9000000000000000
			v.Lines[0].TotalPaise = 9000000000000000
			v.Lines[0].TaxLines = []DocumentTaxLine{}
			v.TaxLines = []DocumentTaxLine{}
			v.SubtotalPaise = 9000000000000000
			v.TotalPaise = 9000000000000000
		}, true},
		{"substantive Unicode preserved", func(v *DocumentContent) { v.Buyer.Name = "ক্\u200dষ Cafe\u0301" }, true},
		{"negative", func(v *DocumentContent) { v.Lines[0].UnitPricePaise = -1 }, false},
		{"over upper bound", func(v *DocumentContent) { v.Lines[0].UnitPricePaise = 9000000000000001 }, false},
		{"subtotal", func(v *DocumentContent) { v.SubtotalPaise++ }, false},
		{"line total", func(v *DocumentContent) { v.Lines[0].TotalPaise++ }, false},
		{"grand total", func(v *DocumentContent) { v.TotalPaise++ }, false},
		{"equal total different label", func(v *DocumentContent) { v.TaxLines[0].Label = "other" }, false},
		{"equal total different rate", func(v *DocumentContent) { v.TaxLines[0].RateDisplay = "18%" }, false},
		{"duplicate aggregate", func(v *DocumentContent) {
			v.TaxLines[0].AmountPaise = 9
			v.TaxLines = append(v.TaxLines, v.TaxLines[0])
		}, false},
		{"missing zero group", func(v *DocumentContent) {
			v.Lines[0].TaxLines = append(v.Lines[0].TaxLines, DocumentTaxLine{Label: "zero"})
		}, false},
		{"extra zero group", func(v *DocumentContent) { v.TaxLines = append(v.TaxLines, DocumentTaxLine{Label: "zero"}) }, false},
		{"missing array", func(v *DocumentContent) { v.Notes = nil }, false},
		{"empty lines", func(v *DocumentContent) { v.Lines = []DocumentLine{} }, false},
		{"too many lines", func(v *DocumentContent) {
			for len(v.Lines) < 101 {
				v.Lines = append(v.Lines, v.Lines[0])
			}
		}, false},
		{"too many taxes", func(v *DocumentContent) {
			for len(v.Lines[0].TaxLines) < 11 {
				v.Lines[0].TaxLines = append(v.Lines[0].TaxLines, DocumentTaxLine{Label: "zero"})
			}
		}, false},
		{"too many address lines", func(v *DocumentContent) { v.Buyer.AddressLines = make([]string, 9) }, false},
		{"long name", func(v *DocumentContent) { v.Buyer.Name = strings.Repeat("ক", 201) }, false},
		{"NUL", func(v *DocumentContent) { v.Notes = []string{"bad\x00value"} }, false},
		{"invalid UTF8", func(v *DocumentContent) { v.Buyer.Name = string([]byte{255}) }, false},
		{"currency", func(v *DocumentContent) { v.Currency = "USD" }, false},
		{"content headroom", func(v *DocumentContent) {
			v.Notes = make([]string, 10)
			for i := range v.Notes {
				v.Notes[i] = strings.Repeat("𐀀", 1000)
			}
			v.Lines = make([]DocumentLine, 100)
			for i := range v.Lines {
				v.Lines[i] = DocumentLine{Description: strings.Repeat("𐀀", 1000), QuantityDisplay: "1", TaxLines: []DocumentTaxLine{}}
			}
			v.SubtotalPaise = 0
			v.TotalPaise = 0
			v.TaxLines = []DocumentTaxLine{}
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := testDocumentContent()
			tc.change(&v)
			if err := ValidateDocumentContent(v); (err == nil) != tc.valid {
				t.Fatalf("valid=%v: %v", tc.valid, err)
			}
		})
	}
}

func TestDecodeDocumentContentRejectsAmbiguousJSON(t *testing.T) {
	raw, _ := json.Marshal(testDocumentContent())
	for _, tc := range []struct {
		name, raw string
		valid     bool
	}{
		{"valid", string(raw), true},
		{"unknown", strings.Replace(string(raw), `"currency":"INR"`, `"currency":"INR","unknown":1`, 1), false},
		{"duplicate", strings.Replace(string(raw), `"currency":"INR"`, `"currency":"USD","currency":"INR"`, 1), false},
		{"duplicate nested", strings.Replace(string(raw), `"name":"TEST Seller"`, `"name":"bad","name":"TEST Seller"`, 1), false},
		{"missing", strings.Replace(string(raw), `,"notes":[]`, "", 1), false},
		{"null scalar", strings.Replace(string(raw), `"tax_identifier":""`, `"tax_identifier":null`, 1), false},
		{"float", strings.Replace(string(raw), `"subtotal_paise":100`, `"subtotal_paise":100.0`, 1), false},
		{"bool", strings.Replace(string(raw), `"subtotal_paise":100`, `"subtotal_paise":true`, 1), false},
		{"invalid escaped surrogate", strings.Replace(string(raw), "TEST Buyer", `\ud800`, 1), false},
		{"valid escaped pair", strings.Replace(string(raw), "TEST Buyer", `\ud83d\ude00`, 1), true},
		{"multiple", string(raw) + string(raw), false},
		{"UTF8", strings.Replace(string(raw), "TEST Buyer", string([]byte{255}), 1), false},
		{"size", strings.Repeat(" ", 65537) + string(raw), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DecodeDocumentContent([]byte(tc.raw))
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v: %v", tc.valid, err)
			}
		})
	}
}

func TestDocumentSnapshotAndResultRules(t *testing.T) {
	id := "11111111-2222-4333-8444-555555555555"
	s := DocumentSnapshot{SchemaVersion: 1, DocumentID: id, Kind: "invoice", Number: "TEST1", FinancialPeriod: "TEST", IssuedAt: "2026-04-01T20:15:30-00:30", TemplateID: "lawyerbano-finance-v1", TemplateVersion: 1, Locale: "en-IN", DocumentContent: testDocumentContent()}
	if err := ValidateDocumentSnapshot(s); err != nil {
		t.Fatal(err)
	}
	s.Kind = "credit_note"
	if ValidateDocumentSnapshot(s) == nil {
		t.Fatal("credit without original accepted")
	}
	s.OriginalDocument = &DocumentOriginal{DocumentID: "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee", Number: "TEST-ORIGINAL", IssuedAt: s.IssuedAt}
	if err := ValidateDocumentSnapshot(s); err != nil {
		t.Fatal(err)
	}
	s.OriginalDocument.DocumentID = id
	if ValidateDocumentSnapshot(s) == nil {
		t.Fatal("self credit accepted")
	}
	s.OriginalDocument = nil
	s.Kind = "invoice"
	s.IssuedAt = "2026-04-01T20:15:30+24:00"
	if ValidateDocumentSnapshot(s) == nil {
		t.Fatal("invalid RFC3339 accepted")
	}
	a := DocumentArtifact{ObjectKey: "finance/documents/" + id + ".pdf", SHA256: strings.Repeat("a", 64), ImageID: "sha256:" + strings.Repeat("b", 64), ManifestSHA256: strings.Repeat("c", 64), Size: 10 * 1024 * 1024}
	if err := ValidateDocumentResult(id, DocumentResult{Artifact: &a}); err != nil {
		t.Fatal(err)
	}
	if ValidateDocumentResult(id, DocumentResult{Artifact: &a, ErrorCode: "E_RENDER"}) == nil {
		t.Fatal("ambiguous result accepted")
	}
	for _, code := range []string{"E_ARGUMENTS", "E_JSON", "E_SCHEMA", "E_INPUT_SIZE", "E_GLYPH", "E_ASSET", "E_ENVIRONMENT", "E_PAGE_LIMIT", "E_OUTPUT_SIZE", "E_RESOURCE", "E_RENDER", "E_TEXT_FIDELITY"} {
		if err := ValidateDocumentResult(id, DocumentResult{ErrorCode: code}); err != nil {
			t.Fatal(code, err)
		}
	}
	for _, code := range []string{"E_STORAGE", "E_ARTIFACT_CONFLICT", "E_CLEANUP_UNCONFIRMED"} {
		t.Run(code, func(t *testing.T) {
			if err := ValidateDocumentResult(id, DocumentResult{ErrorCode: code}); err != nil {
				t.Fatal("safe orchestration code refused", err)
			}
		})
	}
	for _, code := range []string{"", "secret", "E_RENDER\n"} {
		if ValidateDocumentResult(id, DocumentResult{ErrorCode: code}) == nil {
			t.Fatal("unsafe code", code)
		}
	}
	a.ObjectKey = "../other.pdf"
	if ValidateDocumentResult(id, DocumentResult{Artifact: &a}) == nil {
		t.Fatal("foreign key accepted")
	}
}
