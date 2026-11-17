package db

import (
	"context"
	"strings"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/jackc/pgx/v5"
)

type liveAccessFacts struct {
	Class                 scheduling.ClassAccess
	Work                  scheduling.Work
	Actor                 models.Account
	Authority             live.Authority
	ProviderUserID, Email string
	CheckedAt             time.Time
}

func (s *LiveStore) liveAccessAt(ctx context.Context, tx pgx.Tx, session identity.Session, classID string, revision uint64, purpose string, p learningProof, window bool) (liveAccessFacts, error) {
	out, err := s.liveAccessCurrent(ctx, tx, session, classID, revision, purpose, p, window)
	if err != nil {
		return liveAccessFacts{}, err
	}
	return out, nil
}

// Callers verify live history before entry. Financial evidence is captured outside the transaction.
func (s *LiveStore) liveAccessCurrent(ctx context.Context, tx pgx.Tx, session identity.Session, classID string, revision uint64, purpose string, p learningProof, window bool) (liveAccessFacts, error) {
	var out liveAccessFacts
	if !canonicalID(classID) || revision == 0 || (purpose != "join" && purpose != "start") {
		return out, live.ErrValidation
	}
	if s == nil || s.payments == nil {
		return out, live.ErrRecovery
	}
	epoch, stamp, err := s.payments.lock(ctx, tx)
	if err != nil {
		return out, err
	}
	if epoch != p.Finance.Epoch || stamp != p.Finance.Revision || p.Security.Epoch != epoch {
		return out, live.ErrRecovery
	}
	if err = exportSecurityCurrent(ctx, tx, p.Security); err != nil {
		return out, err
	}
	if err = learningFinanceCurrent(ctx, tx, p.Finance); err != nil {
		return out, err
	}
	a, err := s.scheduleClass(ctx, tx, classID, false)
	if err != nil {
		return out, err
	}
	r, err := scheduleRequestAt(ctx, tx, a.RequestOperationID)
	if err != nil {
		return out, err
	}
	anchors, keys, err := scheduleLockPlan(ctx, tx, r.Mutation)
	if err != nil {
		return out, err
	}
	if err = lockAnchors(ctx, tx, false, append(anchors, session.Account.ID)...); err != nil {
		return out, err
	}
	if err = scheduleLocks(ctx, tx, keys...); err != nil {
		return out, err
	}
	a, err = s.scheduleClass(ctx, tx, classID, true)
	if err != nil {
		return out, err
	}
	if a.Class.Revision != revision {
		return out, live.ErrConflict
	}
	if a.Class.State != scheduling.Scheduled || a.Class.OperationStatus != "confirmed" || a.ProviderMeetingID == "" || a.RequestOperationID != r.Operation.ID {
		return out, live.ErrJoinUnavailable
	}
	actor, authority, err := s.browserActor(ctx, tx, session)
	if err != nil {
		return out, err
	}
	if purpose == "join" && actor.Role != "student" || purpose == "start" && actor.Role != "instructor" && actor.Role != "super_admin" {
		return out, identity.ErrForbidden
	}
	owner, err := s.hostAt(ctx, tx, a.Class.HostAccountID, true)
	if err != nil {
		return out, err
	}
	if owner.Account.Status != "ready" || owner.Facts == nil || owner.Request.Mutation.Binding != r.Mutation.Owner || owner.Facts.UserID != a.ProviderOwnerID || owner.Facts.AccountID != s.options.ProviderAccountID {
		return out, live.ErrJoinUnavailable
	}
	if _, err = s.backgroundActor(ctx, tx, r.Mutation.Owner); err != nil {
		return out, err
	}
	out = liveAccessFacts{Class: a, Work: r.Mutation.Work, Actor: actor, Authority: authority, Email: strings.ToLower(actor.Email)}
	now, err := scheduleClock(ctx, tx)
	if err != nil {
		return out, err
	}
	if purpose == "join" {
		if _, err = s.learningAt(ctx, tx, session, a.Class.BatchID, true, p); err != nil {
			return out, err
		}
	} else if actor.Role == "super_admin" {
		if actor.ID != r.Mutation.Owner.AccountID {
			return out, identity.ErrForbidden
		}
		out.ProviderUserID, out.Email = owner.Facts.UserID, owner.Facts.Email
	} else {
		var expected live.Authority
		switch actor.ID {
		case a.Class.InstructorID:
			expected = r.Mutation.Instructor
			out.ProviderUserID, out.Email = a.ProviderInstructorID, a.ProviderInstructorEmail
		default:
			if a.Class.SubstituteID == nil || actor.ID != *a.Class.SubstituteID {
				return out, identity.ErrForbidden
			}
			if !a.SubstituteFrom.IsZero() && (now.Before(a.SubstituteFrom) || !now.Before(a.SubstituteUntil)) {
				return out, identity.ErrForbidden
			}
			expected = r.Mutation.Substitute
			out.ProviderUserID, out.Email = a.ProviderSubstituteID, a.ProviderSubstituteEmail
		}
		if expected != authority {
			return out, identity.ErrForbidden
		}
		own, err := s.schedulePersonHost(ctx, tx, actor.ID)
		if err != nil {
			return out, err
		}
		if own.Request.Mutation.Binding != authority || own.Facts.UserID != out.ProviderUserID || own.Facts.Email != out.Email || own.Facts.AccountID != s.options.ProviderAccountID {
			return out, live.ErrJoinUnavailable
		}
		if err = scheduleAssignment(ctx, tx, a.Class.CourseID, a.Class.BatchID, actor.ID, now, now.Add(time.Microsecond)); err != nil {
			return out, err
		}
	}
	state, err := s.liveSessionAt(ctx, tx, a)
	if err != nil {
		return out, err
	}
	if purpose == "join" {
		if _, err = s.learningAt(ctx, tx, session, a.Class.BatchID, true, p); err != nil {
			return out, err
		}
	}
	// Purchase row waits can outlive the owner's security and readiness evidence.
	owner, err = s.hostAt(ctx, tx, a.Class.HostAccountID, true)
	if err != nil {
		return out, err
	}
	if owner.Account.Status != "ready" || owner.Facts == nil || owner.Request.Mutation.Binding != r.Mutation.Owner || owner.Facts.UserID != a.ProviderOwnerID || owner.Facts.AccountID != s.options.ProviderAccountID {
		return out, live.ErrJoinUnavailable
	}
	if _, err = s.backgroundActor(ctx, tx, r.Mutation.Owner); err != nil {
		return out, err
	}
	if purpose == "start" && actor.Role == "instructor" {
		own, err := s.schedulePersonHost(ctx, tx, actor.ID)
		if err != nil {
			return out, err
		}
		if own.Request.Mutation.Binding != authority || own.Facts.UserID != out.ProviderUserID || own.Facts.Email != out.Email || own.Facts.AccountID != s.options.ProviderAccountID {
			return out, live.ErrJoinUnavailable
		}
	}
	_, fresh, err := s.browserActor(ctx, tx, session)
	if err != nil {
		return out, err
	}
	if fresh != authority {
		return out, identity.ErrForbidden
	}
	now, err = scheduleClock(ctx, tx)
	if err != nil {
		return out, err
	}
	if window && !liveWindowAllows(a, state, purpose, now) {
		return out, live.ErrJoinUnavailable
	}
	if purpose == "start" && actor.Role == "instructor" {
		if a.Class.SubstituteID != nil && actor.ID == *a.Class.SubstituteID && !a.SubstituteFrom.IsZero() && (now.Before(a.SubstituteFrom) || !now.Before(a.SubstituteUntil)) {
			return out, identity.ErrForbidden
		}
		if err = scheduleAssignment(ctx, tx, a.Class.CourseID, a.Class.BatchID, actor.ID, now, now.Add(time.Microsecond)); err != nil {
			return out, err
		}
	}
	out.CheckedAt = now
	out.Class.ProviderOccurrenceID = state.OccurrenceID
	out.Class.Class.ActualStartedAt, out.Class.Class.ActualEndedAt = state.StartedAt, state.EndedAt
	return out, nil
}
