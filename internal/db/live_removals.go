package db

import (
	"bytes"
	"context"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/jackc/pgx/v5"
)

func liveRemovalOutcome(value string) bool {
	return value == "sdk_acknowledged" || value == "sdk_failed"
}

func (s *LiveStore) liveRemovalProof(ctx context.Context, key string) (liveViewProof, error) {
	p := liveViewProof{}
	var err error
	p.Live, err = s.proof(ctx, key, "")
	if err == nil {
		p.Learning, err = s.learningProof(ctx)
	}
	return p, err
}

func liveRemovalNoRequest(records []liveRemovalRecord, body liveRemovalRequest, events []liveAppliedEvent) error {
	for _, r := range records {
		if r.Evidence == nil && r.Operation.ID != body.ID && liveRemovalConnection(r.Request, body.Participant, events) && !liveRemovalAborted(r.Operation) {
			return live.ErrConflict
		}
	}
	return nil
}

func (s *LiveStore) liveRemovalRequestAuth(ctx context.Context, tx pgx.Tx, session identity.Session, body liveRemovalRequest, p learningProof) (live.Authority, error) {
	a, err := s.liveAccessAt(ctx, tx, session, body.Occurrence.ClassID, body.Request.ExpectedRevision, "start", p, true)
	if err != nil {
		return live.Authority{}, err
	}
	if a.Class.RequestOperationID != body.RequestOperationID || a.Authority != body.Authority {
		return live.Authority{}, identity.ErrForbidden
	}
	d, err := s.liveActivityDataAt(ctx, tx, body.ID)
	if err != nil {
		return live.Authority{}, err
	}
	records, err := s.liveRemovalHistoryAt(ctx, tx, d.Events, body.ID)
	if err != nil {
		return live.Authority{}, err
	}
	if err = liveRemovalNoRequest(records, body, d.Events); err != nil {
		return live.Authority{}, err
	}
	if err = s.liveRemovalValidate(ctx, tx, body, d.Events); err != nil {
		return live.Authority{}, err
	}
	_, facts, err := liveActivityProjection(a.Class, a.CheckedAt, d.Events, d.Teaching, d.Alerts)
	if err != nil {
		return live.Authority{}, err
	}
	fact := facts[body.Participant.ID]
	if fact != body.Participant {
		return live.Authority{}, live.ErrConflict
	}
	if _, err = s.liveRemovalTarget(ctx, tx, a, fact, facts, d.Events); err != nil {
		return live.Authority{}, err
	}
	fresh, err := s.liveAccessAt(ctx, tx, session, a.Class.Class.ID, body.Request.ExpectedRevision, "start", p, true)
	if err != nil {
		return live.Authority{}, err
	}
	if fresh.Class.RequestOperationID != body.RequestOperationID || fresh.Class.ProviderOccurrenceID != body.Participant.OccurrenceID {
		return live.Authority{}, live.ErrConflict
	}
	return fresh.Authority, nil
}

func (s *LiveStore) RequestRemoval(ctx context.Context, session identity.Session, key, classID string, in live.RemovalRequest) (live.Operation, error) {
	if ctx == nil || !canonicalID(key) || !canonicalID(classID) || key == classID || !canonicalID(in.ParticipantID) || in.ExpectedRevision == 0 || in.ExpectedRevision > 9007199254740991 || !scheduleText(in.Reason, 3, 500) {
		return live.Operation{}, live.ErrValidation
	}
	if err := liveRemovalReady(ctx, s); err != nil {
		return live.Operation{}, err
	}
	p, err := s.liveRemovalProof(ctx, key)
	if err != nil {
		return live.Operation{}, scheduleError(err)
	}
	body, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (liveRemovalRequest, error) {
		if err := s.checkLiveViewProof(ctx, tx, p); err != nil {
			return liveRemovalRequest{}, err
		}
		a, err := s.liveAccessAt(ctx, tx, session, classID, in.ExpectedRevision, "start", p.Learning, true)
		if err != nil {
			return liveRemovalRequest{}, err
		}
		d, err := s.liveActivityDataAt(ctx, tx, key)
		if err != nil {
			return liveRemovalRequest{}, err
		}
		records, err := s.liveRemovalHistoryAt(ctx, tx, d.Events, key)
		if err != nil {
			return liveRemovalRequest{}, err
		}
		for _, r := range records {
			if r.Operation.ID == key {
				if r.Evidence != nil || r.Request.Request != in || r.Request.Occurrence.ClassID != classID {
					return liveRemovalRequest{}, live.ErrConflict
				}
				return r.Request, nil
			}
		}
		_, facts, err := liveActivityProjection(a.Class, a.CheckedAt, d.Events, d.Teaching, d.Alerts)
		if err != nil {
			return liveRemovalRequest{}, err
		}
		fact, ok := facts[in.ParticipantID]
		if !ok {
			return liveRemovalRequest{}, live.ErrNotFound
		}
		occurrence, err := s.liveRemovalTarget(ctx, tx, a, fact, facts, d.Events)
		if err != nil {
			return liveRemovalRequest{}, err
		}
		var source liveAppliedEvent
		for _, e := range d.Events {
			candidate, err := liveRemovalFact(a.Class, occurrence, e)
			if err == nil && candidate == fact && (source.Event.ReceiptID == "" || e.Event.ReceiptID < source.Event.ReceiptID) {
				source = e
			}
		}
		if source.ClassID == "" {
			return liveRemovalRequest{}, live.ErrRecovery
		}
		now, err := scheduleClock(ctx, tx)
		if err != nil {
			return liveRemovalRequest{}, err
		}
		body := liveRemovalRequest{ID: key, RequestOperationID: a.Class.RequestOperationID, Request: in, Occurrence: occurrence, ParticipantEvent: source, Participant: fact, Authority: a.Authority, CreatedAt: now}
		if err = liveRemovalNoRequest(records, body, d.Events); err != nil {
			return liveRemovalRequest{}, err
		}
		return body, nil
	})
	if err != nil {
		return live.Operation{}, scheduleError(err)
	}
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		return s.liveRemovalRequestAuth(ctx, tx, session, body, p.Learning)
	}
	_, err = s.critical(ctx, liveCommand{ID: key, Kind: "removal_request", ActorID: body.Authority.AccountID, ResourceKind: "participant", ResourceID: in.ParticipantID, Payload: body}, auth, nil, func(context.Context, pgx.Tx) (any, error) { return body, nil })
	return scheduleDone(key, "removal_request", "participant", in.ParticipantID, err)
}

func (s *LiveStore) liveRemovalEvidenceAuth(ctx context.Context, tx pgx.Tx, session identity.Session, body liveRemovalEvidence, p learningProof) (live.Authority, error) {
	a, err := s.liveAccessAt(ctx, tx, session, body.Original.Occurrence.ClassID, body.Request.ExpectedRevision, "start", p, false)
	if err != nil {
		return live.Authority{}, err
	}
	if a.Authority != body.Authority || a.Class.RequestOperationID != body.RequestOperationID {
		return live.Authority{}, identity.ErrForbidden
	}
	if a.Class.ProviderMeetingID != body.Original.Occurrence.Event.MeetingID || a.Class.ProviderOwnerID != body.Original.Occurrence.Event.OwnerID {
		return live.Authority{}, live.ErrConflict
	}
	d, err := s.liveActivityDataAt(ctx, tx, body.ID)
	if err != nil {
		return live.Authority{}, err
	}
	records, err := s.liveRemovalHistoryAt(ctx, tx, d.Events, body.ID)
	if err != nil {
		return live.Authority{}, err
	}
	original, err := liveRemovalOriginal(records, body.OriginalRequestID, body.Original.Occurrence.ClassID)
	if err != nil {
		return live.Authority{}, err
	}
	if !bytes.Equal(scheduleJSON(original), scheduleJSON(body.Original)) {
		return live.Authority{}, live.ErrRecovery
	}
	if err = liveRemovalNoEvidence(records, body.OriginalRequestID, body.ID); err != nil {
		return live.Authority{}, err
	}
	fresh, err := s.liveAccessAt(ctx, tx, session, a.Class.Class.ID, body.Request.ExpectedRevision, "start", p, false)
	if err != nil {
		return live.Authority{}, err
	}
	if fresh.Class.RequestOperationID != body.RequestOperationID {
		return live.Authority{}, live.ErrConflict
	}
	return fresh.Authority, nil
}

func (s *LiveStore) RecordRemovalEvidence(ctx context.Context, session identity.Session, classID, originalRequestID, key string, in live.RemovalEvidence) (live.Operation, error) {
	if ctx == nil || !canonicalID(key) || !canonicalID(classID) || !canonicalID(originalRequestID) || key == classID || key == originalRequestID || classID == originalRequestID || !canonicalID(in.ParticipantID) || in.ExpectedRevision == 0 || in.ExpectedRevision > 9007199254740991 || !liveRemovalOutcome(in.Outcome) {
		return live.Operation{}, live.ErrValidation
	}
	if err := liveRemovalReady(ctx, s); err != nil {
		return live.Operation{}, err
	}
	p, err := s.liveRemovalProof(ctx, key)
	if err != nil {
		return live.Operation{}, scheduleError(err)
	}
	body, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (liveRemovalEvidence, error) {
		if err := s.checkLiveViewProof(ctx, tx, p); err != nil {
			return liveRemovalEvidence{}, err
		}
		a, err := s.liveAccessAt(ctx, tx, session, classID, in.ExpectedRevision, "start", p.Learning, false)
		if err != nil {
			return liveRemovalEvidence{}, err
		}
		d, err := s.liveActivityDataAt(ctx, tx, key)
		if err != nil {
			return liveRemovalEvidence{}, err
		}
		records, err := s.liveRemovalHistoryAt(ctx, tx, d.Events, key)
		if err != nil {
			return liveRemovalEvidence{}, err
		}
		original, err := liveRemovalOriginal(records, originalRequestID, classID)
		if err != nil {
			return liveRemovalEvidence{}, err
		}
		if original.Participant.ID != in.ParticipantID {
			return liveRemovalEvidence{}, live.ErrConflict
		}
		if err = liveRemovalNoEvidence(records, originalRequestID, key); err != nil {
			return liveRemovalEvidence{}, err
		}
		for _, r := range records {
			if r.Operation.ID == key {
				if r.Evidence == nil || r.Evidence.OriginalRequestID != originalRequestID || r.Evidence.Request != in {
					return liveRemovalEvidence{}, live.ErrConflict
				}
				return *r.Evidence, nil
			}
		}
		now, err := scheduleClock(ctx, tx)
		if err != nil {
			return liveRemovalEvidence{}, err
		}
		return liveRemovalEvidence{ID: key, OriginalRequestID: originalRequestID, RequestOperationID: a.Class.RequestOperationID, Original: original, Request: in, Authority: a.Authority, CreatedAt: now}, nil
	})
	if err != nil {
		return live.Operation{}, scheduleError(err)
	}
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		return s.liveRemovalEvidenceAuth(ctx, tx, session, body, p.Learning)
	}
	_, err = s.critical(ctx, liveCommand{ID: key, Kind: "removal_evidence", ActorID: body.Authority.AccountID, ResourceKind: "participant", ResourceID: in.ParticipantID, Payload: body}, auth, nil, func(context.Context, pgx.Tx) (any, error) { return body, nil })
	return scheduleDone(key, "removal_evidence", "participant", in.ParticipantID, err)
}
