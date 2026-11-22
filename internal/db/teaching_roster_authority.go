package db

import (
	"context"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/Ayash-Bera/lawyerbano/internal/teaching"
	"github.com/jackc/pgx/v5"
)

type teachingWindow struct {
	start time.Time
	end   *time.Time
}

func (w teachingWindow) current(now time.Time) bool {
	return !w.start.IsZero() && !now.Before(w.start) && (w.end == nil || now.Before(*w.end))
}

type teachingCut struct {
	actor           models.Account
	session         identity.Session
	securityChecked time.Time
	assignments     [][]teachingWindow
	substitutes     []teachingWindow
	enrollments     []teachingWindow
	clockAt         time.Time
	clockStarted    time.Time
}

func (s *TeachingStore) cut(ctx context.Context, tx pgx.Tx, session identity.Session) (*teachingCut, error) {
	a, authority, err := s.access.browserActor(ctx, tx, session, "super_admin", "admin", "instructor")
	if err != nil {
		return nil, err
	}
	current, pending, err := scanSession(tx.QueryRow(ctx, sessionSelect+" WHERE s.id=$1 FOR SHARE OF s", session.ID))
	if err != nil {
		return nil, err
	}
	if pending || current.Rotating || current.Account.ID != a.ID || current.Generation != session.Generation || current.AccessHash != session.AccessHash {
		return nil, identity.ErrSessionStale
	}
	cut := &teachingCut{actor: a, session: current}
	err = tx.QueryRow(ctx, `SELECT checked_at FROM app.identity_security WHERE issuer=$1 AND subject=$2
 AND exists_at_provider AND NOT blocked AND password_reset=$3 FOR SHARE`, authority.Issuer, authority.Subject, authority.PasswordReset).Scan(&cut.securityChecked)
	if err != nil {
		return nil, identity.ErrSecurityUnavailable
	}
	return cut, nil
}

func (cut *teachingCut) assignment(ctx context.Context, tx pgx.Tx, course, batch string, class bool) error {
	if cut.actor.Role != "instructor" {
		return nil
	}
	// Capture before receipt validation so a later start cannot extend authority.
	rows, err := tx.Query(ctx, `SELECT i.starts_at,i.expires_at FROM app.instructor_assignments i
 JOIN app.security_operations o ON o.id=i.operation_id AND o.kind='catalogue_assignment_create' AND o.state='confirmed'
 JOIN app.accounts g ON g.id=i.grantor_id AND g.role='super_admin' AND NOT g.blocked AND g.security_pending IS NULL
 WHERE i.account_id=$1 AND i.course_id=$2 AND (i.batch_id=$3 OR ($4 AND i.batch_id IS NULL)) AND i.revoked_at IS NULL
 AND i.starts_at<=clock_timestamp() AND (i.expires_at IS NULL OR i.expires_at>clock_timestamp()) ORDER BY i.id LIMIT 501`, cut.actor.ID, course, batch, class)
	if err != nil {
		return err
	}
	windows, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (teachingWindow, error) {
		var w teachingWindow
		err := r.Scan(&w.start, &w.end)
		return w, err
	})
	if err != nil {
		return err
	}
	if len(windows) == 0 {
		return teaching.ErrNotFound
	}
	if len(windows) > 500 {
		return live.ErrRecovery
	}
	cut.assignments = append(cut.assignments, windows)
	return nil
}

func (cut *teachingCut) class(ctx context.Context, tx pgx.Tx, c scheduling.ClassAccess) error {
	if err := cut.assignment(ctx, tx, c.Class.CourseID, c.Class.BatchID, true); err != nil {
		return err
	}
	if cut.actor.Role == "instructor" && cut.actor.ID != c.Class.InstructorID {
		from, until := c.SubstituteFrom, c.SubstituteUntil
		if from.IsZero() {
			from, until = c.Class.StartsAt, c.Class.EndsAt
		}
		cut.substitutes = append(cut.substitutes, teachingWindow{from, &until})
	}
	return nil
}

func (cut *teachingCut) validAt(now time.Time) error {
	if !liveSession(cut.session, now) {
		return identity.ErrSessionStale
	}
	if cut.securityChecked.IsZero() || cut.securityChecked.After(now) || !now.Before(cut.securityChecked.Add(identity.SecurityFreshness)) {
		return identity.ErrSecurityUnavailable
	}
	for _, group := range cut.assignments {
		allowed := false
		for _, w := range group {
			allowed = allowed || w.current(now)
		}
		if !allowed {
			return teaching.ErrNotFound
		}
	}
	for _, w := range cut.substitutes {
		if !w.current(now) {
			return teaching.ErrNotFound
		}
	}
	for _, w := range cut.enrollments {
		if !w.current(now) {
			return identity.ErrForbidden
		}
	}
	return nil
}

func (cut *teachingCut) finish(ctx context.Context, tx pgx.Tx) error {
	// No protected reads follow this shared clock for every retained lifetime.
	cut.clockStarted = time.Now()
	now, err := scheduleClock(ctx, tx)
	if err != nil {
		return err
	}
	cut.clockAt = now
	return cut.validAt(now)
}

func (cut *teachingCut) delivered() error {
	if cut == nil || cut.clockAt.IsZero() || cut.clockStarted.IsZero() {
		return teaching.ErrUnavailable
	}
	// Include clock-query and commit waits conservatively, using monotonic elapsed time.
	return cut.validAt(cut.clockAt.Add(time.Since(cut.clockStarted)))
}
