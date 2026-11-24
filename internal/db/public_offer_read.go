package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/offers"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/jackc/pgx/v5"
)

type publicOfferOriginals struct {
	classes []string
	changes map[string]scheduleMutation
	results map[string]scheduleResult
	held    bool
}

// The caller supplies a verified complete history, never a paginated class list.
func publicOfferHistory(h liveHistory, b offers.Binding) (publicOfferOriginals, error) {
	out := publicOfferOriginals{changes: map[string]scheduleMutation{}, results: map[string]scheduleResult{}}
	all := map[string]scheduleMutation{}
	ids := map[string]bool{}
	if h.Epoch <= 0 || h.Revision <= 0 || len(h.Operations) > 500 {
		return out, offers.ErrUnavailable
	}
	for _, o := range h.Operations {
		if o.Epoch != h.Epoch || o.State != "confirmed" {
			return out, offers.ErrUnavailable
		}
		switch o.Kind {
		case "host_change", "host_facts", "host_readiness", "schedule_change", "schedule_dispatch", "schedule_result",
			"permit_issue", "permit_consume", "webhook_apply", "teaching_change", "recording_alert":
		default:
			return out, offers.ErrUnavailable
		}
		if _, err := operationAuthority(o); err != nil {
			return out, offers.ErrUnavailable
		}
		if o.Kind != "schedule_change" {
			continue
		}
		var in liveIntent
		var m scheduleMutation
		if json.Unmarshal(o.Intent, &in) != nil || json.Unmarshal(in.Request, &m) != nil ||
			!bytes.Equal(in.Request, scheduleJSON(m)) || m.Work.OperationID != o.ID ||
			m.Change.OperationID != o.ID || m.Work.ClassID != o.ResourceID || o.ResourceKind != "class" ||
			m.Work.Authority != in.Authority || scheduling.ValidateChange(m.Change) != nil ||
			!canonicalID(m.CourseID) || !canonicalID(m.BatchID) {
			return out, offers.ErrUnavailable
		}
		if _, duplicate := all[o.ID]; duplicate {
			return out, offers.ErrUnavailable
		}
		all[o.ID] = m
		if m.BatchID != b.BatchID {
			continue
		}
		if m.CourseID != b.CourseID {
			return out, offers.ErrUnavailable
		}
		if scheduleRejected(o) {
			continue
		}
		if scheduleApplied(o, m) != nil {
			return out, offers.ErrUnavailable
		}
		out.changes[o.ID] = m
		ids[m.Work.ClassID] = true
		if m.Source != nil {
			c := m.Source.Class
			if !canonicalID(c.ID) || c.BatchID != b.BatchID || c.CourseID != b.CourseID {
				return out, offers.ErrUnavailable
			}
			ids[c.ID] = true
		}
	}
	for _, o := range h.Operations {
		if (o.Kind == "permit_issue" || o.Kind == "permit_consume") && !scheduleRejected(o) {
			var in liveIntent
			var work live.CredentialWork
			if json.Unmarshal(o.Intent, &in) != nil {
				return out, offers.ErrUnavailable
			}
			if o.Kind == "permit_issue" {
				var allocation permitAllocation
				if json.Unmarshal(in.Request, &allocation) != nil || !bytes.Equal(in.Request, scheduleJSON(allocation)) {
					return out, offers.ErrUnavailable
				}
				work = allocation.Work
			} else if json.Unmarshal(in.Request, &work) != nil || !bytes.Equal(in.Request, scheduleJSON(work)) {
				return out, offers.ErrUnavailable
			}
			if !canonicalID(work.ClassID) || o.ResourceKind != "permit" || o.ResourceID != work.PermitID ||
				(work.Purpose != "join" && work.Purpose != "start") || (ids[work.ClassID] && work.Purpose == "start") {
				return out, offers.ErrUnavailable
			}
		}
		if o.Kind == "schedule_result" {
			var in liveIntent
			var r scheduleResult
			if json.Unmarshal(o.Intent, &in) != nil || json.Unmarshal(in.Request, &r) != nil ||
				!bytes.Equal(in.Request, scheduleJSON(r)) {
				return out, offers.ErrUnavailable
			}
			m, found := all[r.RequestID]
			if !found || o.ID != scheduleKey("result", r.RequestID, r) || o.ResourceKind != "class" ||
				o.ResourceID != m.Work.ClassID || in.Authority != m.Work.Authority {
				return out, offers.ErrUnavailable
			}
			if m.BatchID != b.BatchID || scheduleRejected(o) {
				continue
			}
			if _, found := out.changes[r.RequestID]; !found ||
				scheduleApplied(o, r) != nil || validateScheduleResult(m.Work, r.Result, r.Result.ObservedAt) != nil {
				return out, offers.ErrUnavailable
			}
			out.results[o.ID] = r
			if r.Result.Outcome == "held" || r.Result.Outcome == "unknown" {
				out.held = true
			}
			continue
		}
		if o.Kind == "webhook_apply" && !scheduleRejected(o) {
			var event liveAppliedEvent
			data, err := decodeLive(o)
			if err != nil || json.Unmarshal(data, &event) != nil || !canonicalID(event.ClassID) {
				return out, offers.ErrUnavailable
			}
			if ids[event.ClassID] {
				return out, offers.ErrUnavailable
			}
		}
		if ids[o.ResourceID] && o.ResourceKind == "class" && o.Kind != "schedule_change" &&
			o.Kind != "schedule_dispatch" && !scheduleRejected(o) {
			return out, offers.ErrUnavailable
		}
	}
	for id := range ids {
		out.classes = append(out.classes, id)
	}
	sort.Strings(out.classes)
	if len(out.classes) == 0 || len(out.classes) > 500 {
		return out, offers.ErrUnavailable
	}
	return out, nil
}

func publicOfferInventory(expected, got []string) bool {
	if len(expected) == 0 || len(expected) != len(got) || len(got) > 500 {
		return false
	}
	for i, id := range expected {
		if !canonicalID(id) || id != got[i] || i > 0 && id <= expected[i-1] {
			return false
		}
	}
	return true
}

func publicOfferBatchOriginal(h securityHistory, b catalog.StaffBatch) error {
	var original catalog.StaffBatch
	var latest, revision uint64
	for _, record := range h.Records {
		if record.Stage != "applied" {
			continue
		}
		var receipt struct {
			Result operationResult `json:"result"`
		}
		if json.Unmarshal(record.Body, &receipt) != nil {
			return offers.ErrUnavailable
		}
		r := receipt.Result
		var scope struct {
			BatchID string `json:"batch_id"`
		}
		if json.Unmarshal(r.Catalogue, &scope) == nil && r.Error == "" && scope.BatchID == b.ID && r.Revision > revision {
			revision = r.Revision
		}
		if r.Error != "" || r.ResourceType != "batch" || r.ResourceID != b.ID {
			continue
		}
		var evidence struct {
			Resource catalog.StaffBatch `json:"resource"`
			CourseID string             `json:"course_id"`
			Revision uint64             `json:"revision"`
		}
		if json.Unmarshal(r.Catalogue, &evidence) != nil || evidence.Resource.ID != b.ID ||
			evidence.CourseID != b.CourseID || evidence.Resource.CourseID != b.CourseID ||
			evidence.Revision != r.Revision || evidence.Resource.Revision == 0 {
			return offers.ErrUnavailable
		}
		if evidence.Resource.Revision == latest {
			return offers.ErrUnavailable
		}
		if evidence.Resource.Revision > latest {
			latest, original = evidence.Resource.Revision, evidence.Resource
		}
		if evidence.Resource.Revision > revision {
			revision = evidence.Resource.Revision
		}
	}
	// Price creation can increment the batch revision without changing its fields.
	original.Revision = b.Revision
	if latest == 0 || revision != b.Revision || !bytes.Equal(scheduleJSON(original), scheduleJSON(b)) {
		return offers.ErrUnavailable
	}
	return nil
}

func publicOfferCourseOriginal(h securityHistory, id string, revision uint64, published bool) bool {
	var latest, current uint64
	var value bool
	for _, record := range h.Records {
		if record.Stage != "applied" {
			continue
		}
		var receipt struct {
			Result operationResult `json:"result"`
		}
		if json.Unmarshal(record.Body, &receipt) != nil {
			return false
		}
		r := receipt.Result
		var scope struct {
			CourseID string `json:"course_id"`
			BatchID  string `json:"batch_id"`
		}
		if json.Unmarshal(r.Catalogue, &scope) == nil && r.Error == "" && scope.CourseID == id && scope.BatchID == "" && r.Revision > current {
			current = r.Revision
		}
		if record.Kind != "catalogue_course_create" && record.Kind != "catalogue_course_edit" && record.Kind != "catalogue_course_publication" {
			continue
		}
		if r.Error != "" || r.ResourceType != "course" || r.ResourceID != id {
			continue
		}
		var evidence struct {
			Resource struct {
				ID        string `json:"id"`
				Published bool   `json:"published"`
			} `json:"resource"`
			CourseID string `json:"course_id"`
			Revision uint64 `json:"revision"`
		}
		if json.Unmarshal(r.Catalogue, &evidence) != nil || evidence.CourseID != id ||
			evidence.Resource.ID != id || evidence.Revision != r.Revision || r.Revision == 0 || r.Revision > revision {
			return false
		}
		if r.Revision > latest {
			latest, value = r.Revision, evidence.Resource.Published
		}
	}
	return latest != 0 && current == revision && value == published
}

func publicOfferCatalogue(ctx context.Context, tx pgx.Tx, p liveProof, want offers.Binding) (offers.Snapshot, error) {
	var out offers.Snapshot
	var b catalog.StaffBatch
	var courseRevision uint64
	var coursePublished bool
	err := tx.QueryRow(ctx, `SELECT b.id,b.course_id,b.title,b.starts_at,b.ends_at,b.sales_open_at,b.sales_close_at,
 b.schedule_disclosure,b.schedule_approval_ref,b.price_version_id,b.policy_version_id,b.published,b.revision,
 b.has_held_classes,c.revision,c.published FROM app.batches b JOIN app.courses c ON c.id=b.course_id
 WHERE b.id=$1 AND c.id=$2 FOR SHARE OF b,c`, want.BatchID, want.CourseID).Scan(
		&b.ID, &b.CourseID, &b.Title, &b.StartsAt, &b.EndsAt, &b.SalesOpenAt, &b.SalesCloseAt,
		&b.ScheduleDisclosure, &b.ScheduleApprovalRef, &b.PriceVersionID, &b.PolicyVersionID,
		&b.Published, &b.Revision, &out.HasHeldClasses, &courseRevision, &coursePublished)
	if err != nil {
		return out, err
	}
	if b.PriceVersionID == nil || b.PolicyVersionID == nil {
		return out, offers.ErrUnavailable
	}
	out.Binding = offers.Binding{CourseID: b.CourseID, BatchID: b.ID, PriceVersionID: *b.PriceVersionID,
		PolicyVersionID: *b.PolicyVersionID, CourseRevision: courseRevision, BatchRevision: b.Revision}
	if out.Binding != want || publicOfferBatchOriginal(p.Security, b) != nil ||
		!publicOfferCourseOriginal(p.Security, b.CourseID, courseRevision, coursePublished) {
		return offers.Snapshot{}, offers.ErrUnavailable
	}
	var visible bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.public_batches WHERE id=$1 AND course_id=$2 AND price_version_id=$3 AND policy_version_id=$4)",
		b.ID, b.CourseID, *b.PriceVersionID, *b.PolicyVersionID).Scan(&visible); err != nil {
		return out, err
	}
	if !visible {
		return out, offers.ErrUnavailable
	}
	out.CoursePublished, out.BatchPublished = coursePublished, b.Published
	out.FirstClassAt, out.SalesOpenAt, out.SalesCloseAt = b.StartsAt, b.SalesOpenAt, b.SalesCloseAt
	return out, nil
}

func (s *LiveStore) publicOfferAt(ctx context.Context, tx pgx.Tx, p liveProof, b offers.Binding) (offers.Snapshot, error) {
	if err := s.checkProof(ctx, tx, p); err != nil {
		return offers.Snapshot{}, err
	}
	out, err := publicOfferCatalogue(ctx, tx, p, b)
	if err != nil {
		return offers.Snapshot{}, err
	}
	original, err := publicOfferHistory(p.History, b)
	if err != nil {
		return offers.Snapshot{}, err
	}
	rows, err := tx.Query(ctx, "SELECT id FROM app.classes WHERE batch_id=$1 ORDER BY id LIMIT 501", b.BatchID)
	if err != nil {
		return offers.Snapshot{}, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return offers.Snapshot{}, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return offers.Snapshot{}, err
	}
	if !publicOfferInventory(original.classes, ids) {
		return offers.Snapshot{}, offers.ErrUnavailable
	}
	for id, m := range original.changes {
		r, err := scheduleRequestAt(ctx, tx, id)
		if err != nil || !bytes.Equal(scheduleJSON(r.Mutation), scheduleJSON(m)) {
			return offers.Snapshot{}, offers.ErrUnavailable
		}
	}
	for id, r := range original.results {
		var request string
		var raw []byte
		if err := tx.QueryRow(ctx, "SELECT request_id,body FROM app.schedule_results WHERE operation_id=$1", id).Scan(&request, &raw); err != nil || request != r.RequestID || !bytes.Equal(raw, scheduleJSON(r)) {
			return offers.Snapshot{}, offers.ErrUnavailable
		}
	}
	active := 0
	for _, id := range ids {
		c, err := s.scheduleClass(ctx, tx, id, false)
		if err != nil || c.Class.CourseID != b.CourseID || c.Class.BatchID != b.BatchID ||
			c.Class.OperationStatus != "confirmed" {
			return offers.Snapshot{}, offers.ErrUnavailable
		}
		switch c.Class.State {
		case scheduling.Canceled, scheduling.Replaced:
			continue
		case scheduling.Scheduled:
			active++
		default:
			return offers.Snapshot{}, offers.ErrUnavailable
		}
		if c.Class.StartsAt.IsZero() {
			return offers.Snapshot{}, offers.ErrUnavailable
		}
		if c.Class.StartsAt.Before(out.FirstClassAt) {
			out.FirstClassAt = c.Class.StartsAt
		}
	}
	if active == 0 {
		return offers.Snapshot{}, offers.ErrUnavailable
	}
	out.HasHeldClasses = out.HasHeldClasses || original.held
	if out.SalesCloseAt.After(out.FirstClassAt) {
		out.SalesCloseAt = out.FirstClassAt
	}
	if err := s.checkProof(ctx, tx, p); err != nil {
		return offers.Snapshot{}, err
	}
	out.ObservedAt, err = scheduleClock(ctx, tx)
	if err != nil {
		return offers.Snapshot{}, err
	}
	out.ValidUntil, _ = ctx.Deadline()
	return out, nil
}

// This read grants no checkout authority and must not be cached as a publication lease.
func (s *LiveStore) PublicOfferSnapshot(parent context.Context, b offers.Binding) (offers.Snapshot, error) {
	if parent == nil || s == nil || s.pool == nil || s.accounts == nil || s.journal == nil ||
		!canonicalID(b.CourseID) || !canonicalID(b.BatchID) || !canonicalID(b.PriceVersionID) ||
		!canonicalID(b.PolicyVersionID) || b.CourseRevision == 0 || b.BatchRevision == 0 {
		return offers.Snapshot{}, offers.ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return offers.Snapshot{}, fmt.Errorf("verify public offer history: %w", errors.Join(offers.ErrUnavailable, err))
	}
	out, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (offers.Snapshot, error) {
		return s.publicOfferAt(ctx, tx, p, b)
	})
	if err != nil {
		return offers.Snapshot{}, fmt.Errorf("read guarded public offer: %w", errors.Join(offers.ErrUnavailable, err))
	}
	if err := ctx.Err(); err != nil {
		return offers.Snapshot{}, err
	}
	if !time.Now().Before(out.ValidUntil) {
		return offers.Snapshot{}, offers.ErrUnavailable
	}
	return out, nil
}
