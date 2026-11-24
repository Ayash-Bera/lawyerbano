package db

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/offers"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
)

const offerCourse = "10000000-0000-4000-8000-000000000001"
const offerBatch = "10000000-0000-4000-8000-000000000002"
const offerClass = "10000000-0000-4000-8000-000000000003"
const offerActor = "10000000-0000-4000-8000-000000000004"

func publicOfferOperation(id, kind, resource string, request any) liveOperation {
	raw := scheduleJSON(request)
	a := live.Authority{AccountID: offerActor, Issuer: "https://issuer.example.test", Subject: "local-subject"}
	o := liveOperation{ID: id, Kind: kind, ActorID: a.AccountID, ResourceKind: "class", ResourceID: resource, State: "confirmed", Epoch: 1}
	o.Hash = hashBytes(append([]byte(kind+"|"+a.AccountID+"|class|"+resource+"|"), raw...))
	o.Intent = scheduleJSON(liveIntent{Epoch: o.Epoch, OperationID: id, Kind: kind, ActorID: a.AccountID,
		ResourceKind: o.ResourceKind, ResourceID: resource, RequestHash: hex.EncodeToString(o.Hash), Authority: a, Request: raw})
	o.Result = scheduleJSON(liveResult{Data: raw})
	return o
}

func publicOfferHistoryFixture() (liveHistory, offers.Binding, scheduleMutation) {
	start := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	proposal := scheduling.Proposal{Title: "Synthetic public class", StartsAt: start, EndsAt: start.Add(time.Hour), HostAccountID: offerActor, InstructorID: offerActor}
	a := live.Authority{AccountID: offerActor, Issuer: "https://issuer.example.test", Subject: "local-subject"}
	m := scheduleMutation{CourseID: offerCourse, BatchID: offerBatch,
		Change: scheduling.Change{OperationID: offerClass, Kind: "create", BatchID: offerBatch, Proposal: proposal, Reason: "Synthetic schedule"},
		Work:   scheduling.Work{OperationID: offerClass, ClassID: offerClass, ClassRevision: 1, Kind: "create", Proposal: proposal, Authority: a}}
	o := publicOfferOperation(offerClass, "schedule_change", offerClass, m)
	return liveHistory{Epoch: 1, Revision: 1, Operations: []liveOperation{o}},
		offers.Binding{CourseID: offerCourse, BatchID: offerBatch}, m
}

func TestPublicOfferOriginalClassInventory(t *testing.T) {
	h, b, _ := publicOfferHistoryFixture()
	got, err := publicOfferHistory(h, b)
	if err != nil || len(got.classes) != 1 || got.classes[0] != offerClass || got.held {
		t.Fatalf("complete original class: %+v %v", got, err)
	}
	for _, tc := range []struct {
		name   string
		change func(*liveHistory)
	}{
		{"pending", func(h *liveHistory) { h.Operations[0].State = "applied" }},
		{"changed epoch", func(h *liveHistory) { h.Epoch++ }},
		{"missing original", func(h *liveHistory) { h.Operations = nil }},
		{"duplicate original", func(h *liveHistory) { h.Operations = append(h.Operations, h.Operations[0]) }},
		{"missing result", func(h *liveHistory) { h.Operations[0].Result = nil }},
		{"changed request hash", func(h *liveHistory) { h.Operations[0].Hash = []byte("changed") }},
		{"rejected only class", func(h *liveHistory) { h.Operations[0].Result = scheduleJSON(liveResult{Error: "operation_aborted"}) }},
		{"other live activity", func(h *liveHistory) {
			h.Operations = append(h.Operations, publicOfferOperation("10000000-0000-4000-8000-000000000005", "teaching_change", offerClass, struct{}{}))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, b, _ := publicOfferHistoryFixture()
			tc.change(&h)
			if _, err := publicOfferHistory(h, b); !errors.Is(err, offers.ErrUnavailable) {
				t.Fatalf("unsafe inventory accepted: %v", err)
			}
		})
	}
}

func TestPublicOfferRetainsHistoricalRefusal(t *testing.T) {
	for _, outcome := range []string{"held", "unknown"} {
		t.Run(outcome, func(t *testing.T) {
			h, b, m := publicOfferHistoryFixture()
			r := scheduleResult{RequestID: m.Work.OperationID, Result: scheduling.Result{Outcome: outcome, ObservedAt: m.Work.Proposal.StartsAt.Add(-time.Hour)}}
			r.Result.ReasonCode = "provider_uncertain"
			if outcome == "held" {
				r.Result.ReasonCode = "provider_active"
			}
			id := scheduleKey("result", r.RequestID, r)
			h.Operations = append(h.Operations, publicOfferOperation(id, "schedule_result", offerClass, r))
			got, err := publicOfferHistory(h, b)
			if err != nil || !got.held || len(got.results) != 1 {
				t.Fatalf("historical refusal lost: %+v %v", got, err)
			}
			h.Operations = h.Operations[1:]
			if _, err := publicOfferHistory(h, b); !errors.Is(err, offers.ErrUnavailable) {
				t.Fatal("orphaned result accepted")
			}
		})
	}
	h, b, m := publicOfferHistoryFixture()
	m.Work.OperationID = "10000000-0000-4000-8000-000000000006"
	m.Work.ClassID = m.Work.OperationID
	m.Change.OperationID, m.Change.Kind, m.Change.ClassID, m.Change.ExpectedRevision = m.Work.OperationID, "replace", offerClass, 1
	m.Source = &scheduling.ClassAccess{Class: scheduling.Class{ID: offerClass, CourseID: offerCourse, BatchID: offerBatch}}
	h.Operations = append(h.Operations, publicOfferOperation(m.Work.OperationID, "schedule_change", m.Work.ClassID, m))
	got, err := publicOfferHistory(h, b)
	if err != nil || len(got.classes) != 2 || got.classes[0] != offerClass {
		t.Fatalf("replaced class omitted: %+v %v", got, err)
	}
}

func TestPublicOfferInventoryRejectsProjectionLoss(t *testing.T) {
	second := "10000000-0000-4000-8000-000000000006"
	want := []string{offerClass, second}
	for _, tc := range []struct {
		name     string
		got      []string
		accepted bool
	}{
		{"complete", []string{offerClass, second}, true},
		{"missing", []string{second}, false},
		{"extra", []string{offerClass, second, offerActor}, false},
		{"duplicate", []string{offerClass, offerClass}, false},
		{"reordered", []string{second, offerClass}, false},
		{"empty", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if publicOfferInventory(want, tc.got) != tc.accepted {
				t.Fatal("incorrect original versus projection comparison")
			}
		})
	}
}

func publicOfferBatchEvidence(b catalog.StaffBatch) recovery.Evidence {
	raw := scheduleJSON(struct {
		Resource catalog.StaffBatch `json:"resource"`
		CourseID string             `json:"course_id"`
		Revision uint64             `json:"revision"`
	}{b, b.CourseID, b.Revision})
	return recovery.Evidence{Kind: "catalogue_batch_publication", Stage: "applied", Body: scheduleJSON(struct {
		Result operationResult `json:"result"`
	}{operationResult{ResourceType: "batch", ResourceID: b.ID, Revision: b.Revision, Catalogue: raw}})}
}

func TestPublicOfferBatchUsesOriginalPublication(t *testing.T) {
	start := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	price, policy := offerClass, offerActor
	b := catalog.StaffBatch{ID: offerBatch, CourseID: offerCourse, Title: "Synthetic batch", StartsAt: start,
		SalesOpenAt: start.Add(-2 * time.Hour), SalesCloseAt: start.Add(-time.Hour), Published: true, Revision: 3,
		PriceVersionID: &price, PolicyVersionID: &policy, ScheduleDisclosure: "Synthetic schedule", ScheduleApprovalRef: "local-fixture"}
	h := securityHistory{Records: []recovery.Evidence{publicOfferBatchEvidence(b)}}
	for _, tc := range []struct {
		name     string
		change   func(*catalog.StaffBatch)
		accepted bool
	}{
		{"unchanged", func(*catalog.StaffBatch) {}, true},
		{"unrecorded later revision", func(b *catalog.StaffBatch) { b.Revision++ }, false},
		{"changed start", func(b *catalog.StaffBatch) { b.StartsAt = b.StartsAt.Add(time.Hour) }, false},
		{"changed cutoff", func(b *catalog.StaffBatch) { b.SalesCloseAt = b.SalesCloseAt.Add(time.Hour) }, false},
		{"changed policy", func(b *catalog.StaffBatch) { b.PolicyVersionID = &price }, false},
		{"publication rollback", func(b *catalog.StaffBatch) { b.Published = false }, false},
		{"revision rollback", func(b *catalog.StaffBatch) { b.Revision-- }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := b
			tc.change(&got)
			if (publicOfferBatchOriginal(h, got) == nil) != tc.accepted {
				t.Fatal("publication original mismatch")
			}
		})
	}
	if publicOfferBatchOriginal(securityHistory{}, b) == nil {
		t.Fatal("missing publication receipt accepted")
	}
	priceReceipt := recovery.Evidence{Kind: "catalogue_price_create", Stage: "applied", Body: scheduleJSON(struct {
		Result operationResult `json:"result"`
	}{operationResult{ResourceType: "price", ResourceID: price, Revision: 4, Catalogue: json.RawMessage(`{"batch_id":"` + b.ID + `"}`)}})}
	h.Records = append(h.Records, priceReceipt)
	b.Revision = 4
	if publicOfferBatchOriginal(h, b) != nil {
		t.Fatal("recorded price-only batch revision refused")
	}
}

func TestPublicOfferStartPermitAndFutureKinds(t *testing.T) {
	for _, purpose := range []string{"join", "start"} {
		t.Run(purpose, func(t *testing.T) {
			h, b, _ := publicOfferHistoryFixture()
			id := "10000000-0000-4000-8000-000000000005"
			a := permitAllocation{Work: live.CredentialWork{PermitID: id, ClassID: offerClass, Purpose: purpose}}
			o := publicOfferOperation(id, "permit_issue", id, a)
			o.ResourceKind = "permit"
			var in liveIntent
			_ = json.Unmarshal(o.Intent, &in)
			in.ResourceKind = "permit"
			o.Hash = hashBytes(append([]byte(o.Kind+"|"+o.ActorID+"|permit|"+id+"|"), in.Request...))
			in.RequestHash = hex.EncodeToString(o.Hash)
			o.Intent = scheduleJSON(in)
			h.Operations = append(h.Operations, o)
			_, err := publicOfferHistory(h, b)
			if (err == nil) != (purpose == "join") {
				t.Fatalf("permit purpose decision: %v", err)
			}
		})
	}
	h, b, _ := publicOfferHistoryFixture()
	h.Operations = append(h.Operations, publicOfferOperation(offerActor, "future_command", offerActor, struct{}{}))
	if _, err := publicOfferHistory(h, b); !errors.Is(err, offers.ErrUnavailable) {
		t.Fatal("unknown command silently excluded from original inventory")
	}
}

func TestPublicOfferCourseWithdrawalAndDependencies(t *testing.T) {
	record := func(revision uint64, published bool) recovery.Evidence {
		resource := map[string]any{"id": offerCourse, "published": published}
		raw, _ := json.Marshal(map[string]any{"resource": resource, "course_id": offerCourse, "revision": revision})
		return recovery.Evidence{Kind: "catalogue_course_publication", Stage: "applied", Body: scheduleJSON(struct {
			Result operationResult `json:"result"`
		}{operationResult{ResourceType: "course", ResourceID: offerCourse, Revision: revision, Catalogue: raw}})}
	}
	h := securityHistory{Records: []recovery.Evidence{record(2, true), record(4, false)}}
	if publicOfferCourseOriginal(h, offerCourse, 4, true) || publicOfferCourseOriginal(h, offerCourse, 2, true) ||
		!publicOfferCourseOriginal(h, offerCourse, 4, false) || publicOfferCourseOriginal(securityHistory{}, offerCourse, 4, true) {
		t.Fatal("withdrawal or missing original accepted")
	}
	for _, store := range []*LiveStore{nil, {}} {
		if _, err := store.PublicOfferSnapshot(context.Background(), offers.Binding{}); !errors.Is(err, offers.ErrUnavailable) {
			t.Fatal("missing current reader dependencies accepted")
		}
	}
}
