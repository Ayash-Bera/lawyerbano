package db

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/authorization"
	"github.com/Ayash-Bera/lawyerbano/internal/followup"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type FollowupStore struct{ access *LiveStore }

func NewFollowupStore(pool *pgxpool.Pool, accounts *IdentityStore, payments *PaymentStore) *FollowupStore {
	return &FollowupStore{NewLiveStore(pool, accounts, payments, nil, LiveOptions{})}
}

type followupProof struct {
	security securityHistory
	finance  financialHistory
	verified bool
}

func (s *FollowupStore) proof(ctx context.Context) (followupProof, error) {
	var p followupProof
	if s == nil || s.access == nil || s.access.pool == nil || s.access.payments == nil || s.access.accounts == nil {
		return p, followup.ErrUnavailable
	}
	var err error
	p.security, err = s.access.payments.exportSecurityProof(ctx)
	if err != nil {
		return p, err
	}
	p.finance, err = s.access.payments.verifiedHistory(ctx)
	p.verified = err == nil
	return p, nil
}
func (s *FollowupStore) lock(ctx context.Context, tx pgx.Tx, p *followupProof, actor string) error {
	if !canonicalID(actor) {
		return identity.ErrSessionStale
	}
	if err := s.access.accounts.lockGuard(ctx, tx); err != nil {
		return err
	}
	var epoch, revision int64
	if err := tx.QueryRow(ctx, "SELECT app.lock_recovery_epoch()").Scan(&epoch); err != nil {
		return err
	}
	if err := tx.QueryRow(ctx, "SELECT revision FROM app.financial_guard WHERE singleton FOR SHARE").Scan(&revision); err != nil {
		return err
	}
	if epoch != p.security.Epoch {
		return identity.ErrRecoveryUnavailable
	}
	if err := exportSecurityCurrent(ctx, tx, p.security); err != nil {
		return err
	}
	var held, conflict bool
	if err := tx.QueryRow(ctx, "SELECT held,EXISTS(SELECT 1 FROM app.payment_events WHERE conflict) FROM app.recovery_barrier WHERE singleton").Scan(&held, &conflict); err != nil {
		return err
	}
	p.verified = p.verified && !held && !conflict && p.finance.Epoch == epoch && p.finance.Revision == revision
	if p.verified && learningFinanceCurrent(ctx, tx, p.finance) != nil {
		p.verified = false
	}
	rows, err := tx.Query(ctx, "SELECT DISTINCT granted_by FROM app.permission_grants WHERE account_id=$1 ORDER BY granted_by LIMIT 1001", actor)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	if len(ids) > 1000 {
		return followup.ErrLimit
	}
	if err = lockAnchors(ctx, tx, false, append(ids, actor)...); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "SELECT set_config('app.followup_actor',$1,true)", actor)
	return err
}
func followupResource(ctx context.Context, tx pgx.Tx, scope followup.Scope) (authorization.Resource, error) {
	var r authorization.Resource
	var err error
	if err = followup.ValidateScope(scope); err != nil {
		return r, err
	}
	switch scope.Kind {
	case "course":
		err = tx.QueryRow(ctx, "SELECT id FROM app.courses WHERE id=$1", scope.ID).Scan(&r.CourseID)
	case "batch":
		err = tx.QueryRow(ctx, "SELECT course_id,id FROM app.batches WHERE id=$1", scope.ID).Scan(&r.CourseID, &r.BatchID)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		err = followup.ErrNotFound
	}
	return r, err
}
func (s *FollowupStore) authority(ctx context.Context, tx pgx.Tx, session identity.Session, action string, scope followup.Scope) (models.Account, error) {
	a, _, err := s.access.browserActor(ctx, tx, session)
	if err != nil {
		return a, err
	}
	resource, err := followupResource(ctx, tx, scope)
	if err != nil {
		return a, err
	}
	if a.Role == "super_admin" {
		return a, nil
	}
	if action == "events" {
		return a, identity.ErrForbidden
	}
	if action == "read" {
		if a.Role == "admin" {
			return a, nil
		}
		return a, identity.ErrForbidden
	}
	if a.Role != "admin" && a.Role != "instructor" {
		return a, identity.ErrForbidden
	}
	if action == "scopes" {
		return a, nil
	}
	if action != "export" {
		return a, identity.ErrForbidden
	}
	grants, err := followupGrants(ctx, tx, a.ID)
	if err != nil {
		return a, err
	}
	now, err := scheduleClock(ctx, tx)
	if err != nil {
		return a, err
	}
	p := authorization.Principal{ID: a.ID, Role: authorization.Role(a.Role), Active: true, Revision: a.Revision, Grants: grants}
	if !authorization.Authorize(p, authorization.ExportContacts, resource, now).Allowed {
		return a, identity.ErrForbidden
	}
	return a, nil
}
func followupGrants(ctx context.Context, tx pgx.Tx, actor string) ([]authorization.Grant, error) {
	rows, err := tx.Query(ctx, `SELECT g.id,g.granted_by,g.action,g.resource_type,coalesce(g.resource_id::text,''),g.starts_at,g.expires_at,g.revoked_at,o.result_body
 FROM app.permission_grants g JOIN app.security_operations o ON o.id=g.id AND o.state='confirmed' AND o.kind='grant'
 JOIN app.accounts a ON a.id=g.granted_by AND a.role='super_admin' AND NOT a.blocked AND a.security_pending IS NULL
 WHERE g.account_id=$1 AND g.action='contacts.export' ORDER BY g.id LIMIT 1001`, actor)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []authorization.Grant{}
	for rows.Next() {
		var g grantEvidence
		var revoked *time.Time
		var raw []byte
		if err = rows.Scan(&g.ID, &g.GrantorID, &g.Action, &g.ScopeKind, &g.ScopeID, &g.StartsAt, &g.ExpiresAt, &revoked, &raw); err != nil {
			return nil, err
		}
		var result operationResult
		if json.Unmarshal(raw, &result) != nil || result.Error != "" || result.Grant == nil {
			return nil, identity.ErrRecoveryUnavailable
		}
		r := result.Grant
		if r.ID != g.ID || r.GrantorID != g.GrantorID || r.GranteeID != actor || r.Action != g.Action || r.ScopeKind != g.ScopeKind || r.ScopeID != g.ScopeID || !r.StartsAt.Equal(g.StartsAt) || !sameExportTime(r.ExpiresAt, g.ExpiresAt) {
			return nil, identity.ErrRecoveryUnavailable
		}
		v := authorization.Grant{Action: authorization.ExportContacts, Scope: authorization.Scope{Kind: authorization.ScopeKind(g.ScopeKind), ID: g.ScopeID}, GrantorID: g.GrantorID, GranteeID: actor, StartsAt: g.StartsAt}
		if g.ExpiresAt != nil {
			v.EndsAt = *g.ExpiresAt
		}
		if revoked != nil {
			v.RevokedAt = *revoked
		}
		out = append(out, v)
	}
	if len(out) > 1000 {
		return nil, followup.ErrLimit
	}
	return out, rows.Err()
}
func followupTx[T any](ctx context.Context, s *FollowupStore, session identity.Session, action string, scope followup.Scope, fn func(context.Context, pgx.Tx, followupProof, models.Account) (T, error)) (T, error) {
	return followupTxFinal(ctx, s, session, action, scope, fn, nil)
}
func followupTxFinal[T any](ctx context.Context, s *FollowupStore, session identity.Session, action string, scope followup.Scope, fn func(context.Context, pgx.Tx, followupProof, models.Account) (T, error), final func(context.Context, pgx.Tx, T) (T, error)) (T, error) {
	var zero T
	p, err := s.proof(ctx)
	if err != nil {
		return zero, err
	}
	out, err := withTx(ctx, s.access.pool, func(ctx context.Context, tx pgx.Tx) (T, error) {
		if err := s.lock(ctx, tx, &p, session.Account.ID); err != nil {
			return zero, err
		}
		a, err := s.authority(ctx, tx, session, action, scope)
		if err != nil {
			return zero, err
		}
		if action == "export" && !p.verified {
			return zero, followup.ErrUnavailable
		}
		v, err := fn(ctx, tx, p, a)
		if err != nil {
			return zero, err
		}
		if _, err = s.authority(ctx, tx, session, action, scope); err != nil {
			return zero, err
		}
		if final != nil {
			return final(ctx, tx, v)
		}
		return v, nil
	})
	if err != nil {
		return zero, err
	}
	return out, nil
}
func (s *FollowupStore) Scopes(ctx context.Context, session identity.Session, requested ...followup.Scope) (followup.Scopes, error) {
	if len(requested) > 1 || len(requested) == 1 && followup.ValidateScope(requested[0]) != nil {
		return followup.Scopes{}, followup.ErrValidation
	}
	return followupTxFinal(ctx, s, session, "scopes", followup.Scope{Kind: "platform"}, func(ctx context.Context, tx pgx.Tx, p followupProof, a models.Account) (followup.Scopes, error) {
		out := followup.Scopes{Read: []followup.Scope{}, Export: []followup.Scope{}, Events: a.Role == "super_admin", ExportMaxRows: followup.ExportMaxRows}
		if len(requested) == 1 && !p.verified {
			return out, followup.ErrUnavailable
		}
		if a.Role == "admin" || a.Role == "super_admin" {
			out.Read = append(out.Read, followup.Scope{Kind: "platform"})
		}
		if a.Role == "super_admin" {
			out.Export = append(out.Export, followup.Scope{Kind: "platform"})
		} else {
			grants, err := followupGrants(ctx, tx, a.ID)
			if err != nil {
				return out, err
			}
			seen := map[followup.Scope]bool{}
			for _, g := range grants {
				scope := followup.Scope{Kind: string(g.Scope.Kind), ID: g.Scope.ID}
				if seen[scope] {
					continue
				}
				seen[scope] = true
				if _, err = s.authority(ctx, tx, session, "export", scope); err == nil {
					out.Export = append(out.Export, scope)
				} else if !errors.Is(err, identity.ErrForbidden) && !errors.Is(err, followup.ErrNotFound) {
					return out, err
				}
			}
		}
		return out, nil
	}, func(ctx context.Context, tx pgx.Tx, out followup.Scopes) (followup.Scopes, error) {
		if len(requested) == 1 {
			_, err := s.authority(ctx, tx, session, "export", requested[0])
			if err != nil && !errors.Is(err, identity.ErrForbidden) && !errors.Is(err, followup.ErrNotFound) {
				return out, err
			}
			out.ExportCheck = &followup.ExportScopeCheck{Scope: requested[0], Allowed: err == nil}
		}
		return out, nil
	})
}
