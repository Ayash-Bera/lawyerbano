package certificates

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func personalDataFixture() (string, []PersonalDataItem, PersonalData) {
	selection := strings.Repeat("a", 64)
	id := "11111111-1111-4111-8111-111111111111"
	origin := PersonalDataOperation{OperationID: "22222222-2222-4222-8222-222222222222", IntentSHA256: strings.Repeat("b", 64), AppliedSHA256: strings.Repeat("c", 64), SourceEpoch: 3}
	item := PersonalDataItem{ID: id, Original: PersonalDataOriginal{OperationID: origin.OperationID, SHA256: strings.Repeat("d", 64)}}
	when := time.Date(2026, 1, 2, 3, 4, 5, 123000, time.UTC)
	record := PersonalDataRecord{ItemID: id, SelectedOriginal: item.Original, AllocationOriginal: origin, FamilyID: "33333333-3333-4333-8333-333333333333", IssueID: id, BatchID: "44444444-4444-4444-8444-444444444444", Revision: 1, Serial: "LB-C-" + strings.Repeat("A", 32), Name: "TEST ONLY विद्यार्थी", CourseTitle: "TEST ONLY Course", BatchTitle: "TEST ONLY Batch", CompletionDate: "2026-01-01", IssuedAt: when, SnapshotSHA256: item.Original.SHA256, CurrentStatus: "replaced"}
	for i, status := range []string{"pending", "valid", "revoked", "replaced"} {
		op := origin
		if i != 0 {
			op.OperationID = fmt.Sprintf("55555555-5555-4555-8555-%012d", i)
		}
		h := PersonalDataStatus{HistoryID: fmt.Sprintf("66666666-6666-4666-8666-%012d", i), Revision: uint64(i + 1), Status: status, OriginalOperation: op, OperationCreatedAt: when.Add(time.Duration(i) * time.Second)}
		if i > 0 {
			previous := record.StatusHistory[i-1].HistoryID
			h.PreviousHistoryID = &previous
		}
		record.StatusHistory = append(record.StatusHistory, h)
	}
	return selection, []PersonalDataItem{item}, PersonalData{Schema: PersonalDataSchema, SelectionSHA256: selection, Records: []PersonalDataRecord{record}}
}

func TestPersonalDataExactSelectionAndCausalHistory(t *testing.T) {
	selection, items, payload := personalDataFixture()
	for count, status := range []string{"pending", "valid", "revoked", "replaced"} {
		copy := payload
		record := payload.Records[0]
		record.CurrentStatus = status
		record.StatusHistory = record.StatusHistory[:count+1]
		copy.Records = []PersonalDataRecord{record}
		body, err := MarshalPersonalData(selection, items, copy)
		if err != nil {
			t.Fatal(status, err)
		}
		got, err := ParsePersonalData(body, selection, items)
		if err != nil || got.Records[0].AllocationOriginal.SourceEpoch != 3 || got.Records[0].CurrentStatus != status {
			t.Fatal("original proof fields", got, err)
		}
		if !bytes.Contains(body, []byte(`"previous_issue_id":null`)) || !bytes.Contains(body, []byte(`"previous_history_id":null`)) {
			t.Fatal("missing explicit predecessor null")
		}
	}
	payload.Records[0].Revision = 3
	if _, err := MarshalPersonalData(selection, items, payload); err != nil {
		t.Fatal("first issue after earlier acceptance revisions", err)
	}
	if _, err := MarshalPersonalData(selection, nil, PersonalData{Schema: PersonalDataSchema, SelectionSHA256: selection, Records: []PersonalDataRecord{}}); err != nil {
		t.Fatal("explicit empty metadata scope", err)
	}
}

func TestPersonalDataRejectsChangedMembershipAndHistory(t *testing.T) {
	tests := []struct {
		name   string
		change func(*PersonalData, *[]PersonalDataItem)
	}{
		{"selection", func(p *PersonalData, _ *[]PersonalDataItem) { p.SelectionSHA256 = strings.Repeat("e", 64) }},
		{"scope", func(p *PersonalData, _ *[]PersonalDataItem) { p.Schema = "certificate_pdf" }},
		{"missing member", func(p *PersonalData, _ *[]PersonalDataItem) { p.Records = []PersonalDataRecord{} }},
		{"null records", func(p *PersonalData, _ *[]PersonalDataItem) { p.Records = nil }},
		{"duplicate member", func(p *PersonalData, items *[]PersonalDataItem) {
			p.Records = append(p.Records, p.Records[0])
			*items = append(*items, (*items)[0])
		}},
		{"foreign issue", func(p *PersonalData, _ *[]PersonalDataItem) { p.Records[0].IssueID = p.Records[0].FamilyID }},
		{"foreign original", func(p *PersonalData, _ *[]PersonalDataItem) {
			p.Records[0].AllocationOriginal.OperationID = p.Records[0].FamilyID
		}},
		{"changed snapshot", func(p *PersonalData, _ *[]PersonalDataItem) { p.Records[0].SnapshotSHA256 = strings.Repeat("e", 64) }},
		{"missing receipt", func(p *PersonalData, _ *[]PersonalDataItem) { p.Records[0].AllocationOriginal.AppliedSHA256 = "" }},
		{"lost original epoch", func(p *PersonalData, _ *[]PersonalDataItem) { p.Records[0].AllocationOriginal.SourceEpoch = 0 }},
		{"self replacement", func(p *PersonalData, _ *[]PersonalDataItem) { p.Records[0].PreviousIssueID = &p.Records[0].IssueID }},
		{"invalid date", func(p *PersonalData, _ *[]PersonalDataItem) { p.Records[0].CompletionDate = "2026-02-30" }},
		{"missing original time", func(p *PersonalData, _ *[]PersonalDataItem) {
			p.Records[0].StatusHistory[1].OperationCreatedAt = time.Time{}
		}},
		{"non database precision", func(p *PersonalData, _ *[]PersonalDataItem) {
			p.Records[0].IssuedAt = p.Records[0].IssuedAt.Add(time.Nanosecond)
		}},
		{"control character", func(p *PersonalData, _ *[]PersonalDataItem) { p.Records[0].Name = "TEST\nONLY" }},
		{"rewound projection", func(p *PersonalData, _ *[]PersonalDataItem) { p.Records[0].CurrentStatus = "valid" }},
		{"unknown status", func(p *PersonalData, _ *[]PersonalDataItem) { p.Records[0].CurrentStatus = "held" }},
		{"missing predecessor", func(p *PersonalData, _ *[]PersonalDataItem) { p.Records[0].StatusHistory[2].PreviousHistoryID = nil }},
		{"revision gap", func(p *PersonalData, _ *[]PersonalDataItem) { p.Records[0].StatusHistory[2].Revision++ }},
		{"revived issue", func(p *PersonalData, _ *[]PersonalDataItem) {
			p.Records[0].StatusHistory[3].Status = "valid"
			p.Records[0].CurrentStatus = "valid"
		}},
		{"duplicate operation", func(p *PersonalData, _ *[]PersonalDataItem) {
			p.Records[0].StatusHistory[1].OriginalOperation = p.Records[0].AllocationOriginal
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			selection, items, payload := personalDataFixture()
			test.change(&payload, &items)
			if _, err := MarshalPersonalData(selection, items, payload); !errors.Is(err, ErrValidation) {
				t.Fatal("changed metadata accepted", err)
			}
			selection, items, payload = personalDataFixture()
			if _, err := MarshalPersonalData(selection, items, payload); err != nil {
				t.Fatal("restored original refused", err)
			}
		})
	}
}

func TestPersonalDataClosedCanonicalBody(t *testing.T) {
	selection, items, payload := personalDataFixture()
	body, err := MarshalPersonalData(selection, items, payload)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"pdf", "object_key", "public_id", "email", "reason", "attendance", "raw_receipt"} {
		changed := bytes.Replace(body, []byte(`"item_id":`), []byte(`"`+field+`":"private","item_id":`), 1)
		if _, err := ParsePersonalData(changed, selection, items); !errors.Is(err, ErrValidation) {
			t.Fatal("private field accepted", field, err)
		}
	}
	for _, changed := range [][]byte{append(bytes.Clone(body), ' '), append(bytes.Clone(body), body...), bytes.Replace(body, []byte(`"schema":`), []byte(`"schema":"ignored","schema":`), 1)} {
		if _, err := ParsePersonalData(changed, selection, items); !errors.Is(err, ErrValidation) {
			t.Fatal("noncanonical body accepted", err)
		}
	}
	if _, err := ParsePersonalData(body, selection, items); err != nil {
		t.Fatal("original body refused", err)
	}
}

func TestPersonalDataFiniteBounds(t *testing.T) {
	selection, items, payload := personalDataFixture()
	original := payload.Records[0]
	for i := 1; i < MaxPersonalDataIssues; i++ {
		record := original
		record.StatusHistory = append([]PersonalDataStatus{}, original.StatusHistory...)
		record.ItemID = fmt.Sprintf("77777777-7777-4777-8777-%012d", i)
		record.IssueID = record.ItemID
		record.FamilyID = fmt.Sprintf("99999999-9999-4999-8999-%012d", i)
		record.AllocationOriginal.OperationID = fmt.Sprintf("22222222-2222-4222-8222-%012d", i)
		record.SelectedOriginal.OperationID = record.AllocationOriginal.OperationID
		record.StatusHistory[0].OriginalOperation = record.AllocationOriginal
		payload.Records = append(payload.Records, record)
		items = append(items, PersonalDataItem{ID: record.ItemID, Original: record.SelectedOriginal})
	}
	if _, err := MarshalPersonalData(selection, items, payload); err != nil {
		t.Fatal("twenty complete records", err)
	}
	extra := original
	extra.IssueID, extra.ItemID = "88888888-8888-4888-8888-888888888888", "88888888-8888-4888-8888-888888888888"
	tooMany := payload
	tooMany.Records = append(append([]PersonalDataRecord{}, payload.Records...), extra)
	if _, err := MarshalPersonalData(selection, append(items, PersonalDataItem{ID: extra.ItemID, Original: extra.SelectedOriginal}), tooMany); !errors.Is(err, ErrValidation) {
		t.Fatal("record bound", err)
	}
	for i := range payload.Records {
		payload.Records[i].Name = strings.Repeat("क", 200)
		payload.Records[i].CourseTitle = strings.Repeat("क", 200)
		payload.Records[i].BatchTitle = strings.Repeat("क", 200)
	}
	oversized, err := json.Marshal(payload)
	if err != nil || len(oversized) <= MaxPersonalDataBytes {
		t.Fatal("byte bound fixture not reached", len(oversized), err)
	}
	if _, err := MarshalPersonalData(selection, items, payload); !errors.Is(err, ErrValidation) {
		t.Fatal("body byte bound", err)
	}
	if _, err := ParsePersonalData(oversized, selection, items); !errors.Is(err, ErrValidation) {
		t.Fatal("decoder byte bound", err)
	}
}
