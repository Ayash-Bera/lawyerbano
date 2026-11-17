package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/jackc/pgx/v5"
)

type LiveEventService struct {
	store *LiveStore
	inbox *LiveInbox
}

func NewLiveEventService(store *LiveStore, inbox *LiveInbox) *LiveEventService {
	return &LiveEventService{store: store, inbox: inbox}
}

func (s *LiveEventService) Process(ctx context.Context, receiptID string) error {
	if ctx == nil || !canonicalID(receiptID) {
		return live.ErrValidation
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if s == nil || s.store == nil || s.inbox == nil || s.inbox.accountID != s.store.options.ProviderAccountID {
		return live.ErrUnavailable
	}
	receipt, err := s.inbox.LoadLiveWebhook(ctx, receiptID)
	if err != nil {
		return scheduleError(err)
	}
	event, err := live.NormalizeWebhook(receipt)
	if err != nil {
		return scheduleError(err)
	}
	if !event.Supported {
		return nil
	}
	key, err := withTx(ctx, s.store.pool, func(ctx context.Context, tx pgx.Tx) (string, error) {
		chain, _, err := s.store.liveEventChainAt(ctx, tx, event)
		return chain.ID, err
	})
	if err != nil {
		return scheduleError(err)
	}
	p, err := s.store.proof(ctx, key, "")
	if err != nil {
		return scheduleError(err)
	}
	application, err := withTx(ctx, s.store.pool, func(ctx context.Context, tx pgx.Tx) (liveAppliedEvent, error) {
		if err := s.store.checkProof(ctx, tx, p); err != nil {
			return liveAppliedEvent{}, err
		}
		return s.store.liveEventBinding(ctx, tx, event, key)
	})
	if err != nil {
		return scheduleError(err)
	}
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		r, err := s.store.liveEventSchedule(ctx, tx, application)
		if err != nil {
			return live.Authority{}, err
		}
		m := r.Mutation
		if err = lockAnchors(ctx, tx, false, m.Work.Authority.AccountID, m.Owner.AccountID, m.Instructor.AccountID, m.Substitute.AccountID); err != nil {
			return live.Authority{}, err
		}
		if err = scheduleLocks(ctx, tx, "class:"+application.ClassID, "webhook:"+receiptID, "occurrence:"+event.AccountID+":"+event.OccurrenceID); err != nil {
			return live.Authority{}, err
		}
		if err = liveEventReceiptAt(ctx, tx, event, &receipt); err != nil {
			return live.Authority{}, err
		}
		fresh, err := s.store.liveEventBinding(ctx, tx, event, key)
		if err != nil {
			return live.Authority{}, err
		}
		if !bytes.Equal(scheduleJSON(fresh), scheduleJSON(application)) {
			return live.Authority{}, live.ErrRecovery
		}
		return m.Work.Authority, nil
	}
	r, err := withTx(ctx, s.store.pool, func(ctx context.Context, tx pgx.Tx) (scheduleRequest, error) {
		if err := s.store.checkProof(ctx, tx, p); err != nil {
			return scheduleRequest{}, err
		}
		return s.store.liveEventSchedule(ctx, tx, application)
	})
	if err != nil {
		return scheduleError(err)
	}
	_, err = s.store.critical(ctx, liveCommand{ID: key, Kind: "webhook_apply", ActorID: r.Mutation.Work.Authority.AccountID, ResourceKind: "webhook", ResourceID: receiptID, Payload: application}, auth, nil, func(context.Context, pgx.Tx) (any, error) { return application, nil })
	return scheduleError(err)
}

func liveEventKey(id string) string { return scheduleKey("webhook", id, id) }

type liveEvidenceChain struct {
	ID         string
	Operations []liveOperation
}

// Only an independently confirmed canonical no-apply abort permits the next deterministic key.
func liveEvidenceChainAt(ctx context.Context, tx pgx.Tx, base, kind, resourceKind, resourceID string) (liveEvidenceChain, error) {
	chain := liveEvidenceChain{ID: base, Operations: []liveOperation{}}
	var first live.Authority
	for range 16 {
		o, err := scanLive(tx.QueryRow(ctx, "SELECT "+liveColumns+" FROM app.live_operations WHERE id=$1", chain.ID))
		if errors.Is(err, pgx.ErrNoRows) {
			return chain, nil
		}
		if err != nil {
			return chain, err
		}
		authority, err := operationAuthority(o)
		if err != nil || o.Kind != kind || o.ResourceKind != resourceKind || o.ResourceID != resourceID {
			return chain, live.ErrRecovery
		}
		if len(chain.Operations) == 0 {
			first = authority
		} else if authority != first {
			return chain, live.ErrRecovery
		}
		chain.Operations = append(chain.Operations, o)
		if o.State != "confirmed" || !bytes.Equal(o.Result, []byte(`{"error":"operation_aborted"}`)) {
			return chain, nil
		}
		chain.ID = scheduleKey("evidence-successor", base, struct {
			ID             string
			Intent, Result []byte
		}{o.ID, hashBytes(o.Intent), hashBytes(o.Result)})
	}
	return chain, live.ErrRecovery
}

func (s *LiveStore) liveEventChainAt(ctx context.Context, tx pgx.Tx, event live.ProviderEvent) (liveEvidenceChain, *liveAppliedEvent, error) {
	chain, err := liveEvidenceChainAt(ctx, tx, liveEventKey(event.ReceiptID), "webhook_apply", "webhook", event.ReceiptID)
	if err != nil {
		return chain, nil, err
	}
	var frozen *liveAppliedEvent
	for _, o := range chain.Operations {
		var intent liveIntent
		var a liveAppliedEvent
		if json.Unmarshal(o.Intent, &intent) != nil || json.Unmarshal(intent.Request, &a) != nil || !bytes.Equal(intent.Request, scheduleJSON(a)) || !bytes.Equal(scheduleJSON(a.Event), scheduleJSON(event)) || frozen != nil && !bytes.Equal(scheduleJSON(*frozen), scheduleJSON(a)) {
			return chain, nil, live.ErrRecovery
		}
		r, err := s.liveEventSchedule(ctx, tx, a)
		authority, authorityErr := operationAuthority(o)
		if err != nil || authorityErr != nil || authority != r.Mutation.Work.Authority {
			return chain, nil, live.ErrRecovery
		}
		copy := a
		frozen = &copy
	}
	return chain, frozen, nil
}

func liveEventReceiptAt(ctx context.Context, tx pgx.Tx, event live.ProviderEvent, want *live.WebhookReceipt) error {
	var r live.WebhookReceipt
	var hash []byte
	query := "SELECT id,account_id,event,event_at,signature_at,received_at,body_hash FROM app.live_webhook_receipts WHERE id=$1"
	if want != nil {
		query += " FOR SHARE"
	}
	err := tx.QueryRow(ctx, query, event.ReceiptID).Scan(&r.ID, &r.AccountID, &r.Event, &r.EventAt, &r.SignatureAt, &r.ReceivedAt, &hash)
	if err != nil {
		return live.ErrRecovery
	}
	if r.AccountID != event.AccountID || r.Event != event.Event || !r.EventAt.Equal(event.EventAt) || len(hash) != 32 {
		return live.ErrRecovery
	}
	if want != nil && (want.ID != r.ID || want.AccountID != r.AccountID || want.Event != r.Event || !want.EventAt.Equal(r.EventAt) || !want.SignatureAt.Equal(r.SignatureAt) || !want.ReceivedAt.Equal(r.ReceivedAt) || !bytes.Equal(want.Digest[:], hash)) {
		return live.ErrRecovery
	}
	return nil
}

// Historical schedule proof attributes evidence without renewing the original actor's authority.
func (s *LiveStore) liveEventSchedule(ctx context.Context, tx pgx.Tx, a liveAppliedEvent) (scheduleRequest, error) {
	var request string
	var raw []byte
	if err := tx.QueryRow(ctx, "SELECT request_id,body FROM app.class_revisions WHERE class_id=$1 AND revision=$2", a.ClassID, a.ClassRevision).Scan(&request, &raw); err != nil {
		return scheduleRequest{}, live.ErrRecovery
	}
	r, err := scheduleRequestAt(ctx, tx, request)
	if err != nil {
		return r, err
	}
	w := r.Mutation.Work
	if w.ClassID != a.ClassID || w.ClassRevision != a.ClassRevision || r.Operation.State != "confirmed" || scheduleApplied(r.Operation, r.Mutation) != nil || !bytes.Equal(raw, scheduleJSON(r.Mutation)) {
		return r, live.ErrRecovery
	}
	op, body, err := scheduleResultHead(ctx, tx, r)
	if err != nil || body == nil || op.State != "confirmed" || scheduleApplied(op, body) != nil || body.Result.Outcome != "scheduled" {
		return r, live.ErrRecovery
	}
	var saved []byte
	var savedRequest string
	if err = tx.QueryRow(ctx, "SELECT request_id,body FROM app.schedule_results WHERE operation_id=$1", op.ID).Scan(&savedRequest, &saved); err != nil || savedRequest != request || !bytes.Equal(saved, scheduleJSON(body)) {
		return r, live.ErrRecovery
	}
	e := a.Event
	if e.AccountID != s.options.ProviderAccountID || body.Result.Meeting.ID != e.MeetingID || w.ProviderOwnerID != e.OwnerID || body.Result.Meeting.OwnerID != e.OwnerID || !e.Supported || !canonicalID(e.ReceiptID) || e.OccurrenceID == "" {
		return r, live.ErrRecovery
	}
	if validateScheduleResult(w, body.Result, body.Result.ObservedAt) != nil {
		return r, live.ErrRecovery
	}
	if e.StartedAt != nil {
		start, end, err := scheduling.Occupancy(w.Proposal)
		if err != nil || e.StartedAt.Before(start) || !e.StartedAt.Before(end) {
			return r, live.ErrRecovery
		}
	}
	return r, nil
}

func (s *LiveStore) liveEventRecords(ctx context.Context, tx pgx.Tx, own string) ([]liveAppliedEvent, error) {
	rows, err := tx.Query(ctx, "SELECT "+liveColumns+" FROM app.live_operations WHERE kind='webhook_apply' ORDER BY id LIMIT 501")
	if err != nil {
		return nil, err
	}
	ops := []liveOperation{}
	for rows.Next() {
		o, e := scanLive(rows)
		if e != nil {
			rows.Close()
			return nil, e
		}
		ops = append(ops, o)
	}
	rows.Close()
	if rows.Err() != nil {
		return nil, rows.Err()
	}
	if len(ops) > 500 {
		return nil, live.ErrRecovery
	}
	out := []liveAppliedEvent{}
	for _, o := range ops {
		if o.ID == own {
			continue
		}
		if o.State != "confirmed" {
			return nil, live.ErrRecovery
		}
		if scheduleRejected(o) {
			continue
		}
		data, e := decodeLive(o)
		if e != nil {
			return nil, live.ErrRecovery
		}
		var a liveAppliedEvent
		if json.Unmarshal(data, &a) != nil || !bytes.Equal(data, scheduleJSON(a)) || !canonicalID(a.ClassID) || a.ClassRevision == 0 {
			return nil, live.ErrRecovery
		}
		chain, frozen, e := s.liveEventChainAt(ctx, tx, a.Event)
		if e != nil || chain.ID != o.ID || frozen == nil || !bytes.Equal(data, scheduleJSON(*frozen)) {
			return nil, live.ErrRecovery
		}
		_, authority, e := scheduleOperation(ctx, tx, o.ID, "webhook_apply", "webhook", a.Event.ReceiptID, a)
		if e != nil {
			return nil, e
		}
		r, e := s.liveEventSchedule(ctx, tx, a)
		if e != nil || authority != r.Mutation.Work.Authority {
			return nil, live.ErrRecovery
		}
		if e = liveEventReceiptAt(ctx, tx, a.Event, nil); e != nil {
			return nil, e
		}
		out = append(out, a)
	}
	return out, nil
}

func (s *LiveStore) liveEventBinding(ctx context.Context, tx pgx.Tx, event live.ProviderEvent, own string) (liveAppliedEvent, error) {
	now, err := scheduleClock(ctx, tx)
	if err != nil {
		return liveAppliedEvent{}, err
	}
	if event.AccountID != s.options.ProviderAccountID || event.EventAt.IsZero() || event.EventAt.After(now) || event.StartedAt != nil && event.StartedAt.After(event.EventAt) || event.EndedAt != nil && (event.StartedAt == nil || event.EndedAt.Before(*event.StartedAt) || event.EndedAt.After(event.EventAt)) {
		return liveAppliedEvent{}, live.ErrRecovery
	}
	events, err := s.liveEventRecords(ctx, tx, own)
	if err != nil {
		return liveAppliedEvent{}, err
	}
	var bound *liveAppliedEvent
	var start, end *time.Time
	for _, a := range events {
		if a.Event.AccountID != event.AccountID || a.Event.OccurrenceID != event.OccurrenceID {
			continue
		}
		if a.Event.MeetingID != event.MeetingID || a.Event.OwnerID != event.OwnerID || bound != nil && (bound.ClassID != a.ClassID || bound.ClassRevision != a.ClassRevision) {
			return liveAppliedEvent{}, live.ErrRecovery
		}
		copy := a
		bound = &copy
		if a.Event.StartedAt != nil {
			if start != nil && !start.Equal(*a.Event.StartedAt) {
				return liveAppliedEvent{}, live.ErrRecovery
			}
			start = a.Event.StartedAt
		}
		if a.Event.EndedAt != nil {
			if end != nil && !end.Equal(*a.Event.EndedAt) {
				return liveAppliedEvent{}, live.ErrRecovery
			}
			end = a.Event.EndedAt
		}
	}
	if event.StartedAt != nil && start != nil && !start.Equal(*event.StartedAt) || event.EndedAt != nil && end != nil && !end.Equal(*event.EndedAt) {
		return liveAppliedEvent{}, live.ErrRecovery
	}
	if start == nil {
		start = event.StartedAt
	}
	if start == nil || event.EventAt.Before(*start) {
		return liveAppliedEvent{}, live.ErrRecovery
	}
	if event.Participant != nil {
		at := event.EventAt
		if event.Event == "meeting.participant_joined" && event.Participant.JoinedAt != nil {
			at = *event.Participant.JoinedAt
		}
		if event.Event == "meeting.participant_left" && event.Participant.LeftAt != nil {
			at = *event.Participant.LeftAt
		}
		if at.Before(*start) || at.After(event.EventAt) || event.Event == "meeting.participant_joined" && end != nil && at.After(*end) {
			return liveAppliedEvent{}, live.ErrRecovery
		}
	}
	chain, frozen, err := s.liveEventChainAt(ctx, tx, event)
	if err != nil || chain.ID != own {
		return liveAppliedEvent{}, live.ErrRecovery
	}
	if frozen != nil {
		if bound != nil && (bound.ClassID != frozen.ClassID || bound.ClassRevision != frozen.ClassRevision) {
			return liveAppliedEvent{}, live.ErrRecovery
		}
		return *frozen, nil
	}
	if bound != nil {
		bound.Event = event
		return *bound, nil
	}
	rows, err := tx.Query(ctx, "SELECT request_id FROM app.schedule_results ORDER BY request_id LIMIT 501")
	if err != nil {
		return liveAppliedEvent{}, err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return liveAppliedEvent{}, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if rows.Err() != nil {
		return liveAppliedEvent{}, rows.Err()
	}
	if len(ids) > 500 {
		return liveAppliedEvent{}, live.ErrRecovery
	}
	var candidate *liveAppliedEvent
	for _, id := range ids {
		r, err := scheduleRequestAt(ctx, tx, id)
		if err != nil {
			return liveAppliedEvent{}, err
		}
		o, result, err := scheduleResultHead(ctx, tx, r)
		if err != nil || result == nil {
			return liveAppliedEvent{}, live.ErrRecovery
		}
		if o.State != "confirmed" || scheduleApplied(o, result) != nil {
			return liveAppliedEvent{}, live.ErrRecovery
		}
		if result.Result.Outcome != "scheduled" || result.Result.Meeting.ID != event.MeetingID || result.Result.Meeting.OwnerID != event.OwnerID {
			continue
		}
		w := r.Mutation.Work
		from, to, err := scheduling.Occupancy(w.Proposal)
		if err != nil {
			return liveAppliedEvent{}, live.ErrRecovery
		}
		if start.Before(from) || !start.Before(to) {
			continue
		}
		a := liveAppliedEvent{ClassID: w.ClassID, ClassRevision: w.ClassRevision, Event: event}
		if _, err = s.liveEventSchedule(ctx, tx, a); err != nil {
			return liveAppliedEvent{}, err
		}
		if candidate != nil {
			return liveAppliedEvent{}, live.ErrRecovery
		}
		candidate = &a
	}
	if candidate == nil {
		return liveAppliedEvent{}, live.ErrRecovery
	}
	return *candidate, nil
}
