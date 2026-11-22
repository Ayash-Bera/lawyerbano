package db

import (
	"context"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/Ayash-Bera/lawyerbano/internal/teaching"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type TeachingStore struct{ access *LiveStore }

func teachingTx[T any](ctx context.Context, pool *pgxpool.Pool, cut **teachingCut, read func(context.Context, pgx.Tx) (T, error)) (T, error) {
	out, err := withTx(ctx, pool, read)
	if err == nil {
		err = (*cut).delivered()
	}
	if err != nil {
		var zero T
		return zero, err
	}
	return out, nil
}

func NewTeachingStore(pool *pgxpool.Pool, accounts *IdentityStore, payments *PaymentStore, journal recovery.EvidenceJournal) *TeachingStore {
	return &TeachingStore{access: NewLiveStore(pool, accounts, payments, journal, LiveOptions{})}
}

type teachingProof struct {
	learning learningProof
	live     *liveProof
}

func (s *TeachingStore) proof(ctx context.Context, classes bool) (teachingProof, error) {
	var p teachingProof
	if ctx == nil {
		return p, teaching.ErrValidation
	}
	if s == nil || s.access == nil || s.access.pool == nil || s.access.accounts == nil || s.access.payments == nil {
		return p, teaching.ErrUnavailable
	}
	var err error
	if classes {
		var v liveViewProof
		v, err = s.access.captureLiveViewProof(ctx)
		p.learning, p.live = v.Learning, &v.Live
	} else {
		p.learning, err = s.access.learningProof(ctx)
	}
	return p, err
}

func (s *TeachingStore) currentProof(ctx context.Context, tx pgx.Tx, p teachingProof) error {
	if p.live != nil {
		return s.access.checkLiveViewProof(ctx, tx, liveViewProof{Live: *p.live, Learning: p.learning})
	}
	epoch, revision, err := s.access.payments.lock(ctx, tx)
	if err != nil {
		return err
	}
	if epoch != p.learning.Security.Epoch || epoch != p.learning.Finance.Epoch || revision != p.learning.Finance.Revision {
		return live.ErrRecovery
	}
	if err = exportSecurityCurrent(ctx, tx, p.learning.Security); err != nil {
		return err
	}
	return learningFinanceCurrent(ctx, tx, p.learning.Finance)
}

// Build the full anchor set before resource locks, including class participants.
func (s *TeachingStore) locks(ctx context.Context, tx pgx.Tx, session identity.Session, classes, learners []string) error {
	anchors := append([]string{session.Account.ID}, learners...)
	rows, err := tx.Query(ctx, `SELECT DISTINCT grantor_id FROM app.instructor_assignments WHERE account_id=$1 ORDER BY grantor_id LIMIT 501`, session.Account.ID)
	if err != nil {
		return err
	}
	grantors, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	if len(grantors) > 500 {
		return live.ErrRecovery
	}
	anchors = append(anchors, grantors...)
	var keys []string
	for _, id := range classes {
		c, err := s.access.scheduleClass(ctx, tx, id, false)
		if err != nil {
			return err
		}
		r, err := scheduleRequestAt(ctx, tx, c.RequestOperationID)
		if err != nil {
			return err
		}
		a, k, err := scheduleLockPlan(ctx, tx, r.Mutation)
		if err != nil {
			return err
		}
		anchors, keys = append(anchors, a...), append(keys, k...)
	}
	if err = lockAnchors(ctx, tx, false, anchors...); err != nil {
		return err
	}
	return scheduleLocks(ctx, tx, keys...)
}

func teachingRole(a models.Account) error {
	if a.Role != "super_admin" && a.Role != "admin" && a.Role != "instructor" {
		return identity.ErrForbidden
	}
	return nil
}

func (s *TeachingStore) batch(ctx context.Context, tx pgx.Tx, cut *teachingCut, id string) (teaching.Batch, error) {
	var b teaching.Batch
	err := tx.QueryRow(ctx, `SELECT id,course_id,title FROM app.batches WHERE id=$1 FOR SHARE`, id).Scan(&b.ID, &b.CourseID, &b.Title)
	if errors.Is(err, pgx.ErrNoRows) {
		return b, teaching.ErrNotFound
	}
	if err != nil {
		return b, err
	}
	if cut.actor.Role == "instructor" {
		if err = cut.assignment(ctx, tx, b.CourseID, b.ID, false); err != nil {
			return b, err
		}
		err = discussionAssignment(ctx, tx, cut.actor.ID, b.CourseID, b.ID)
		if errors.Is(err, identity.ErrForbidden) {
			err = teaching.ErrNotFound
		}
	}
	return b, err
}

func (s *TeachingStore) class(ctx context.Context, tx pgx.Tx, cut *teachingCut, id, batch string) (scheduling.ClassAccess, error) {
	c, err := s.access.scheduleClass(ctx, tx, id, true)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, teaching.ErrNotFound
	}
	if err != nil {
		return c, err
	}
	if batch != "" && c.Class.BatchID != batch {
		return c, teaching.ErrNotFound
	}
	if c.Class.OperationStatus != "confirmed" || len(c.Class.Blockers) > 0 {
		return c, live.ErrRecovery
	}
	if c.Class.State == scheduling.Canceled || c.Class.State == scheduling.Replaced {
		return c, teaching.ErrNotFound
	}
	assignments, substitutes := len(cut.assignments), len(cut.substitutes)
	if err = cut.class(ctx, tx, c); err == nil {
		err = s.classAuthority(ctx, tx, cut.actor, c)
	}
	if err != nil {
		cut.assignments, cut.substitutes = cut.assignments[:assignments], cut.substitutes[:substitutes]
		return c, err
	}
	return c, nil
}

func (s *TeachingStore) classAuthority(ctx context.Context, tx pgx.Tx, a models.Account, c scheduling.ClassAccess) error {
	if a.Role != "instructor" {
		return teachingRole(a)
	}
	now, err := scheduleClock(ctx, tx)
	if err != nil {
		return err
	}
	if a.ID != c.Class.InstructorID {
		if c.Class.SubstituteID == nil || a.ID != *c.Class.SubstituteID {
			return teaching.ErrNotFound
		}
		from, until := c.SubstituteFrom, c.SubstituteUntil
		if from.IsZero() {
			from, until = c.Class.StartsAt, c.Class.EndsAt
		}
		if now.Before(from) || !now.Before(until) {
			return teaching.ErrNotFound
		}
	}
	err = scheduleAssignment(ctx, tx, c.Class.CourseID, c.Class.BatchID, a.ID, now, now.Add(time.Microsecond))
	if errors.Is(err, identity.ErrForbidden) {
		return teaching.ErrNotFound
	}
	if err != nil {
		return err
	}
	var currentGrantor bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.instructor_assignments i
 JOIN app.accounts g ON g.id=i.grantor_id AND g.role='super_admin' AND NOT g.blocked AND g.security_pending IS NULL
 WHERE i.account_id=$1 AND i.course_id=$2 AND (i.batch_id IS NULL OR i.batch_id=$3) AND i.revoked_at IS NULL
 AND i.starts_at<=clock_timestamp() AND (i.expires_at IS NULL OR i.expires_at>clock_timestamp()))`, a.ID, c.Class.CourseID, c.Class.BatchID).Scan(&currentGrantor)
	if err != nil {
		return err
	}
	if !currentGrantor {
		return teaching.ErrNotFound
	}
	return nil
}

func (s *TeachingStore) Batches(ctx context.Context, session identity.Session, q teaching.Query) (teaching.Page[teaching.Batch], error) {
	var zero teaching.Page[teaching.Batch]
	if q.Validate() != nil || ctx == nil {
		return zero, teaching.ErrValidation
	}
	p, err := s.proof(ctx, false)
	if err != nil {
		return zero, err
	}
	var cut *teachingCut
	return teachingTx(ctx, s.access.pool, &cut, func(ctx context.Context, tx pgx.Tx) (teaching.Page[teaching.Batch], error) {
		page := teaching.Page[teaching.Batch]{Items: []teaching.Batch{}}
		if err := s.currentProof(ctx, tx, p); err != nil {
			return zero, err
		}
		a, err := s.access.accounts.currentActor(ctx, tx, session, false)
		if err != nil {
			return zero, err
		}
		if err = teachingRole(a); err != nil {
			return zero, err
		}
		if err = s.locks(ctx, tx, session, nil, nil); err != nil {
			return zero, err
		}
		cut, err = s.cut(ctx, tx, session)
		if err != nil {
			return zero, err
		}
		rows, err := tx.Query(ctx, `SELECT b.id FROM app.batches b WHERE ($1='' OR b.id>NULLIF($1,'')::uuid)
 AND ($2 IN ('super_admin','admin') OR EXISTS(SELECT 1 FROM app.instructor_assignments i WHERE i.batch_id=b.id AND i.course_id=b.course_id
 AND i.account_id=$3 AND i.revoked_at IS NULL AND i.starts_at<=clock_timestamp() AND (i.expires_at IS NULL OR i.expires_at>clock_timestamp()))) ORDER BY b.id LIMIT $4`, q.After, a.Role, a.ID, q.Limit+1)
		if err != nil {
			return zero, err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return zero, err
		}
		for _, id := range ids {
			b, err := s.batch(ctx, tx, cut, id)
			if err != nil {
				return zero, err
			}
			page.Items = append(page.Items, b)
		}
		if err = s.currentProof(ctx, tx, p); err != nil {
			return zero, err
		}
		if len(page.Items) > q.Limit {
			page.Items = page.Items[:q.Limit]
			page.NextCursor = &page.Items[q.Limit-1].ID
		}
		if err = cut.finish(ctx, tx); err != nil {
			return zero, err
		}
		return page, nil
	})
}

func (s *TeachingStore) Classes(ctx context.Context, session identity.Session, q teaching.Query) (teaching.Page[teaching.Class], error) {
	var zero teaching.Page[teaching.Class]
	if q.Validate() != nil || ctx == nil {
		return zero, teaching.ErrValidation
	}
	p, err := s.proof(ctx, true)
	if err != nil {
		return zero, err
	}
	var cut *teachingCut
	return teachingTx(ctx, s.access.pool, &cut, func(ctx context.Context, tx pgx.Tx) (teaching.Page[teaching.Class], error) {
		page := teaching.Page[teaching.Class]{Items: []teaching.Class{}}
		if err := s.currentProof(ctx, tx, p); err != nil {
			return zero, err
		}
		a, err := s.access.accounts.currentActor(ctx, tx, session, false)
		if err != nil {
			return zero, err
		}
		if err = teachingRole(a); err != nil {
			return zero, err
		}
		ids, err := liveViewCandidates(ctx, tx, scheduling.ClassFilter{Cursor: q.After})
		if err != nil {
			return zero, err
		}
		if err = s.locks(ctx, tx, session, ids, nil); err != nil {
			return zero, err
		}
		cut, err = s.cut(ctx, tx, session)
		if err != nil {
			return zero, err
		}
		for _, id := range ids {
			c, err := s.class(ctx, tx, cut, id, "")
			if errors.Is(err, teaching.ErrNotFound) {
				continue
			}
			if err != nil {
				return zero, err
			}
			page.Items = append(page.Items, teaching.Class{ID: c.Class.ID, CourseID: c.Class.CourseID, BatchID: c.Class.BatchID, Title: c.Class.Title, StartsAt: c.Class.StartsAt, EndsAt: c.Class.EndsAt})
			if len(page.Items) > q.Limit {
				break
			}
		}
		if err = s.currentProof(ctx, tx, p); err != nil {
			return zero, err
		}
		if len(page.Items) > q.Limit {
			page.Items = page.Items[:q.Limit]
			page.NextCursor = &page.Items[q.Limit-1].ID
		}
		if err = cut.finish(ctx, tx); err != nil {
			return zero, err
		}
		return page, nil
	})
}

var _ teaching.Repository = (*TeachingStore)(nil)
