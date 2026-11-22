package db

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strings"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/followup"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/jackc/pgx/v5"
)

func followupEventQuery(q followup.Query) error {
	if err := followup.ValidateQuery(q); err != nil {
		return err
	}
	if q.Source != "" || q.State != "" {
		return followup.ErrValidation
	}
	return nil
}
func (s *FollowupStore) Events(ctx context.Context, session identity.Session, q followup.Query) (followup.EventPage, error) {
	if err := followupEventQuery(q); err != nil {
		return followup.EventPage{}, err
	}
	return followupTx(ctx, s, session, "events", q.Scope, func(ctx context.Context, tx pgx.Tx, p followupProof, a models.Account) (followup.EventPage, error) {
		return s.eventsAt(ctx, tx, p, a.ID, q)
	})
}
func (s *FollowupStore) eventSources(ctx context.Context, tx pgx.Tx, p followupProof, scope followup.Scope) ([]followup.Event, error) {
	rows, err := tx.Query(ctx, `SELECT source,id,at,state,result,course,batch FROM (
 SELECT 'finance' source,o.id,o.created_at at,o.state,o.result_body result,coalesce(q.course_id::text,'') course,coalesce(q.batch_id::text,'') batch
 FROM app.financial_operations o LEFT JOIN app.checkout_orders c ON c.id=o.order_id LEFT JOIN app.payment_quotes q ON q.id=c.quote_id
 UNION ALL SELECT 'security',id,created_at,state,result_body,'','' FROM app.security_operations
 UNION ALL SELECT 'intake',id,received_at,CASE WHEN conflict THEN 'conflicting_receipt' WHEN processed_at IS NULL THEN 'received' ELSE 'processing_observed' END,NULL::bytea,'','' FROM app.payment_events
 UNION ALL SELECT 'outbox',b.id,b.created_at,'pending_delivery',NULL::bytea,q.course_id::text,q.batch_id::text FROM app.purchase_outbox b JOIN app.checkout_orders c ON c.id=b.order_id JOIN app.payment_quotes q ON q.id=c.quote_id
 ) src WHERE $1='platform' OR ($1='course' AND course=$2) OR ($1='batch' AND batch=$2)
 ORDER BY source,id LIMIT 1001`, scope.Kind, scope.ID)
	if err != nil {
		return nil, err
	}
	type source struct {
		e           followup.Event
		kind, state string
		raw         []byte
	}
	sources, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (source, error) {
		var v source
		err := r.Scan(&v.kind, &v.e.ID, &v.e.At, &v.state, &v.raw, &v.e.CourseID, &v.e.BatchID)
		return v, err
	})
	if err != nil {
		return nil, err
	}
	if len(sources) > followup.ScanMaxRows {
		return nil, followup.ErrLimit
	}
	out := make([]followup.Event, 0, len(sources))
	for _, v := range sources {
		e := v.e
		e.ID = v.kind + ":" + e.ID
		e.Severity = "info"
		switch v.kind {
		case "intake":
			e.Type = "provider_intake"
			e.State = v.state
			e.Summary = "Provider intake receipt. Receipt is not confirmation of financial application."
			if v.state == "conflicting_receipt" {
				e.Severity = "warning"
			}
		case "outbox":
			if p.verified {
				if err := s.outboxProof(ctx, tx, p, v.e.ID, e.CourseID, e.BatchID); err != nil {
					return nil, err
				}
			}
			e.Type = "outbox_intent"
			e.State = "pending_delivery"
			e.Summary = "Purchase notification or invoice work recorded. Delivery has not been observed."
			if !p.verified {
				e.State = "unverified_intent"
				e.Severity = "warning"
			}
		case "finance", "security":
			e.Type = "financial_application"
			e.State = "application_unverified"
			e.Summary = "Financial operation awaits independently verified application."
			e.Severity = "warning"
			verified := p.verified
			if v.kind == "security" {
				e.Type = "security_application"
				e.Summary = "Security operation application recorded."
				verified = true
			}
			if verified && v.state == "confirmed" {
				var receipt struct {
					Error string `json:"error"`
				}
				if json.Unmarshal(v.raw, &receipt) != nil {
					return nil, followup.ErrUnavailable
				}
				if receipt.Error != "" {
					e.Type = "processing_failure"
					e.State = "rejected"
					e.Summary = "Operation rejected. Review the authorized resource for details."
					e.Severity = "error"
				} else {
					e.State = "confirmed_application"
					e.Summary = "Operation application independently confirmed."
					e.Severity = "info"
				}
			}
		}
		digest, err := followupHash(e)
		if err != nil {
			return nil, err
		}
		e.Version = hex.EncodeToString(digest)
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (s *FollowupStore) outboxProof(ctx context.Context, tx pgx.Tx, p followupProof, id, course, batch string) error {
	var order, kind, operation string
	var payload []byte
	if err := tx.QueryRow(ctx, "SELECT order_id,kind,operation_id,payload FROM app.purchase_outbox WHERE id=$1", id).Scan(&order, &kind, &operation, &payload); err != nil {
		return err
	}
	view, err := s.purchaseAt(ctx, tx, p, order)
	if err != nil {
		return err
	}
	if view.State != "captured" || view.CourseID != course || view.BatchID != batch {
		return followup.ErrUnavailable
	}
	op, err := scanFinancial(tx.QueryRow(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE id=$1", operation))
	if err != nil {
		return err
	}
	var result financialResult
	var receipt struct {
		Outbox []json.RawMessage `json:"outbox"`
	}
	var source struct {
		ID      string                 `json:"effect_id"`
		OrderID string                 `json:"order_id"`
		Kind    string                 `json:"kind"`
		Hash    string                 `json:"snapshot_hash"`
		Quote   checkout.QuoteSnapshot `json:"quote"`
		State   payments.PurchaseState `json:"state"`
	}
	if op.Kind != "payment_observe" || op.State != "confirmed" || op.OrderID != order || op.ActorID != view.AccountID || json.Unmarshal(op.Result, &result) != nil || result.Error != "" || json.Unmarshal(result.Data, &receipt) != nil || json.Unmarshal(payload, &source) != nil {
		return followup.ErrUnavailable
	}
	if source.ID != id || source.OrderID != order || source.Kind != kind || source.Quote.Quote.CourseID != course || source.Quote.Quote.BatchID != batch || source.Quote.Quote.StudentID != view.AccountID || source.Quote.MerchantContext != s.access.payments.options.MerchantContext || !source.State.Financial.Captured {
		return followup.ErrUnavailable
	}
	raw, err := json.Marshal(source.Quote)
	if err != nil || hex.EncodeToString(hashBytes(raw)) != source.Hash {
		return followup.ErrUnavailable
	}
	for _, effect := range receipt.Outbox {
		if bytes.Equal(effect, payload) {
			return nil
		}
	}
	return followup.ErrUnavailable
}
func (s *FollowupStore) eventsAt(ctx context.Context, tx pgx.Tx, p followupProof, actor string, q followup.Query) (followup.EventPage, error) {
	out := followup.EventPage{Events: []followup.Event{}}
	var err error
	out.AsOf, err = scheduleClock(ctx, tx)
	if err != nil {
		return out, err
	}
	events, err := s.eventSources(ctx, tx, p, q.Scope)
	if err != nil {
		return out, err
	}
	ids := make([]string, 0, len(events))
	for _, e := range events {
		ids = append(ids, e.ID)
	}
	rows, err := tx.Query(ctx, "SELECT event_id,version,revision,is_read FROM app.followup_read_markers WHERE actor_id=$1 AND event_id=ANY($2::text[])", actor, ids)
	if err != nil {
		return out, err
	}
	type marker struct {
		id, version string
		revision    uint64
		read        bool
	}
	markers, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (marker, error) {
		var m marker
		err := r.Scan(&m.id, &m.version, &m.revision, &m.read)
		return m, err
	})
	if err != nil {
		return out, err
	}
	byID := map[string]marker{}
	for _, m := range markers {
		byID[m.id] = m
	}
	filtered := []followup.Event{}
	for _, e := range events {
		m := byID[e.ID]
		e.Revision = m.revision
		e.Read = m.read && m.version == e.Version
		if q.Type != "" && q.Type != e.Type || q.Severity != "" && q.Severity != e.Severity || q.Q != "" && !strings.Contains(strings.ToLower(e.Summary+" "+e.ID+" "+e.State+" "+e.Type), strings.ToLower(q.Q)) {
			continue
		}
		if !e.Read {
			out.Unread++
		}
		if q.Unread && e.Read {
			continue
		}
		if q.After != "" && e.ID <= q.After {
			continue
		}
		filtered = append(filtered, e)
	}
	if len(filtered) > q.Limit {
		out.NextCursor = filtered[q.Limit-1].ID
		filtered = filtered[:q.Limit]
	}
	out.Events = filtered
	return out, nil
}
func (s *FollowupStore) MarkRead(ctx context.Context, session identity.Session, key string, in followup.ReadRequest) (followup.Event, error) {
	if !followup.ID(key) || !followup.SourceID(in.EventID) || len(in.Version) != 64 || in.ExpectedRevision >= 9007199254740991 || followupEventQuery(in.Query) != nil {
		return followup.Event{}, followup.ErrValidation
	}
	if raw, err := hex.DecodeString(in.Version); err != nil || len(raw) != 32 {
		return followup.Event{}, followup.ErrValidation
	}
	hash, err := followupHash(in)
	if err != nil {
		return followup.Event{}, err
	}
	return followupTx(ctx, s, session, "events", in.Query.Scope, func(ctx context.Context, tx pgx.Tx, p followupProof, a models.Account) (followup.Event, error) {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", "followup-read:"+a.ID); err != nil {
			return followup.Event{}, err
		}
		events, err := s.eventSources(ctx, tx, p, in.Query.Scope)
		if err != nil {
			return followup.Event{}, err
		}
		var current *followup.Event
		for i := range events {
			if events[i].ID == in.EventID {
				current = &events[i]
				break
			}
		}
		if current == nil {
			return followup.Event{}, followup.ErrNotFound
		}
		if current.Version != in.Version {
			return followup.Event{}, followup.ErrConflict
		}
		var priorHash, raw []byte
		err = tx.QueryRow(ctx, "SELECT request_hash,result FROM app.followup_read_history WHERE actor_id=$1 AND command_key=$2", a.ID, key).Scan(&priorHash, &raw)
		if err == nil {
			if !bytes.Equal(hash, priorHash) {
				return followup.Event{}, followup.ErrConflict
			}
			var result followup.Event
			if json.Unmarshal(raw, &result) != nil {
				return followup.Event{}, followup.ErrUnavailable
			}
			return result, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return followup.Event{}, err
		}
		var revision uint64
		err = tx.QueryRow(ctx, "SELECT revision FROM app.followup_read_markers WHERE actor_id=$1 AND event_id=$2 FOR UPDATE", a.ID, in.EventID).Scan(&revision)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return followup.Event{}, err
		}
		if revision != in.ExpectedRevision {
			return followup.Event{}, followup.ErrConflict
		}
		current.Revision = revision + 1
		current.Read = in.Read
		if revision == 0 {
			_, err = tx.Exec(ctx, "INSERT INTO app.followup_read_markers(actor_id,event_id,version,revision,is_read) VALUES($1,$2,$3,1,$4)", a.ID, in.EventID, in.Version, in.Read)
		} else {
			_, err = tx.Exec(ctx, "UPDATE app.followup_read_markers SET version=$3,revision=revision+1,is_read=$4,updated_at=clock_timestamp() WHERE actor_id=$1 AND event_id=$2 AND revision=$5", a.ID, in.EventID, in.Version, in.Read, revision)
		}
		if err != nil {
			return followup.Event{}, err
		}
		raw, err = json.Marshal(current)
		if err != nil {
			return followup.Event{}, err
		}
		if _, err = tx.Exec(ctx, "INSERT INTO app.followup_read_history(actor_id,command_key,event_id,request_hash,result) VALUES($1,$2,$3,$4,$5)", a.ID, key, in.EventID, hash, raw); err != nil {
			return followup.Event{}, err
		}
		return *current, nil
	})
}
