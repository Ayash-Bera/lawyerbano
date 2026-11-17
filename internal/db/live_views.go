package db

import (
	"context"
	"errors"
	"sort"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/jackc/pgx/v5"
)

type LiveRepository struct{ *LiveStore }

func NewLiveRepository(s *LiveStore) *LiveRepository { return &LiveRepository{s} }

func (r *LiveRepository) Class(ctx context.Context, session identity.Session, id string) (scheduling.Class, error) {
	return r.viewClass(ctx, session, id, false)
}
func (r *LiveRepository) StaffClass(ctx context.Context, session identity.Session, id string) (scheduling.Class, error) {
	return r.viewClass(ctx, session, id, true)
}
func (r *LiveRepository) Classes(ctx context.Context, session identity.Session, filter scheduling.ClassFilter) (scheduling.ClassPage, error) {
	return r.viewClasses(ctx, session, filter, false)
}
func (r *LiveRepository) StaffClasses(ctx context.Context, session identity.Session, filter scheduling.ClassFilter) (scheduling.ClassPage, error) {
	return r.viewClasses(ctx, session, filter, true)
}

func (r *LiveRepository) readyViews(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if r == nil || r.LiveStore == nil || r.pool == nil || r.accounts == nil {
		return live.ErrUnavailable
	}
	return nil
}

func (r *LiveRepository) viewClass(ctx context.Context, session identity.Session, id string, staff bool) (scheduling.Class, error) {
	if ctx == nil || !canonicalID(id) {
		return scheduling.Class{}, live.ErrValidation
	}
	if err := r.readyViews(ctx); err != nil {
		return scheduling.Class{}, err
	}
	page, err := r.readLiveViews(ctx, session, id, scheduling.ClassFilter{Limit: 1}, staff)
	if err == nil {
		return page.Classes[0], nil
	}
	if liveViewHold(err) {
		if current := r.liveViewRecoveryStaff(ctx, session, err); current != nil {
			return scheduling.Class{}, scheduleError(current)
		}
		c, current := r.LiveStore.StaffClass(ctx, session, id)
		if current == nil {
			liveViewHeld(&c)
			return c, nil
		}
		err = current
	}
	return scheduling.Class{}, scheduleError(err)
}

func (r *LiveRepository) viewClasses(ctx context.Context, session identity.Session, filter scheduling.ClassFilter, staff bool) (scheduling.ClassPage, error) {
	empty := scheduling.ClassPage{Classes: []scheduling.Class{}}
	if ctx == nil || filter.Limit < 1 || filter.Limit > 100 || filter.BatchID != "" && !canonicalID(filter.BatchID) || filter.Cursor != "" && !canonicalID(filter.Cursor) || filter.From.IsZero() != filter.To.IsZero() || !filter.From.IsZero() && !filter.To.After(filter.From) {
		return empty, live.ErrValidation
	}
	if err := r.readyViews(ctx); err != nil {
		return empty, err
	}
	page, err := r.readLiveViews(ctx, session, "", filter, staff)
	if err == nil {
		return page, nil
	}
	if liveViewHold(err) {
		if current := r.liveViewRecoveryStaff(ctx, session, err); current != nil {
			return empty, scheduleError(current)
		}
		page, err = r.LiveStore.StaffClasses(ctx, session, filter)
		if err == nil {
			for i := range page.Classes {
				liveViewHeld(&page.Classes[i])
			}
			return page, nil
		}
	}
	return empty, scheduleError(err)
}

func (r *LiveRepository) readLiveViews(ctx context.Context, session identity.Session, id string, filter scheduling.ClassFilter, staff bool) (scheduling.ClassPage, error) {
	if !canonicalID(session.Account.ID) {
		return scheduling.ClassPage{}, identity.ErrSessionStale
	}
	p, err := r.captureLiveViewProof(ctx)
	if err != nil {
		return scheduling.ClassPage{}, err
	}
	return withTx(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) (scheduling.ClassPage, error) {
		out := scheduling.ClassPage{Classes: []scheduling.Class{}}
		if err := r.checkLiveViewProof(ctx, tx, p); err != nil {
			return out, err
		}
		actor, err := r.accounts.currentActor(ctx, tx, session, false)
		if err != nil {
			return out, err
		}
		authority, err := liveAuthorityAt(ctx, tx, actor.ID)
		if err != nil {
			return out, err
		}
		if staff && actor.Role != "super_admin" && actor.Role != "admin" {
			return out, identity.ErrForbidden
		}
		ids := []string{id}
		if id == "" {
			var err error
			ids, err = liveViewCandidates(ctx, tx, filter)
			if err != nil {
				return out, err
			}
		}
		if err := r.lockLiveViews(ctx, tx, session, ids); err != nil {
			return out, err
		}
		current, fresh, err := r.browserActor(ctx, tx, session)
		if err != nil {
			return out, err
		}
		if fresh != authority || current.Role != actor.Role || current.Revision != actor.Revision {
			return out, identity.ErrForbidden
		}
		facts := []liveAccessFacts{}
		for _, classID := range ids {
			v, err := r.liveViewAt(ctx, tx, session, classID, p)
			if err != nil {
				if id == "" && errors.Is(err, live.ErrNotFound) {
					continue
				}
				return out, err
			}
			c := v.Class.Class
			if !filter.From.IsZero() && (!c.StartsAt.Before(filter.To) || !c.EndsAt.After(filter.From)) {
				continue
			}
			if len(facts) == filter.Limit {
				next := facts[len(facts)-1].Class.Class.ID
				out.NextCursor = &next
				break
			}
			facts = append(facts, v)
		}
		if err = r.liveViewCapacities(ctx, tx, facts, p.Learning); err != nil {
			return out, err
		}
		for i := range facts {
			if err = r.projectLiveView(ctx, tx, session, &facts[i]); err != nil {
				return out, err
			}
			c := &facts[i].Class.Class
			if n := c.Capacity.EntitledStudents; n != nil {
				c.Capacity = scheduling.EvaluateCapacity(c.Capacity.Purchased, *n, c.Capacity.StaffConnections)
			}
			if err = r.liveViewActions(ctx, tx, session, &facts[i], p.Learning); err != nil {
				return out, err
			}
		}
		for i := range facts {
			if err = r.liveViewCurrent(ctx, tx, session, &facts[i], p.Learning); err != nil {
				return out, err
			}
		}
		current, fresh, err = r.browserActor(ctx, tx, session)
		if err != nil {
			return out, err
		}
		if fresh != authority || current.Role != actor.Role || current.Revision != actor.Revision {
			return out, identity.ErrForbidden
		}
		now, err := scheduleClock(ctx, tx)
		if err != nil {
			return out, err
		}
		for _, v := range facts {
			c := v.Class.Class
			state := liveSessionState{StartedAt: c.ActualStartedAt, EndedAt: c.ActualEndedAt}
			c.AllowedActions.Join = c.AllowedActions.Join && liveWindowAllows(v.Class, state, "join", now)
			c.AllowedActions.Start = c.AllowedActions.Start && liveWindowAllows(v.Class, state, "start", now)
			c.AllowedActions.Teach = c.AllowedActions.Teach && liveWindowAllows(v.Class, state, "start", now)
			c.ServerNow = now
			out.Classes = append(out.Classes, c)
		}
		return out, nil
	})
}

func (s *LiveStore) liveViewCapacities(ctx context.Context, tx pgx.Tx, facts []liveAccessFacts, p learningProof) error {
	counts := make(map[string]*int, len(facts))
	var batches []string
	for _, v := range facts {
		id := v.Class.Class.BatchID
		if _, found := counts[id]; !found {
			counts[id] = nil
			batches = append(batches, id)
		}
	}
	sort.Strings(batches)
	// Acquire every cohort's rows before sampling counts so a later wait cannot stale an earlier count.
	for _, id := range batches {
		if _, err := s.liveEntitledCountAt(ctx, tx, id, p); err != nil {
			return err
		}
	}
	for _, id := range batches {
		n, err := s.liveEntitledCountAt(ctx, tx, id, p)
		if err != nil {
			return err
		}
		counts[id] = n
	}
	for i := range facts {
		c := &facts[i].Class.Class
		c.Capacity.EntitledStudents, c.Capacity.Status = counts[c.BatchID], "unknown"
	}
	return nil
}

func liveViewCandidates(ctx context.Context, tx pgx.Tx, filter scheduling.ClassFilter) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT id FROM app.classes WHERE ($1='' OR batch_id=NULLIF($1,'')::uuid) AND ($2='' OR id>NULLIF($2,'')::uuid) ORDER BY id LIMIT 501`, filter.BatchID, filter.Cursor)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
		if len(ids) > 500 {
			return nil, live.ErrRecovery
		}
	}
	return ids, rows.Err()
}

func (s *LiveStore) projectLiveView(ctx context.Context, tx pgx.Tx, session identity.Session, v *liveAccessFacts) error {
	c := &v.Class.Class
	if err := s.scheduleClassProjection(ctx, tx, session, c, true); err != nil {
		return err
	}
	state, err := s.liveSessionAt(ctx, tx, v.Class)
	if err != nil {
		return err
	}
	activity, _, err := s.liveActivityAt(ctx, tx, v.Class)
	if err != nil {
		return err
	}
	events, err := s.liveEventRecords(ctx, tx, "")
	if err != nil {
		return err
	}
	scoped := []liveAppliedEvent{}
	for _, event := range events {
		if event.ClassID == c.ID {
			scoped = append(scoped, event)
		}
	}
	now, err := scheduleClock(ctx, tx)
	if err != nil {
		return err
	}
	recording := liveRecordingProjection(scoped, state.OccurrenceID, now)
	c.ActualStartedAt, c.ActualEndedAt = state.StartedAt, state.EndedAt
	c.TeachingState, c.RecordingStatus = activity.TeachingState, activity.RecordingStatus
	if !recording.At.IsZero() {
		at := recording.At
		c.RecordingEvidenceAt = &at
	}
	v.Class.ProviderOccurrenceID = state.OccurrenceID
	return nil
}

func (s *LiveStore) liveViewActions(ctx context.Context, tx pgx.Tx, session identity.Session, v *liveAccessFacts, p learningProof) error {
	c := &v.Class.Class
	if v.Actor.Role == "admin" {
		c.AllowedActions = scheduling.Actions{}
		return nil
	}
	if c.OperationStatus != "confirmed" || c.ActualEndedAt != nil {
		return nil
	}
	purpose := "start"
	if v.Actor.Role == "student" {
		purpose = "join"
	}
	_, err := s.liveAccessAt(ctx, tx, session, c.ID, c.Revision, purpose, p, true)
	if err != nil {
		if liveViewActionDenied(err) {
			return nil
		}
		return err
	}
	if purpose == "join" {
		c.AllowedActions.Join = true
		return nil
	}
	c.AllowedActions.Start = true
	_, err = s.liveTeachingAccess(ctx, tx, session, c.ID, c.Revision, p)
	if err == nil {
		c.AllowedActions.Teach = true
		return nil
	}
	if liveViewActionDenied(err) {
		return nil
	}
	return err
}
