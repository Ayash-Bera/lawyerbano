package db

import (
	"context"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/jackc/pgx/v5"
)

type liveViewProof struct {
	Live     liveProof
	Learning learningProof
}

func (s *LiveStore) captureLiveViewProof(ctx context.Context) (liveViewProof, error) {
	var p liveViewProof
	var err error
	p.Live, err = s.proof(ctx, "", "")
	if err == nil {
		p.Learning, err = s.learningProof(ctx)
	}
	return p, err
}

func (s *LiveStore) checkLiveViewProof(ctx context.Context, tx pgx.Tx, p liveViewProof) error {
	if err := s.checkProof(ctx, tx, p.Live); err != nil {
		return err
	}
	if s.payments == nil {
		return live.ErrRecovery
	}
	epoch, stamp, err := s.payments.lock(ctx, tx)
	if err != nil {
		return err
	}
	if epoch != p.Live.History.Epoch || epoch != p.Learning.Security.Epoch || epoch != p.Learning.Finance.Epoch || stamp != p.Learning.Finance.Revision {
		return live.ErrRecovery
	}
	if err = exportSecurityCurrent(ctx, tx, p.Learning.Security); err != nil {
		return err
	}
	return learningFinanceCurrent(ctx, tx, p.Learning.Finance)
}

// Lists acquire the complete union before any per-class row or admission wait.
func (s *LiveStore) lockLiveViews(ctx context.Context, tx pgx.Tx, session identity.Session, ids []string) error {
	anchors := []string{session.Account.ID}
	var keys []string
	for _, id := range ids {
		a, err := s.scheduleClass(ctx, tx, id, false)
		if err != nil {
			return err
		}
		r, err := scheduleRequestAt(ctx, tx, a.RequestOperationID)
		if err != nil {
			return err
		}
		accounts, resources, err := scheduleLockPlan(ctx, tx, r.Mutation)
		if err != nil {
			return err
		}
		anchors, keys = append(anchors, accounts...), append(keys, resources...)
	}
	if err := lockAnchors(ctx, tx, false, anchors...); err != nil {
		return err
	}
	return scheduleLocks(ctx, tx, keys...)
}

func (s *LiveStore) liveViewAt(ctx context.Context, tx pgx.Tx, session identity.Session, classID string, p liveViewProof) (liveAccessFacts, error) {
	if !canonicalID(classID) || !canonicalID(session.Account.ID) {
		return liveAccessFacts{}, live.ErrValidation
	}
	if err := s.checkLiveViewProof(ctx, tx, p); err != nil {
		return liveAccessFacts{}, err
	}
	actor, err := s.accounts.currentActor(ctx, tx, session, false)
	if err != nil {
		return liveAccessFacts{}, err
	}
	authority, err := liveAuthorityAt(ctx, tx, actor.ID)
	if err != nil {
		return liveAccessFacts{}, err
	}
	if err := s.lockLiveViews(ctx, tx, session, []string{classID}); err != nil {
		return liveAccessFacts{}, err
	}
	a, err := s.scheduleClass(ctx, tx, classID, true)
	if err != nil {
		return liveAccessFacts{}, err
	}
	r, err := scheduleRequestAt(ctx, tx, a.RequestOperationID)
	if err != nil {
		return liveAccessFacts{}, err
	}
	out := liveAccessFacts{Class: a, Work: r.Mutation.Work, Actor: actor, Authority: authority}
	if err = s.liveViewCurrent(ctx, tx, session, &out, p.Learning); err != nil {
		return liveAccessFacts{}, err
	}
	return out, nil
}

func (s *LiveStore) liveViewCurrent(ctx context.Context, tx pgx.Tx, session identity.Session, facts *liveAccessFacts, p learningProof) error {
	actor, authority, err := s.browserActor(ctx, tx, session)
	if err != nil {
		return err
	}
	if authority != facts.Authority || actor.Role != facts.Actor.Role || actor.Revision != facts.Actor.Revision {
		return identity.ErrForbidden
	}
	c := facts.Class.Class
	switch actor.Role {
	case "student":
		if _, err = s.learningAt(ctx, tx, session, c.BatchID, true, p); err != nil {
			// Preserve authentication errors; conceal only a current actor's missing scope.
			if errors.Is(err, identity.ErrForbidden) {
				if _, _, currentErr := s.browserActor(ctx, tx, session); currentErr != nil {
					return currentErr
				}
				return live.ErrNotFound
			}
			return err
		}
	case "instructor":
		if actor.ID != c.InstructorID && (c.SubstituteID == nil || actor.ID != *c.SubstituteID) {
			return live.ErrNotFound
		}
	case "super_admin", "admin":
	default:
		return identity.ErrForbidden
	}
	actor, authority, err = s.browserActor(ctx, tx, session)
	if err != nil {
		return err
	}
	if authority != facts.Authority || actor.Role != facts.Actor.Role || actor.Revision != facts.Actor.Revision {
		return identity.ErrForbidden
	}
	now, err := scheduleClock(ctx, tx)
	if err != nil {
		return err
	}
	if actor.Role == "instructor" {
		if err = scheduleAssignment(ctx, tx, c.CourseID, c.BatchID, actor.ID, now, now.Add(time.Microsecond)); err != nil {
			if errors.Is(err, identity.ErrForbidden) {
				return live.ErrNotFound
			}
			return err
		}
	}
	facts.CheckedAt = now
	return nil
}

func liveViewHold(err error) bool {
	return errors.Is(err, live.ErrRecovery) || errors.Is(err, checkout.ErrRecovery) || errors.Is(err, identity.ErrRecoveryUnavailable)
}

// Recovery metadata still requires current staff authority and independently verified security.
func (s *LiveStore) liveViewRecoveryStaff(ctx context.Context, session identity.Session, original error) error {
	p, err := s.securityProof(ctx)
	if err != nil {
		return err
	}
	return withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.accounts.lockGuard(ctx, tx); err != nil {
			return err
		}
		var epoch int64
		if err := tx.QueryRow(ctx, "SELECT app.lock_recovery_epoch()").Scan(&epoch); err != nil {
			return err
		}
		if err := exportSecurityCurrent(ctx, tx, p); err != nil {
			return err
		}
		actor, _, err := s.browserActor(ctx, tx, session)
		if err != nil {
			return err
		}
		if actor.Role != "super_admin" && actor.Role != "admin" {
			return original
		}
		return nil
	})
}

func liveViewActionDenied(err error) bool {
	return errors.Is(err, live.ErrJoinUnavailable) || errors.Is(err, live.ErrUnavailable) || errors.Is(err, identity.ErrForbidden)
}

func liveViewHeld(c *scheduling.Class) {
	c.AllowedActions = scheduling.Actions{}
	c.Capacity.EntitledStudents = nil
	for _, blocker := range c.Blockers {
		if blocker == "recovery_required" {
			return
		}
	}
	c.Blockers = append(c.Blockers, "recovery_required")
}
