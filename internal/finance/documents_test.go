package finance

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestDocumentWireHasExplicitNullableState(t *testing.T) {
	doc := Document{ID: "11111111-2222-4333-8444-555555555555", OrderID: "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee", Kind: "invoice", Status: "awaiting_approval", Revision: 1, OperationStatus: "confirmed"}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err = json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"id": doc.ID, "order_id": doc.OrderID, "kind": "invoice", "number": nil, "financial_period": nil, "status": "awaiting_approval", "issued_at": nil, "original_document_id": nil, "sha256": nil, "revision": float64(1), "last_operation_id": nil, "operation_status": "confirmed", "allowed_actions": map[string]any{"download": false, "render": false}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("document wire mismatch: %s", raw)
	}
	raw, err = json.Marshal(DocumentPage{Documents: []Document{}})
	if err != nil || string(raw) != `{"documents":[],"next_cursor":null}` {
		t.Fatalf("empty page: %s, %v", raw, err)
	}
}

func TestDocumentSnapshotHasCompleteSchemaOneShape(t *testing.T) {
	content := DocumentContent{
		Seller:   DocumentParty{Name: "TEST Seller", AddressLines: []string{}, TaxIdentifier: "TEST-ID"},
		Buyer:    DocumentParty{Name: "TEST Buyer", AddressLines: []string{}, TaxIdentifier: ""},
		Lines:    []DocumentLine{{Description: "TEST ONLY", QuantityDisplay: "1", TaxLines: []DocumentTaxLine{}}},
		TaxLines: []DocumentTaxLine{}, Currency: "INR", Notes: []string{},
	}
	snapshot := DocumentSnapshot{SchemaVersion: 1, DocumentID: "11111111-2222-4333-8444-555555555555", Kind: "invoice", Number: "TEST-1", FinancialPeriod: "TEST-PERIOD", IssuedAt: "2026-04-01T20:15:30-00:30", TemplateID: "lawyerbano-finance-v1", TemplateVersion: 1, Locale: "en-IN", DocumentContent: content}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	keys := []string{"schema_version", "document_id", "kind", "number", "financial_period", "issued_at", "template_id", "template_version", "locale", "seller", "buyer", "lines", "subtotal_paise", "tax_lines", "total_paise", "currency", "original_document", "notes"}
	if len(fields) != len(keys) {
		t.Fatalf("snapshot keys: %s", raw)
	}
	for _, key := range keys {
		if _, ok := fields[key]; !ok {
			t.Fatalf("missing snapshot field %q", key)
		}
	}
	if string(fields["notes"]) != "[]" || string(fields["tax_lines"]) != "[]" || string(fields["original_document"]) != "null" {
		t.Fatalf("snapshot arrays/link omitted: %s", raw)
	}
	var decoded DocumentSnapshot
	if err = json.Unmarshal(raw, &decoded); err != nil || !reflect.DeepEqual(decoded, snapshot) {
		t.Fatalf("snapshot changed in transit: %v", err)
	}
}
