package finance

import (
	"encoding/hex"
	"strings"
	"time"

	"github.com/google/uuid"
)

var exportZone = time.FixedZone("Asia/Kolkata", 5*60*60+30*60)

func ValidateExportRequest(in ExportRequest) (time.Time, time.Time, error) {
	invalid := func() (time.Time, time.Time, error) { return time.Time{}, time.Time{}, ErrValidation }
	if in.Dataset != "payments" && in.Dataset != "refunds" {
		return invalid()
	}
	switch in.Scope.Kind {
	case "platform":
		if in.Scope.ID != "" {
			return invalid()
		}
	case "course", "batch":
		if !exportID(in.Scope.ID) {
			return invalid()
		}
	default:
		return invalid()
	}
	from, err := time.ParseInLocation(time.DateOnly, in.From, exportZone)
	if err != nil || from.Year() < 1 || from.Format(time.DateOnly) != in.From {
		return invalid()
	}
	to, err := time.ParseInLocation(time.DateOnly, in.To, exportZone)
	if err != nil || to.Year() < 1 || to.Format(time.DateOnly) != in.To || !to.After(from) || to.After(from.AddDate(0, 0, ExportMaxDays)) {
		return invalid()
	}
	return from, to, nil
}

func ExportObjectKey(id string) (string, error) {
	if !exportID(id) {
		return "", ErrValidation
	}
	return "finance/exports/" + id + ".csv", nil
}

func ValidateExportResult(id string, in ExportResult) error {
	key, err := ExportObjectKey(id)
	if err != nil {
		return err
	}
	if in.Artifact == nil {
		switch in.ErrorCode {
		case "export_limit", "source_unavailable", "storage_unavailable", "permission_changed", "canceled":
			return nil
		default:
			return ErrValidation
		}
	}
	a := in.Artifact
	if in.ErrorCode != "" || a.ObjectKey != key || len(a.SHA256) != 64 || strings.ToLower(a.SHA256) != a.SHA256 || a.Size < 1 || a.Size > ExportMaxBytes || a.RowCount < 0 || a.RowCount > ExportMaxRows {
		return ErrValidation
	}
	if _, err := hex.DecodeString(a.SHA256); err != nil {
		return ErrValidation
	}
	return nil
}

func exportID(id string) bool {
	u, err := uuid.Parse(id)
	return err == nil && u != uuid.Nil && u.String() == id
}
