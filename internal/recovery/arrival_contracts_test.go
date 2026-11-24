package recovery

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestArrivalGenerationCanonicalBoundary(t *testing.T) {
	for _, value := range []string{"1", "9007199254740991"} {
		if _, err := ParseCommandGeneration(value); err != nil {
			t.Fatal(value, err)
		}
	}
	for _, value := range []string{"", "0", "01", "+1", " 1", "1 ", "1.0", "1e0", "9007199254740992", "-1"} {
		if _, err := ParseCommandGeneration(value); err == nil {
			t.Fatal("accepted generation", value)
		}
	}
}

func arrivalTestRequest() AttendanceCommandRequestV2 {
	body := `{"reason":"original"}`
	return AttendanceCommandRequestV2{Version: 2, ActorID: "10000000-0000-4000-8000-000000000001", Channel: AttendanceReview, OperationID: "10000000-0000-4000-8000-000000000002", ClassID: "10000000-0000-4000-8000-000000000003", Kind: "review", ChannelGeneration: 1, RequestSHA256: DigestBytes([]byte(body)), RequestBody: body}
}

func TestAttendanceRegistrationExactBodyAssociation(t *testing.T) {
	want := arrivalTestRequest()
	raw, _ := json.Marshal(want)
	got, err := DecodeAttendanceCommandRequestV2(raw)
	if err != nil || got != want {
		t.Fatal("original", err)
	}
	for _, mutate := range []func(*AttendanceCommandRequestV2){
		func(v *AttendanceCommandRequestV2) { v.RequestBody += " " },
		func(v *AttendanceCommandRequestV2) { v.Channel = AttendanceManage },
		func(v *AttendanceCommandRequestV2) { v.Kind = "unknown" },
		func(v *AttendanceCommandRequestV2) { v.ChannelGeneration = 0 },
		func(v *AttendanceCommandRequestV2) { v.RequestBody = strings.Repeat("x", (16<<10)+1) },
	} {
		v := want
		mutate(&v)
		body, _ := json.Marshal(v)
		if _, err := DecodeAttendanceCommandRequestV2(body); err == nil {
			t.Fatal("accepted substituted registration")
		}
	}
	for _, body := range [][]byte{append([]byte(" "), raw...), bytes.Replace(raw, []byte(`"version":2`), []byte(`"version":2,"version":2`), 1), bytes.Replace(raw, []byte(`"version":2`), []byte(`"version":2,"unknown":1`), 1)} {
		if _, err := DecodeAttendanceCommandRequestV2(body); err == nil {
			t.Fatal("noncanonical registration")
		}
	}
}

func arrivalTestContinuation() ArrivalContinuation {
	now := time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC)
	return ArrivalContinuation{Version: 1, TraversalID: "10000000-0000-4000-8000-000000000004", ActorID: "10000000-0000-4000-8000-000000000001", SessionID: "10000000-0000-4000-8000-000000000005", SessionGeneration: 1, Channel: AttendanceReview, Generation: 1, Head: ArrivalHead{Kind: "initial"}, Cut: ArrivalCut{VerificationEpoch: 1, DomainRevision: 1, HistorySHA256: strings.Repeat("a", 64)}, Total: 500, NextOffset: 1, PageOrdinal: 1, IssuedAt: now, ExpiresAt: now.Add(30 * time.Second)}
}

func TestArrivalContinuationAuthenticatesOriginalTraversal(t *testing.T) {
	codec, err := NewArrivalContinuationCodec("local", bytes.Repeat([]byte{9}, 32))
	if err != nil {
		t.Fatal(err)
	}
	want := arrivalTestContinuation()
	token, err := codec.Seal(want, want.IssuedAt)
	if err != nil || len(token) > 2048 {
		t.Fatal("seal", err)
	}
	got, err := codec.Open(token, want.IssuedAt.Add(time.Second))
	if err != nil || got != want {
		t.Fatal("read", err)
	}
	other, _ := NewArrivalContinuationCodec("other", bytes.Repeat([]byte{9}, 32))
	if _, err := other.Open(token, want.IssuedAt); err == nil {
		t.Fatal("environment substitution")
	}
	if _, err := codec.Open(token, want.ExpiresAt); err == nil {
		t.Fatal("expired traversal")
	}
	mutated := []byte(token)
	mutated[len(mutated)/2] ^= 1
	if _, err := codec.Open(string(mutated), want.IssuedAt); err == nil {
		t.Fatal("tamper")
	}
	for _, mutate := range []func(*ArrivalContinuation){
		func(v *ArrivalContinuation) { v.ExpiresAt = v.ExpiresAt.Add(time.Millisecond) },
		func(v *ArrivalContinuation) { v.NextOffset = 0 },
		func(v *ArrivalContinuation) { v.NextOffset = 501 },
		func(v *ArrivalContinuation) { v.PageOrdinal = 2 },
		func(v *ArrivalContinuation) { v.Channel = "dynamic" },
		func(v *ArrivalContinuation) { v.SessionGeneration = 0 },
		func(v *ArrivalContinuation) { v.Head = ArrivalHead{Kind: "initial", Journal: &ArrivalJournalRef{}} },
	} {
		v := want
		mutate(&v)
		if _, err := codec.Seal(v, want.IssuedAt); err == nil {
			t.Fatal("invalid continuation")
		}
	}
}

func TestArrivalPageRequiresPositiveCompleteProgress(t *testing.T) {
	for _, v := range []ArrivalPageProgress{{Total: 0, Offset: 0, Items: 0, NextOffset: 0, Complete: true}, {Total: 500, Offset: 499, Items: 1, NextOffset: 500, Complete: true}, {Total: 500, Offset: 0, Items: 1, NextOffset: 1, Complete: false}} {
		if err := v.Validate(1024); err != nil {
			t.Fatal(v, err)
		}
	}
	for _, v := range []ArrivalPageProgress{{Total: 1, Items: 0}, {Total: 500, Items: 33, NextOffset: 33}, {Total: 2, Items: 1, NextOffset: 2, Complete: true}, {Total: 2, Items: 1, NextOffset: 1, Complete: true}, {Total: 501, Items: 1, NextOffset: 1}} {
		if err := v.Validate(1024); err == nil {
			t.Fatal("partial/invalid page", v)
		}
	}
	if err := (ArrivalPageProgress{Complete: true}).Validate((256 << 10) + 1); err == nil {
		t.Fatal("oversized page")
	}
}
