package finance

import "time"

const (
	ExportMaxRows  = 10000
	ExportMaxDays  = 31
	ExportMaxBytes = 16 << 20
	ExportLifetime = 15 * time.Minute
)

type ExportScope struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type ExportRequest struct {
	Dataset string      `json:"dataset"`
	Scope   ExportScope `json:"scope"`
	From    string      `json:"from"`
	To      string      `json:"to"`
}

type ExportActions struct {
	Download bool `json:"download"`
}

type Export struct {
	ID              string        `json:"id"`
	Dataset         string        `json:"dataset"`
	Scope           ExportScope   `json:"scope"`
	From            string        `json:"from"`
	To              string        `json:"to"`
	Status          string        `json:"status"`
	RowCount        *int          `json:"row_count"`
	CreatedAt       time.Time     `json:"created_at"`
	ExpiresAt       *time.Time    `json:"expires_at"`
	ErrorCode       *string       `json:"error_code"`
	LastOperationID *string       `json:"last_operation_id"`
	OperationStatus string        `json:"operation_status"`
	AllowedActions  ExportActions `json:"allowed_actions"`
}

type ExportPage struct {
	Exports    []Export `json:"exports"`
	NextCursor *string  `json:"next_cursor"`
}

type ExportScopes struct {
	Scopes   []ExportScope `json:"scopes"`
	Datasets []string      `json:"datasets"`
	MaxRows  int           `json:"max_rows"`
	MaxDays  int           `json:"max_days"`
}

type ExportAttemptActions struct {
	CreateNew bool `json:"create_new"`
}

type ExportAttempt struct {
	Attempt        *Operation           `json:"attempt"`
	AllowedActions ExportAttemptActions `json:"allowed_actions"`
}

type ExportWork struct {
	ID          string
	OperationID string
	ActorID     string
	Request     ExportRequest
	From        time.Time
	To          time.Time
	CreatedAt   time.Time
}

type ExportArtifact struct {
	ObjectKey string `json:"object_key"`
	SHA256    string `json:"sha256"`
	Size      int64  `json:"size"`
	RowCount  int    `json:"row_count"`
}

type ExportResult struct {
	Artifact  *ExportArtifact `json:"artifact"`
	ErrorCode string          `json:"error_code"`
}
