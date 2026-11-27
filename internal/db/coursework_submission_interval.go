package db

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/authorization"
	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type submissionAuthorityInterval struct {
	session, security, scope time.Time
	role                     string
	securityRevision         uint64
	securityChecked          time.Time
	requestDeadline          time.Time
	initialized              bool
	cancel                   context.CancelFunc
	timer                    *time.Timer
	armedUntil               time.Time
}

func withSubmissionAuthority[T any](parent context.Context, pool *pgxpool.Pool, mutation bool, fn func(context.Context, pgx.Tx, *submissionAuthorityInterval) (T, error)) (T, error) {
	var zero T
	interval := &submissionAuthorityInterval{}
	attempted := false
	value, err := func() (value T, result error) {
		ctx, cancel := context.WithTimeout(parent, 15*time.Second)
		defer cancel()
		interval.cancel = cancel
		defer func() {
			if interval.timer != nil {
				interval.timer.Stop()
			}
		}()
		interval.requestDeadline, _ = ctx.Deadline()
		tx, err := pool.Begin(ctx)
		if err != nil {
			return zero, fmt.Errorf("begin submission operation: %w", err)
		}
		defer func() {
			cleanup, stop := context.WithTimeout(context.Background(), 2*time.Second)
			defer stop()
			if err := tx.Rollback(cleanup); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
				result = errors.Join(result, fmt.Errorf("rollback submission operation: %w", err))
			}
		}()
		if _, err = tx.Exec(ctx, "SET LOCAL statement_timeout='15s'; SET LOCAL lock_timeout='5s'"); err != nil {
			return zero, err
		}
		guard := func() error {
			if err := checkLiveDelivery(ctx, tx); err != nil {
				return err
			}
			if err := checkPaymentDelivery(ctx, tx); err != nil {
				return err
			}
			return checkRefundResultDeadline(ctx, tx)
		}
		if err = guard(); err != nil {
			return zero, err
		}
		value, err = fn(ctx, tx, interval)
		if err != nil {
			return zero, err
		}
		if err = guard(); err != nil {
			return zero, err
		}
		if err = interval.current(ctx); err != nil {
			return zero, err
		}
		end := interval.session
		for _, limit := range []time.Time{interval.security, interval.scope, interval.requestDeadline} {
			if !limit.IsZero() && limit.Before(end) {
				end = limit
			}
		}
		commitCtx, stop := context.WithDeadline(ctx, end)
		defer stop()
		if err = commitCtx.Err(); err != nil {
			return zero, err
		}
		attempted = true
		if err = tx.Commit(commitCtx); err != nil {
			return zero, fmt.Errorf("commit submission operation: %w", err)
		}
		return value, nil
	}()
	if err != nil {
		if mutation && attempted {
			return zero, fmt.Errorf("submission outcome requires original-key recovery (%v): %w", err, coursework.ErrUnavailable)
		}
		if attempted {
			if boundErr := interval.current(parent); boundErr != nil {
				return zero, boundErr
			}
		}
		return zero, err
	}
	if err = interval.current(parent); err != nil {
		if mutation {
			return zero, fmt.Errorf("submission committed, original-key recovery required (%v): %w", err, coursework.ErrUnavailable)
		}
		return zero, err
	}
	return value, nil
}

func (s *CourseworkStore) submissionAuthorityAt(ctx context.Context, tx pgx.Tx, original identity.Session, batch, owner string, proof securityHistory, learning learningProof, learningErr error, staffOnly bool, interval *submissionAuthorityInterval) error {
	started := time.Now()
	var observed time.Time
	if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&observed); err != nil {
		return err
	}
	if staffOnly {
		if _, err := s.staffAt(ctx, tx, original, batch, authorization.GradeSubmission, proof); err != nil {
			return err
		}
	} else if err := s.submissionAccessAt(ctx, tx, original, batch, owner, proof, learning, learningErr); err != nil {
		return err
	}
	var current identity.Session
	var hash []byte
	var role, passwordReset string
	var pending, exists, blocked bool
	var revision uint64
	var checked *time.Time
	err := tx.QueryRow(ctx, `SELECT s.account_id,s.generation,s.access_hash,a.provider_issuer,a.provider_subject,s.password_reset_baseline,
 s.access_expires_at,s.absolute_expires_at,s.idle_expires_at,s.revoked,(s.rotation_id IS NOT NULL),
 (s.security_pending IS NOT NULL OR a.security_pending IS NOT NULL),a.role,k.revision,k.checked_at,k.exists_at_provider,k.blocked,k.password_reset
 FROM app.identity_sessions s JOIN app.accounts a ON a.id=s.account_id
 JOIN app.identity_security k ON (k.issuer,k.subject)=(a.provider_issuer,a.provider_subject) WHERE s.id=$1`, original.ID).Scan(
		&current.Account.ID, &current.Generation, &hash, &current.Key.Issuer, &current.Key.Subject, &current.PasswordResetBaseline,
		&current.AccessExpiresAt, &current.AbsoluteExpiresAt, &current.IdleExpiresAt, &current.Revoked, &current.Rotating,
		&pending, &role, &revision, &checked, &exists, &blocked, &passwordReset)
	if err != nil {
		return err
	}
	copy(current.AccessHash[:], hash)
	if pending {
		return identity.ErrRecoveryUnavailable
	}
	if len(hash) != len(original.AccessHash) || current.Account.ID != original.Account.ID || current.Generation != original.Generation || current.AccessHash != original.AccessHash || current.Key != original.Key || current.PasswordResetBaseline != original.PasswordResetBaseline || current.Revoked || current.Rotating {
		return identity.ErrSessionStale
	}
	if checked == nil || checked.After(observed) || !exists || blocked || passwordReset != original.PasswordResetBaseline {
		return identity.ErrSecurityUnavailable
	}
	if !submissionSecurityReceipt(proof, original, revision, *checked) {
		return identity.ErrRecoveryUnavailable
	}
	if interval.initialized && (role != interval.role || revision != interval.securityRevision || !checked.Equal(interval.securityChecked)) {
		return identity.ErrRecoveryUnavailable
	}
	for _, end := range []time.Time{original.AccessExpiresAt, original.AbsoluteExpiresAt, original.IdleExpiresAt, current.AccessExpiresAt, current.AbsoluteExpiresAt, current.IdleExpiresAt} {
		submissionShorten(&interval.session, started, observed, end)
	}
	submissionShorten(&interval.security, started, observed, checked.Add(identity.SecurityFreshness))
	scope, err := s.submissionScopeAt(ctx, tx, original.Account.ID, role, batch, observed)
	if err != nil {
		return err
	}
	if scope != nil {
		submissionShorten(&interval.scope, started, observed, *scope)
	}
	interval.role, interval.securityRevision, interval.securityChecked, interval.initialized = role, revision, *checked, true
	interval.arm()
	return interval.current(ctx)
}

func (s *CourseworkStore) submissionScopeAt(ctx context.Context, tx pgx.Tx, actor, role, batch string, observed time.Time) (*time.Time, error) {
	if role == "super_admin" {
		return nil, nil
	}
	var scope *time.Time
	if role == "student" {
		if err := tx.QueryRow(ctx, "SELECT access_expires_at FROM app.purchase_enrollments WHERE student_id=$1 AND batch_id=$2", actor, batch).Scan(&scope); err != nil {
			return nil, err
		}
		if scope == nil {
			return nil, identity.ErrForbidden
		}
		return scope, nil
	}
	if role == "instructor" {
		var unbounded bool
		err := tx.QueryRow(ctx, `SELECT max(i.expires_at),coalesce(bool_or(i.expires_at IS NULL),false)
 FROM app.instructor_assignments i JOIN app.batches b ON b.id=i.batch_id AND b.course_id=i.course_id
 WHERE i.account_id=$1 AND i.batch_id=$2 AND i.revoked_at IS NULL AND i.starts_at<=$3 AND (i.expires_at IS NULL OR i.expires_at>$3)`, actor, batch, observed).Scan(&scope, &unbounded)
		if err != nil {
			return nil, err
		}
		if unbounded {
			return nil, nil
		}
		if scope == nil {
			return nil, identity.ErrForbidden
		}
		return scope, nil
	}
	grants, err := courseworkGrants(ctx, tx, actor, authorization.GradeSubmission)
	if err != nil {
		return nil, err
	}
	resource := authorization.Resource{BatchID: batch}
	if err = tx.QueryRow(ctx, "SELECT course_id FROM app.batches WHERE id=$1", batch).Scan(&resource.CourseID); err != nil {
		return nil, err
	}
	for _, grant := range grants {
		principal := authorization.Principal{ID: actor, Role: authorization.Role(role), Active: true, Grants: []authorization.Grant{grant}}
		if !authorization.Authorize(principal, authorization.GradeSubmission, resource, observed).Allowed {
			continue
		}
		if grant.EndsAt.IsZero() {
			return nil, nil
		}
		if scope == nil || grant.EndsAt.After(*scope) {
			end := grant.EndsAt
			scope = &end
		}
	}
	if scope == nil {
		return nil, identity.ErrForbidden
	}
	return scope, nil
}
