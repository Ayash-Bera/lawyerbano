package db

import (
	"context"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/jackc/pgx/v5"
)

func (s *LiveStore) Activity(ctx context.Context, session identity.Session, classID string) (live.ClassActivity, error) {
	if ctx == nil || !canonicalID(classID) {
		return live.ClassActivity{}, live.ErrValidation
	}
	if err := liveRemovalReady(ctx, s); err != nil {
		return live.ClassActivity{}, err
	}
	p, err := s.captureLiveViewProof(ctx)
	if err != nil {
		return live.ClassActivity{}, scheduleError(err)
	}
	out, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (live.ClassActivity, error) {
		a, err := s.liveViewAt(ctx, tx, session, classID, p)
		if err != nil {
			return live.ClassActivity{}, err
		}
		d, err := s.liveActivityDataAt(ctx, tx, "")
		if err != nil {
			return live.ClassActivity{}, err
		}
		activity, facts, err := liveActivityProjection(a.Class, a.CheckedAt, d.Events, d.Teaching, d.Alerts)
		if err != nil {
			return live.ClassActivity{}, err
		}
		records, err := s.liveRemovalHistoryAt(ctx, tx, d.Events, "")
		if err != nil {
			return live.ClassActivity{}, err
		}
		participants := []live.Participant{}
		for _, participant := range activity.Participants {
			fact := facts[participant.ID]
			occurrence, err := liveOccurrenceBinding(d.Events, a.Class, participant.OccurrenceID)
			if err != nil {
				return live.ClassActivity{}, err
			}
			account, err := s.liveRegistrantBindingAt(ctx, tx, classID, occurrence.ClassRevision, occurrence.Event.MeetingID, fact.RegistrantID)
			if err != nil {
				return live.ClassActivity{}, err
			}
			if account != "" {
				participant.AccountID = &account
				participant.BindingStatus = "bound"
			}
			if a.Actor.Role == "student" && account != a.Actor.ID {
				continue
			}
			request := ""
			for _, r := range records {
				if r.Evidence != nil || scheduleRejected(r.Operation) || !liveRemovalConnection(r.Request, fact, d.Events) {
					continue
				}
				if request != "" {
					return live.ClassActivity{}, live.ErrRecovery
				}
				request = r.Operation.ID
				participant.RemovalStatus = "pending"
			}
			for _, r := range records {
				if r.Evidence == nil || r.Evidence.OriginalRequestID != request || liveRemovalAborted(r.Operation) {
					continue
				}
				participant.RemovalStatus = "unresolved"
				if !scheduleRejected(r.Operation) && r.Evidence.Request.Outcome == "sdk_acknowledged" {
					participant.RemovalStatus = "reported"
				}
			}
			participants = append(participants, participant)
		}
		activity.Participants = participants
		if a.Actor.Role == "student" {
			activity.Boundaries = []live.TeachingBoundary{}
		}
		if err = s.liveViewCurrent(ctx, tx, session, &a, p.Learning); err != nil {
			return live.ClassActivity{}, err
		}
		return activity, nil
	})
	if err != nil {
		return live.ClassActivity{}, scheduleError(err)
	}
	return out, nil
}
