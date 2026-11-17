package db

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/jackc/pgx/v5"
	"strconv"
	"time"
)

type liveRemovalRequest struct {
	ID, RequestOperationID       string
	Request                      live.RemovalRequest
	Occurrence, ParticipantEvent liveAppliedEvent
	Participant                  liveParticipantFact
	Authority                    live.Authority
	CreatedAt                    time.Time
}

type liveRemovalEvidence struct {
	ID, OriginalRequestID, RequestOperationID string
	Original                                  liveRemovalRequest
	Request                                   live.RemovalEvidence
	Authority                                 live.Authority
	CreatedAt                                 time.Time
}

type liveRemovalRecord struct {
	Operation liveOperation
	Request   liveRemovalRequest
	Evidence  *liveRemovalEvidence
}

func liveSDKUserID(value string) (int, error) {
	n, err := strconv.ParseUint(value, 10, 53)
	if err != nil || n == 0 || strconv.FormatUint(n, 10) != value || uint64(int(n)) != n {
		return 0, live.ErrValidation
	}
	return int(n), nil
}

func liveRemovalReady(ctx context.Context, s *LiveStore) error {
	if ctx == nil {
		return live.ErrValidation
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if s == nil || s.pool == nil || s.accounts == nil || s.payments == nil || s.journal == nil {
		return live.ErrUnavailable
	}
	return nil
}

func liveRemovalAborted(o liveOperation) bool {
	return o.State == "confirmed" && bytes.Equal(o.Result, []byte(`{"error":"operation_aborted"}`))
}

func liveRemovalFact(access scheduling.ClassAccess, occurrence, event liveAppliedEvent) (liveParticipantFact, error) {
	if event.Event.Event != "meeting.participant_joined" || event.ClassID != occurrence.ClassID || event.ClassRevision != occurrence.ClassRevision || event.Event.OccurrenceID != occurrence.Event.OccurrenceID {
		return liveParticipantFact{}, live.ErrRecovery
	}
	_, facts, err := liveActivityProjection(access, event.Event.EventAt, []liveAppliedEvent{occurrence, event}, nil, nil)
	if err != nil || len(facts) != 1 {
		return liveParticipantFact{}, live.ErrRecovery
	}
	for _, fact := range facts {
		return fact, nil
	}
	return liveParticipantFact{}, live.ErrRecovery
}

func liveRemovalEvent(events []liveAppliedEvent, want liveAppliedEvent) bool {
	for _, e := range events {
		if bytes.Equal(scheduleJSON(e), scheduleJSON(want)) {
			return true
		}
	}
	return false
}

func (s *LiveStore) liveRemovalValidate(ctx context.Context, tx pgx.Tx, r liveRemovalRequest, events []liveAppliedEvent) error {
	if !canonicalID(r.ID) || !canonicalID(r.RequestOperationID) || !canonicalID(r.Request.ParticipantID) || r.Request.ExpectedRevision == 0 || r.Request.ExpectedRevision > 9007199254740991 || !scheduleText(r.Request.Reason, 3, 500) || r.ID == r.Occurrence.ClassID || r.Request.ParticipantID != r.Participant.ID || !r.Participant.Connected || r.CreatedAt.IsZero() || r.CreatedAt.Before(r.Participant.EventAt) || r.Occurrence.ClassRevision > r.Request.ExpectedRevision || !liveRemovalEvent(events, r.Occurrence) || !liveRemovalEvent(events, r.ParticipantEvent) {
		return live.ErrRecovery
	}
	if _, err := liveSDKUserID(r.Participant.ConnectionID); err != nil {
		return live.ErrRecovery
	}
	now, err := scheduleClock(ctx, tx)
	if err != nil {
		return err
	}
	if r.CreatedAt.After(now) {
		return live.ErrRecovery
	}
	source := r.Occurrence
	source.ClassRevision = r.Request.ExpectedRevision
	schedule, err := s.liveEventSchedule(ctx, tx, source)
	if err != nil || schedule.Operation.ID != r.RequestOperationID {
		return live.ErrRecovery
	}
	access := scheduling.ClassAccess{Class: scheduling.Class{ID: r.Occurrence.ClassID, Revision: r.Request.ExpectedRevision}, ProviderMeetingID: r.Occurrence.Event.MeetingID, ProviderOwnerID: r.Occurrence.Event.OwnerID}
	fact, err := liveRemovalFact(access, r.Occurrence, r.ParticipantEvent)
	if err != nil || fact != r.Participant {
		return live.ErrRecovery
	}
	return nil
}

func (s *LiveStore) liveRemovalHistoryAt(ctx context.Context, tx pgx.Tx, events []liveAppliedEvent, own string) ([]liveRemovalRecord, error) {
	rows, err := tx.Query(ctx, "SELECT "+liveColumns+" FROM app.live_operations WHERE kind IN ('removal_request','removal_evidence') ORDER BY id LIMIT 501")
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
	out := []liveRemovalRecord{}
	requests := map[string]liveRemovalRecord{}
	for _, o := range ops {
		if o.ID != own && o.State != "confirmed" {
			return nil, live.ErrRecovery
		}
		authority, e := operationAuthority(o)
		if e != nil || o.ResourceKind != "participant" {
			return nil, live.ErrRecovery
		}
		var intent liveIntent
		if json.Unmarshal(o.Intent, &intent) != nil {
			return nil, live.ErrRecovery
		}
		var body any
		record := liveRemovalRecord{Operation: o}
		if o.Kind == "removal_request" {
			if json.Unmarshal(intent.Request, &record.Request) != nil {
				return nil, live.ErrRecovery
			}
			r := record.Request
			if r.ID != o.ID || r.Authority != authority || r.Request.ParticipantID != o.ResourceID {
				return nil, live.ErrRecovery
			}
			if e = s.liveRemovalValidate(ctx, tx, r, events); e != nil {
				return nil, e
			}
			body = r
			requests[o.ID] = record
		} else {
			var b liveRemovalEvidence
			if json.Unmarshal(intent.Request, &b) != nil || b.ID != o.ID || b.Authority != authority || b.Request.ParticipantID != o.ResourceID || b.OriginalRequestID != b.Original.ID || !canonicalID(b.OriginalRequestID) || b.ID == b.OriginalRequestID || b.ID == b.Original.Occurrence.ClassID || b.Request.ParticipantID != b.Original.Participant.ID || !liveRemovalOutcome(b.Request.Outcome) || b.Request.ExpectedRevision < b.Original.Request.ExpectedRevision || b.Request.ExpectedRevision > 9007199254740991 || b.CreatedAt.Before(b.Original.CreatedAt) {
				return nil, live.ErrRecovery
			}
			record.Request, record.Evidence = b.Original, &b
			body = b
		}
		if !bytes.Equal(intent.Request, scheduleJSON(body)) {
			return nil, live.ErrRecovery
		}
		if o.State != "prepared" && !scheduleRejected(o) && scheduleApplied(o, body) != nil {
			return nil, live.ErrRecovery
		}
		if o.State == "prepared" && len(o.Result) != 0 {
			return nil, live.ErrRecovery
		}
		out = append(out, record)
	}
	evidence := map[string]string{}
	for _, r := range out {
		b := r.Evidence
		if b == nil {
			continue
		}
		original, ok := requests[b.OriginalRequestID]
		if !ok || original.Operation.State != "confirmed" || scheduleApplied(original.Operation, original.Request) != nil || !bytes.Equal(scheduleJSON(original.Request), scheduleJSON(b.Original)) {
			return nil, live.ErrRecovery
		}
		source := b.Original.Occurrence
		source.ClassRevision = b.Request.ExpectedRevision
		schedule, e := s.liveEventSchedule(ctx, tx, source)
		if e != nil || schedule.Operation.ID != b.RequestOperationID {
			return nil, live.ErrRecovery
		}
		now, e := scheduleClock(ctx, tx)
		if e != nil {
			return nil, e
		}
		if b.CreatedAt.IsZero() || b.CreatedAt.After(now) {
			return nil, live.ErrRecovery
		}
		if !liveRemovalAborted(r.Operation) {
			if evidence[b.OriginalRequestID] != "" {
				return nil, live.ErrRecovery
			}
			evidence[b.OriginalRequestID] = r.Operation.ID
		}
	}
	return out, nil
}

func liveRemovalConnection(r liveRemovalRequest, fact liveParticipantFact, events []liveAppliedEvent) bool {
	a := r.Participant
	if a.ID != fact.ID || a.ClassID != fact.ClassID || a.OccurrenceID != fact.OccurrenceID || a.ConnectionID != fact.ConnectionID || a.UUID != fact.UUID {
		return false
	}
	access := scheduling.ClassAccess{Class: scheduling.Class{ID: a.ClassID, Revision: r.Request.ExpectedRevision}, ProviderMeetingID: r.Occurrence.Event.MeetingID, ProviderOwnerID: r.Occurrence.Event.OwnerID}
	for _, e := range events {
		if e.Event.Event != "meeting.participant_joined" || e.ClassID != a.ClassID || e.Event.OccurrenceID != a.OccurrenceID {
			continue
		}
		f, err := liveRemovalFact(access, r.Occurrence, e)
		if err == nil && f.ID == a.ID && f.EventAt.After(a.EventAt) {
			return false
		}
	}
	return true
}

func liveRemovalOriginal(records []liveRemovalRecord, id, class string) (liveRemovalRequest, error) {
	for _, r := range records {
		if r.Operation.ID == id && r.Evidence == nil {
			if r.Request.Occurrence.ClassID != class {
				return liveRemovalRequest{}, live.ErrNotFound
			}
			if r.Operation.State != "confirmed" || scheduleApplied(r.Operation, r.Request) != nil {
				return liveRemovalRequest{}, live.ErrConflict
			}
			return r.Request, nil
		}
	}
	return liveRemovalRequest{}, live.ErrNotFound
}

func liveRemovalNoEvidence(records []liveRemovalRecord, id, own string) error {
	for _, r := range records {
		if r.Evidence != nil && r.Evidence.OriginalRequestID == id && r.Operation.ID != own && !liveRemovalAborted(r.Operation) {
			return live.ErrConflict
		}
	}
	return nil
}

func (s *LiveStore) liveRemovalTarget(ctx context.Context, tx pgx.Tx, a liveAccessFacts, fact liveParticipantFact, facts map[string]liveParticipantFact, events []liveAppliedEvent) (liveAppliedEvent, error) {
	if !fact.Connected || fact.OccurrenceID != a.Class.ProviderOccurrenceID || a.Class.Class.ActualStartedAt == nil || a.Class.Class.ActualEndedAt != nil {
		return liveAppliedEvent{}, live.ErrJoinUnavailable
	}
	if _, err := liveSDKUserID(fact.ConnectionID); err != nil {
		return liveAppliedEvent{}, live.ErrValidation
	}
	for id, other := range facts {
		if id != fact.ID && other.OccurrenceID == fact.OccurrenceID && other.ConnectionID == fact.ConnectionID {
			return liveAppliedEvent{}, live.ErrConflict
		}
	}
	occurrence, err := liveOccurrenceBinding(events, a.Class, fact.OccurrenceID)
	if err != nil {
		return occurrence, err
	}
	account, err := s.liveRegistrantBindingAt(ctx, tx, a.Class.Class.ID, occurrence.ClassRevision, occurrence.Event.MeetingID, fact.RegistrantID)
	if err != nil {
		return occurrence, err
	}
	if account != "" {
		var role string
		if err = tx.QueryRow(ctx, "SELECT role FROM app.accounts WHERE id=$1", account).Scan(&role); err != nil {
			return occurrence, err
		}
		if account == a.Actor.ID || role != "student" || account == a.Class.Class.InstructorID || a.Class.Class.SubstituteID != nil && account == *a.Class.Class.SubstituteID {
			return occurrence, identity.ErrForbidden
		}
	}
	if fact.ProviderUserID != "" && (fact.ProviderUserID == a.Class.ProviderOwnerID || fact.ProviderUserID == a.Class.ProviderInstructorID || fact.ProviderUserID == a.Class.ProviderSubstituteID || fact.ProviderUserID == a.ProviderUserID) {
		return occurrence, identity.ErrForbidden
	}
	return occurrence, nil
}

func (s *LiveStore) AuthorizeRemoval(ctx context.Context, session identity.Session, classID, originalRequestID string) (live.RemovalAuthorization, error) {
	if ctx == nil || !canonicalID(classID) || !canonicalID(originalRequestID) || classID == originalRequestID {
		return live.RemovalAuthorization{}, live.ErrValidation
	}
	if err := liveRemovalReady(ctx, s); err != nil {
		return live.RemovalAuthorization{}, err
	}
	p, err := s.captureLiveViewProof(ctx)
	if err != nil {
		return live.RemovalAuthorization{}, scheduleError(err)
	}
	out, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (live.RemovalAuthorization, error) {
		if err := s.checkLiveViewProof(ctx, tx, p); err != nil {
			return live.RemovalAuthorization{}, err
		}
		class, err := s.scheduleClass(ctx, tx, classID, false)
		if err != nil {
			return live.RemovalAuthorization{}, err
		}
		a, err := s.liveAccessAt(ctx, tx, session, classID, class.Class.Revision, "start", p.Learning, true)
		if err != nil {
			return live.RemovalAuthorization{}, err
		}
		d, err := s.liveActivityDataAt(ctx, tx, "")
		if err != nil {
			return live.RemovalAuthorization{}, err
		}
		records, err := s.liveRemovalHistoryAt(ctx, tx, d.Events, "")
		if err != nil {
			return live.RemovalAuthorization{}, err
		}
		r, err := liveRemovalOriginal(records, originalRequestID, classID)
		if err != nil {
			return live.RemovalAuthorization{}, err
		}
		if err = liveRemovalNoEvidence(records, originalRequestID, ""); err != nil {
			return live.RemovalAuthorization{}, err
		}
		_, facts, err := liveActivityProjection(a.Class, a.CheckedAt, d.Events, d.Teaching, d.Alerts)
		if err != nil {
			return live.RemovalAuthorization{}, err
		}
		fact := facts[r.Participant.ID]
		if !liveRemovalConnection(r, fact, d.Events) || fact != r.Participant {
			return live.RemovalAuthorization{}, live.ErrConflict
		}
		if _, err = s.liveRemovalTarget(ctx, tx, a, fact, facts, d.Events); err != nil {
			return live.RemovalAuthorization{}, err
		}
		fresh, err := s.liveAccessAt(ctx, tx, session, classID, a.Class.Class.Revision, "start", p.Learning, true)
		if err != nil {
			return live.RemovalAuthorization{}, err
		}
		if fresh.Authority != a.Authority || fresh.Class.ProviderOccurrenceID != r.Participant.OccurrenceID {
			return live.RemovalAuthorization{}, live.ErrConflict
		}
		sdk, err := liveSDKUserID(fact.ConnectionID)
		if err != nil {
			return live.RemovalAuthorization{}, err
		}
		return live.RemovalAuthorization{ClassID: classID, ClassRevision: fresh.Class.Class.Revision, ParticipantID: fact.ID, OperationID: originalRequestID, OccurrenceID: fact.OccurrenceID, SDKUserID: sdk, ExpiresAt: fresh.CheckedAt.Add(15 * time.Second)}, nil
	})
	if err != nil {
		return live.RemovalAuthorization{}, scheduleError(err)
	}
	return out, nil
}
