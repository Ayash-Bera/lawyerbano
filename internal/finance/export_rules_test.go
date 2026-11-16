package finance

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestExportRequestBounds(t *testing.T) {
	base := ExportRequest{Dataset: "payments", Scope: ExportScope{Kind: "platform"}, From: "2026-01-01", To: "2026-02-01"}
	from, to, err := ValidateExportRequest(base)
	if err != nil || from.UTC().Format(time.RFC3339) != "2025-12-31T18:30:00Z" || to.Sub(from) != 31*24*time.Hour {
		t.Fatalf("Kolkata bounds: %v %v %v", from, to, err)
	}
	for name, change := range map[string]func(*ExportRequest){
		"dataset":      func(v *ExportRequest) { v.Dataset = "orders" },
		"empty":        func(v *ExportRequest) { v.From = "" },
		"noncanonical": func(v *ExportRequest) { v.From = "2026-1-01" },
		"invalid day":  func(v *ExportRequest) { v.From = "2026-02-30" },
		"zero year":    func(v *ExportRequest) { v.From, v.To = "0000-01-01", "0000-01-02" },
		"same day":     func(v *ExportRequest) { v.To = v.From },
		"reversed":     func(v *ExportRequest) { v.To = "2025-12-31" },
		"too long":     func(v *ExportRequest) { v.To = "2026-02-02" },
		"scope":        func(v *ExportRequest) { v.Scope.Kind = "class" },
		"platform id":  func(v *ExportRequest) { v.Scope.ID = "c0c5ab2f-8dc5-49db-908c-dcd7abe11fd4" },
		"empty id":     func(v *ExportRequest) { v.Scope.Kind = "course" },
		"nil id":       func(v *ExportRequest) { v.Scope = ExportScope{"batch", "00000000-0000-0000-0000-000000000000"} },
		"uppercase id": func(v *ExportRequest) { v.Scope = ExportScope{"course", "C0C5AB2F-8DC5-49DB-908C-DCD7ABE11FD4"} },
	} {
		t.Run(name, func(t *testing.T) {
			v := base
			change(&v)
			if _, _, err := ValidateExportRequest(v); !errors.Is(err, ErrValidation) {
				t.Fatalf("accepted invalid request: %v", err)
			}
		})
	}
	for _, kind := range []string{"course", "batch"} {
		v := base
		v.Dataset, v.Scope, v.To = "refunds", ExportScope{kind, "c0c5ab2f-8dc5-49db-908c-dcd7abe11fd4"}, "2026-01-02"
		if _, _, err := ValidateExportRequest(v); err != nil {
			t.Fatal(err)
		}
	}
}

func TestExportResultBounds(t *testing.T) {
	id := "c0c5ab2f-8dc5-49db-908c-dcd7abe11fd4"
	base := ExportArtifact{ObjectKey: "finance/exports/" + id + ".csv", SHA256: strings.Repeat("a", 64), Size: 16 << 20, RowCount: 10000}
	if err := ValidateExportResult(id, ExportResult{Artifact: &base}); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*ExportArtifact){
		"foreign key":    func(v *ExportArtifact) { v.ObjectKey = "finance/exports/other.csv" },
		"short hash":     func(v *ExportArtifact) { v.SHA256 = "abc" },
		"uppercase hash": func(v *ExportArtifact) { v.SHA256 = strings.Repeat("A", 64) },
		"zero size":      func(v *ExportArtifact) { v.Size = 0 },
		"too large":      func(v *ExportArtifact) { v.Size++ },
		"negative rows":  func(v *ExportArtifact) { v.RowCount = -1 },
		"too many rows":  func(v *ExportArtifact) { v.RowCount++ },
	} {
		t.Run(name, func(t *testing.T) {
			v := base
			change(&v)
			if err := ValidateExportResult(id, ExportResult{Artifact: &v}); !errors.Is(err, ErrValidation) {
				t.Fatal(err)
			}
		})
	}
	for _, code := range []string{"export_limit", "source_unavailable", "storage_unavailable", "permission_changed", "canceled"} {
		if err := ValidateExportResult(id, ExportResult{ErrorCode: code}); err != nil {
			t.Fatal(err)
		}
	}
	for _, v := range []ExportResult{{}, {ErrorCode: "raw private error"}, {Artifact: &base, ErrorCode: "canceled"}} {
		if err := ValidateExportResult(id, v); !errors.Is(err, ErrValidation) {
			t.Fatal(err)
		}
	}
	base.Size, base.RowCount = 1, 0
	if err := ValidateExportResult(id, ExportResult{Artifact: &base}); err != nil {
		t.Fatal(err)
	}
}

func TestExportWireNulls(t *testing.T) {
	b, err := json.Marshal(ExportAttempt{AllowedActions: ExportAttemptActions{CreateNew: true}})
	if err != nil || string(b) != `{"attempt":null,"allowed_actions":{"create_new":true}}` {
		t.Fatalf("%s %v", b, err)
	}
	b, err = json.Marshal(ExportPage{Exports: []Export{}})
	if err != nil || string(b) != `{"exports":[],"next_cursor":null}` {
		t.Fatalf("%s %v", b, err)
	}
}
