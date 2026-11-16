package finance

import "time"

type DocumentActions struct {
	Download bool `json:"download"`
	Render   bool `json:"render"`
}

type Document struct {
	ID                 string          `json:"id"`
	OrderID            string          `json:"order_id"`
	Kind               string          `json:"kind"`
	Number             *string         `json:"number"`
	FinancialPeriod    *string         `json:"financial_period"`
	Status             string          `json:"status"`
	IssuedAt           *time.Time      `json:"issued_at"`
	OriginalDocumentID *string         `json:"original_document_id"`
	SHA256             *string         `json:"sha256"`
	Revision           uint64          `json:"revision"`
	LastOperationID    *string         `json:"last_operation_id"`
	OperationStatus    string          `json:"operation_status"`
	AllowedActions     DocumentActions `json:"allowed_actions"`
}

type DocumentPage struct {
	Documents  []Document `json:"documents"`
	NextCursor *string    `json:"next_cursor"`
}

type DocumentParty struct {
	Name          string   `json:"name"`
	AddressLines  []string `json:"address_lines"`
	TaxIdentifier string   `json:"tax_identifier"`
}

type DocumentTaxLine struct {
	Label       string `json:"label"`
	RateDisplay string `json:"rate_display"`
	AmountPaise int64  `json:"amount_paise"`
}

type DocumentLine struct {
	Description     string            `json:"description"`
	QuantityDisplay string            `json:"quantity_display"`
	UnitPricePaise  int64             `json:"unit_price_paise"`
	NetPaise        int64             `json:"net_paise"`
	TaxLines        []DocumentTaxLine `json:"tax_lines"`
	TotalPaise      int64             `json:"total_paise"`
}

type DocumentContent struct {
	Seller        DocumentParty     `json:"seller"`
	Buyer         DocumentParty     `json:"buyer"`
	Lines         []DocumentLine    `json:"lines"`
	SubtotalPaise int64             `json:"subtotal_paise"`
	TaxLines      []DocumentTaxLine `json:"tax_lines"`
	TotalPaise    int64             `json:"total_paise"`
	Currency      string            `json:"currency"`
	Notes         []string          `json:"notes"`
}

type DocumentOriginal struct {
	DocumentID string `json:"document_id"`
	Number     string `json:"number"`
	IssuedAt   string `json:"issued_at"`
}

type DocumentSnapshot struct {
	SchemaVersion   int    `json:"schema_version"`
	DocumentID      string `json:"document_id"`
	Kind            string `json:"kind"`
	Number          string `json:"number"`
	FinancialPeriod string `json:"financial_period"`
	IssuedAt        string `json:"issued_at"`
	TemplateID      string `json:"template_id"`
	TemplateVersion int    `json:"template_version"`
	Locale          string `json:"locale"`
	DocumentContent
	OriginalDocument *DocumentOriginal `json:"original_document"`
}

type DocumentWork struct {
	ID             string `json:"id"`
	OrderID        string `json:"order_id"`
	OperationID    string `json:"operation_id"`
	ImageID        string `json:"image_id"`
	ManifestSHA256 string `json:"manifest_sha256"`
	Snapshot       []byte `json:"snapshot"`
}

type DocumentArtifact struct {
	ObjectKey      string `json:"object_key"`
	SHA256         string `json:"sha256"`
	ImageID        string `json:"image_id"`
	ManifestSHA256 string `json:"manifest_sha256"`
	Size           int64  `json:"size"`
}

type DocumentResult struct {
	Artifact  *DocumentArtifact `json:"artifact"`
	ErrorCode string            `json:"error_code"`
}
