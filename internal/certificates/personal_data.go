package certificates

import (
	"bytes"
	"encoding/json"
	"io"
	"regexp"
	"time"
)

const (
	PersonalDataSchema     = "certificate_personal_data_v1"
	MaxPersonalDataIssues  = 20
	MaxPersonalDataHistory = 4
	MaxPersonalDataBytes   = 64 << 10
)

type PersonalDataOriginal struct {
	OperationID string `json:"operation_id"`
	SHA256      string `json:"sha256"`
}

type PersonalDataItem struct {
	ID       string               `json:"item_id"`
	Original PersonalDataOriginal `json:"selected_original"`
}

type PersonalDataOperation struct {
	OperationID   string `json:"operation_id"`
	IntentSHA256  string `json:"intent_sha256"`
	AppliedSHA256 string `json:"applied_sha256"`
	SourceEpoch   int64  `json:"source_epoch"`
}

type PersonalDataStatus struct {
	HistoryID          string                `json:"history_id"`
	Revision           uint64                `json:"revision"`
	PreviousHistoryID  *string               `json:"previous_history_id"`
	Status             string                `json:"status"`
	OriginalOperation  PersonalDataOperation `json:"original_operation"`
	OperationCreatedAt time.Time             `json:"operation_created_at"`
}

type PersonalDataRecord struct {
	ItemID             string                `json:"item_id"`
	SelectedOriginal   PersonalDataOriginal  `json:"selected_original"`
	AllocationOriginal PersonalDataOperation `json:"allocation_original"`
	FamilyID           string                `json:"family_id"`
	IssueID            string                `json:"issue_id"`
	BatchID            string                `json:"batch_id"`
	Revision           uint64                `json:"revision"`
	PreviousIssueID    *string               `json:"previous_issue_id"`
	Serial             string                `json:"serial"`
	Name               string                `json:"name"`
	CourseTitle        string                `json:"course_title"`
	BatchTitle         string                `json:"batch_title"`
	CompletionDate     string                `json:"completion_date"`
	IssuedAt           time.Time             `json:"issued_at"`
	SnapshotSHA256     string                `json:"snapshot_sha256"`
	CurrentStatus      string                `json:"current_status"`
	StatusHistory      []PersonalDataStatus  `json:"status_history"`
}

type PersonalData struct {
	Schema          string               `json:"schema"`
	SelectionSHA256 string               `json:"selection_sha256"`
	Records         []PersonalDataRecord `json:"records"`
}

var personalDataSerial = regexp.MustCompile(`^LB-C-[A-F0-9]{32}$`)

func personalDataOperationValid(v PersonalDataOperation) bool {
	return validID(v.OperationID) && hashPattern.MatchString(v.IntentSHA256) && hashPattern.MatchString(v.AppliedSHA256) && v.SourceEpoch > 0
}

func personalDataTimeValid(v time.Time) bool {
	_, offset := v.Zone()
	return !v.IsZero() && offset == 0 && v.Equal(v.Truncate(time.Microsecond))
}

// Structural validation does not establish ownership, approval or current proof.
func MarshalPersonalData(selectionSHA256 string, items []PersonalDataItem, payload PersonalData) ([]byte, error) {
	if !hashPattern.MatchString(selectionSHA256) || payload.Schema != PersonalDataSchema || payload.SelectionSHA256 != selectionSHA256 || payload.Records == nil || len(items) > MaxPersonalDataIssues || len(payload.Records) != len(items) {
		return nil, ErrValidation
	}
	previous := ""
	allocations := map[string]bool{}
	for n, item := range items {
		r := payload.Records[n]
		if !validID(item.ID) || item.ID <= previous || !validID(item.Original.OperationID) || allocations[item.Original.OperationID] || !hashPattern.MatchString(item.Original.SHA256) || r.ItemID != item.ID || r.IssueID != item.ID || r.SelectedOriginal != item.Original || r.AllocationOriginal.OperationID != item.Original.OperationID || !personalDataOperationValid(r.AllocationOriginal) || r.SnapshotSHA256 != item.Original.SHA256 || !validID(r.FamilyID) || !validID(r.BatchID) || r.Revision == 0 || r.Revision > 1<<53-1 {
			return nil, ErrValidation
		}
		previous = item.ID
		allocations[item.Original.OperationID] = true
		if r.PreviousIssueID != nil && (!validID(*r.PreviousIssueID) || *r.PreviousIssueID == r.IssueID || r.Revision == 1) {
			return nil, ErrValidation
		}
		date, err := time.Parse("2006-01-02", r.CompletionDate)
		if err != nil || date.Format("2006-01-02") != r.CompletionDate || !personalDataTimeValid(r.IssuedAt) || !personalDataSerial.MatchString(r.Serial) || !Text(r.Name, 200) || !Text(r.CourseTitle, 200) || !Text(r.BatchTitle, 200) || len(r.StatusHistory) < 1 || len(r.StatusHistory) > MaxPersonalDataHistory {
			return nil, ErrValidation
		}
		lastID, lastStatus := "", ""
		seen := map[string]bool{}
		operations := map[string]bool{}
		for i, h := range r.StatusHistory {
			legal := i == 0 && h.Status == "pending" || lastStatus == "pending" && (h.Status == "valid" || h.Status == "revoked") || lastStatus == "valid" && h.Status == "revoked" || lastStatus == "revoked" && h.Status == "replaced"
			if !validID(h.HistoryID) || seen[h.HistoryID] || operations[h.OriginalOperation.OperationID] || h.Revision != uint64(i+1) || !personalDataOperationValid(h.OriginalOperation) || !personalDataTimeValid(h.OperationCreatedAt) || !legal {
				return nil, ErrValidation
			}
			if i == 0 && (h.PreviousHistoryID != nil || h.OriginalOperation != r.AllocationOriginal) || i > 0 && (h.PreviousHistoryID == nil || *h.PreviousHistoryID != lastID) {
				return nil, ErrValidation
			}
			seen[h.HistoryID] = true
			operations[h.OriginalOperation.OperationID] = true
			lastID, lastStatus = h.HistoryID, h.Status
		}
		if r.CurrentStatus != lastStatus {
			return nil, ErrValidation
		}
	}
	body, err := json.Marshal(payload)
	if err != nil || len(body) > MaxPersonalDataBytes {
		return nil, ErrValidation
	}
	return body, nil
}

func ParsePersonalData(body []byte, selectionSHA256 string, items []PersonalDataItem) (PersonalData, error) {
	var payload PersonalData
	if len(body) == 0 || len(body) > MaxPersonalDataBytes {
		return payload, ErrValidation
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&payload) != nil {
		return PersonalData{}, ErrValidation
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return PersonalData{}, ErrValidation
	}
	canonical, err := MarshalPersonalData(selectionSHA256, items, payload)
	if err != nil || !bytes.Equal(canonical, body) {
		return PersonalData{}, ErrValidation
	}
	return payload, nil
}
