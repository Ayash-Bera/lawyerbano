package db

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/authorization"
	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/leads"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const accountColumns = `a.id,a.name,a.email,a.phone,a.role,a.blocked,a.email_verified,(a.name<>'' AND a.phone<>''),a.created_at,n.revision`

func scanAccount(row pgx.Row) (models.Account, error) {
	var a models.Account
	err := row.Scan(&a.ID, &a.Name, &a.Email, &a.Phone, &a.Role, &a.Blocked, &a.EmailVerified, &a.ProfileComplete, &a.CreatedAt, &a.Revision)
	return a, err
}
func currentAccount(ctx context.Context, tx pgx.Tx, id string) (models.Account, error) {
	return scanAccount(tx.QueryRow(ctx, "SELECT "+accountColumns+" FROM app.accounts a JOIN app.authorization_anchors n ON n.account_id=a.id WHERE a.id=$1", id))
}
func (s *IdentityStore) currentActor(ctx context.Context, tx pgx.Tx, session identity.Session, staff bool) (models.Account, error) {
	v, p, err := scanSession(tx.QueryRow(ctx, sessionSelect+" WHERE s.id=$1", session.ID))
	if err != nil {
		return models.Account{}, identity.ErrSessionStale
	}
	if p {
		return models.Account{}, identity.ErrRecoveryUnavailable
	}
	if v.Rotating || !liveSession(v, time.Now()) || v.Account.ID != session.Account.ID || v.Generation != session.Generation || v.AccessHash != session.AccessHash {
		return models.Account{}, identity.ErrSessionStale
	}
	if err := currentSecurity(ctx, tx, v); err != nil {
		return models.Account{}, err
	}
	a, err := currentAccount(ctx, tx, v.Account.ID)
	if err != nil {
		return a, err
	}
	if staff && (!a.EmailVerified || !a.ProfileComplete || (a.Role != "super_admin" && a.Role != "admin")) {
		return a, identity.ErrForbidden
	}
	return a, nil
}
func loadGrants(ctx context.Context, tx pgx.Tx, id string) ([]models.Grant, error) {
	rows, err := tx.Query(ctx, "SELECT id,action,resource_type,coalesce(resource_id::text,''),starts_at,expires_at,revoked_at FROM app.permission_grants WHERE account_id=$1 ORDER BY id", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []models.Grant{}
	for rows.Next() {
		var g models.Grant
		if err := rows.Scan(&g.ID, &g.Action, &g.Scope.Kind, &g.Scope.ID, &g.StartsAt, &g.ExpiresAt, &g.RevokedAt); err != nil {
			return nil, err
		}
		list = append(list, g)
	}
	return list, rows.Err()
}
func (s *IdentityStore) AccountView(ctx context.Context, session identity.Session) (models.Account, []models.Permission, error) {
	type result struct {
		a models.Account
		p []models.Permission
	}
	v, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (result, error) {
		if err := lockAnchors(ctx, tx, false, session.Account.ID); err != nil {
			return result{}, err
		}
		a, err := s.currentActor(ctx, tx, session, false)
		if err != nil {
			return result{}, err
		}
		grants, err := loadGrants(ctx, tx, a.ID)
		if err != nil {
			return result{}, err
		}
		permissions := []models.Permission{}
		now := time.Now()
		for _, g := range grants {
			if g.RevokedAt == nil && !g.StartsAt.After(now) && (g.ExpiresAt == nil || now.Before(*g.ExpiresAt)) {
				permissions = append(permissions, models.Permission{Action: g.Action, Scope: g.Scope})
			}
		}
		return result{a, permissions}, nil
	})
	return v.a, v.p, err
}
func (s *IdentityStore) ListAccounts(ctx context.Context, session identity.Session, q models.StaffQuery, all bool) (models.AccountPage, error) {
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (models.AccountPage, error) {
		if q.Limit < 1 || q.Limit > 100 || len(q.Q) > 120 {
			return models.AccountPage{}, ErrOperation
		}
		if err := lockAnchors(ctx, tx, false, session.Account.ID); err != nil {
			return models.AccountPage{}, err
		}
		a, err := s.currentActor(ctx, tx, session, true)
		if err != nil {
			return models.AccountPage{}, err
		}
		if all && a.Role != "super_admin" {
			return models.AccountPage{}, identity.ErrForbidden
		}
		role := q.Role
		if !all {
			role = "student"
		}
		rows, err := tx.Query(ctx, "SELECT "+accountColumns+` FROM app.accounts a JOIN app.authorization_anchors n ON n.account_id=a.id WHERE ($1='' OR a.id>nullif($1,'')::uuid) AND ($2='' OR a.role=$2) AND ($3='' OR position(lower($3) in lower(a.name||' '||a.email||' '||a.phone))>0) ORDER BY a.id LIMIT $4`, q.After, role, q.Q, q.Limit+1)
		if err != nil {
			return models.AccountPage{}, err
		}
		defer rows.Close()
		page := models.AccountPage{Accounts: []models.Account{}}
		for rows.Next() {
			a, err := scanAccount(rows)
			if err != nil {
				return page, err
			}
			page.Accounts = append(page.Accounts, a)
		}
		if err := rows.Err(); err != nil {
			return page, err
		}
		if len(page.Accounts) > q.Limit {
			page.Accounts = page.Accounts[:q.Limit]
			cursor := catalog.EncodeCursor(page.Accounts[q.Limit-1].ID)
			page.NextCursor = &cursor
		}
		return page, nil
	})
}
func (s *IdentityStore) ListLeads(ctx context.Context, session identity.Session, q models.StaffQuery) (models.LeadPage, error) {
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (models.LeadPage, error) {
		if q.Limit < 1 || q.Limit > 100 || len(q.Q) > 120 {
			return models.LeadPage{}, ErrOperation
		}
		if err := lockAnchors(ctx, tx, false, session.Account.ID); err != nil {
			return models.LeadPage{}, err
		}
		if _, err := s.currentActor(ctx, tx, session, true); err != nil {
			return models.LeadPage{}, err
		}
		rows, err := tx.Query(ctx, `SELECT l.id,l.name,l.phone,l.email,l.message,l.course_id,c.title,l.created_at FROM app.callback_requests l LEFT JOIN app.public_courses c ON c.id=l.course_id WHERE ($1='' OR l.id>nullif($1,'')::uuid) AND ($2='' OR position(lower($2) in lower(l.name||' '||l.email||' '||l.phone))>0) ORDER BY l.id LIMIT $3`, q.After, q.Q, q.Limit+1)
		if err != nil {
			return models.LeadPage{}, err
		}
		defer rows.Close()
		page := models.LeadPage{Leads: []models.Lead{}}
		for rows.Next() {
			var v models.Lead
			if err := rows.Scan(&v.ID, &v.Name, &v.Phone, &v.Email, &v.Message, &v.CourseID, &v.CourseTitle, &v.CreatedAt); err != nil {
				return page, err
			}
			page.Leads = append(page.Leads, v)
		}
		if err := rows.Err(); err != nil {
			return page, err
		}
		if len(page.Leads) > q.Limit {
			page.Leads = page.Leads[:q.Limit]
			cursor := catalog.EncodeCursor(page.Leads[q.Limit-1].ID)
			page.NextCursor = &cursor
		}
		return page, nil
	})
}
func (s *IdentityStore) Permissions(ctx context.Context, session identity.Session, id string) (models.Permissions, error) {
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (models.Permissions, error) {
		if err := lockAnchors(ctx, tx, false, session.Account.ID, id); err != nil {
			return models.Permissions{}, err
		}
		actor, err := s.currentActor(ctx, tx, session, true)
		if err != nil {
			return models.Permissions{}, err
		}
		if actor.Role != "super_admin" {
			return models.Permissions{}, identity.ErrForbidden
		}
		target, err := currentAccount(ctx, tx, id)
		if err != nil {
			return models.Permissions{}, err
		}
		grants, err := loadGrants(ctx, tx, id)
		return models.Permissions{AccountID: id, Role: target.Role, Revision: target.Revision, Grants: grants}, err
	})
}

func (s *IdentityStore) Change(ctx context.Context, session identity.Session, c models.SecurityChange) (models.OperationStatus, error) {
	if _, err := uuid.Parse(c.TargetID); err != nil {
		return models.OperationStatus{}, ErrOperation
	}
	if c.ExpectedRevision == 0 {
		return models.OperationStatus{}, ErrRevision
	}
	if c.Kind != "profile" && (len(strings.TrimSpace(c.Reason)) < 3 || len(c.Reason) > 500) {
		return models.OperationStatus{}, ErrOperation
	}
	if err := withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := lockAnchors(ctx, tx, false, session.Account.ID); err != nil {
			return err
		}
		actor, err := s.currentActor(ctx, tx, session, c.Kind != "profile")
		if err != nil {
			return err
		}
		if (c.Kind == "profile" && actor.ID != c.TargetID) || (c.Kind != "profile" && actor.Role != "super_admin") {
			return identity.ErrForbidden
		}
		_, err = currentAccount(ctx, tx, c.TargetID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}); err != nil {
		return models.OperationStatus{}, err
	}
	payload := struct {
		Change        models.SecurityChange `json:"change"`
		Kind, GrantID string
	}{c, c.Kind, c.GrantID}
	result, err := s.critical(ctx, c.OperationID, c.Kind, session.Account.ID, c.TargetID, payload, func(ctx context.Context, tx pgx.Tx) (operationResult, error) {
		actor, err := s.currentActor(ctx, tx, session, c.Kind != "profile")
		if err != nil {
			return operationResult{}, err
		}
		if c.Kind == "profile" {
			if actor.ID != c.TargetID {
				return operationResult{}, identity.ErrForbidden
			}
		} else if actor.Role != "super_admin" {
			return operationResult{}, identity.ErrForbidden
		}
		target, err := currentAccount(ctx, tx, c.TargetID)
		if err != nil {
			return operationResult{}, err
		}
		var pending *string
		if err := tx.QueryRow(ctx, "SELECT security_pending FROM app.accounts WHERE id=$1", target.ID).Scan(&pending); err != nil {
			return operationResult{}, err
		}
		if pending != nil {
			return operationResult{}, ErrOperation
		}
		if target.Revision != c.ExpectedRevision {
			return operationResult{}, ErrRevision
		}
		if target.Role == "super_admin" && !target.Blocked && ((c.Kind == "role" && c.Role != "super_admin") || (c.Kind == "status" && c.Blocked)) {
			var count int
			if err := tx.QueryRow(ctx, "SELECT count(*) FROM app.accounts WHERE role='super_admin' AND NOT blocked").Scan(&count); err != nil {
				return operationResult{}, err
			}
			if count <= 1 {
				return operationResult{}, ErrLastAdmin
			}
		}
		var grantReceipt *grantEvidence
		switch c.Kind {
		case "profile":
			in, fields := leads.Validate(leads.Input{Name: c.Name, Phone: c.Phone})
			if len(fields) > 0 {
				return operationResult{}, ErrOperation
			}
			_, err = tx.Exec(ctx, "UPDATE app.accounts SET name=$2,phone=$3 WHERE id=$1", target.ID, in.Name, in.Phone)
		case "role":
			if c.Role != "super_admin" && c.Role != "admin" && c.Role != "instructor" && c.Role != "student" {
				return operationResult{}, ErrOperation
			}
			_, err = tx.Exec(ctx, "UPDATE app.accounts SET role=$2 WHERE id=$1", target.ID, c.Role)
		case "status":
			_, err = tx.Exec(ctx, "UPDATE app.accounts SET blocked=$2 WHERE id=$1", target.ID, c.Blocked)
		case "grant":
			now := time.Now()
			start := now
			if c.StartsAt != nil {
				start = *c.StartsAt
			}
			start = start.UTC().Truncate(time.Microsecond)
			var end time.Time
			var expires *time.Time
			if c.ExpiresAt != nil {
				end = c.ExpiresAt.UTC().Truncate(time.Microsecond)
				expires = &end
			}
			grant := authorization.Grant{Action: authorization.Action(c.Action), Scope: authorization.Scope{Kind: authorization.ScopeKind(c.Scope.Kind), ID: c.Scope.ID}, GrantorID: actor.ID, GranteeID: target.ID, StartsAt: start, EndsAt: end}
			if err := authorization.ValidateGrant(authorization.Principal{ID: actor.ID, Role: authorization.Role(actor.Role), Active: !actor.Blocked}, authorization.Principal{ID: target.ID, Role: authorization.Role(target.Role), Active: !target.Blocked}, grant, now); err != nil {
				return operationResult{}, identity.ErrForbidden
			}
			if c.Scope.Kind == "platform" && c.Scope.ID != "" {
				return operationResult{}, ErrOperation
			}
			if c.Scope.Kind != "platform" {
				if _, err := uuid.Parse(c.Scope.ID); err != nil {
					return operationResult{}, ErrOperation
				}
				var exists bool
				switch c.Scope.Kind {
				case "course":
					err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.public_courses WHERE id=$1)", c.Scope.ID).Scan(&exists)
				case "batch":
					err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.public_batches WHERE id=$1)", c.Scope.ID).Scan(&exists)
				default:
					return operationResult{}, ErrOperation
				}
				if err != nil {
					return operationResult{}, err
				}
				if !exists {
					return operationResult{}, ErrOperation
				}
			}
			_, err = tx.Exec(ctx, `INSERT INTO app.permission_grants(id,account_id,granted_by,action,resource_type,resource_id,starts_at,expires_at) VALUES($1,$2,$3,$4,$5,nullif($6,'')::uuid,$7,$8)`, c.OperationID, target.ID, actor.ID, c.Action, c.Scope.Kind, c.Scope.ID, start, expires)
			grantReceipt = &grantEvidence{ID: c.OperationID, GrantorID: actor.ID, GranteeID: target.ID, Action: c.Action, ScopeKind: c.Scope.Kind, ScopeID: c.Scope.ID, StartsAt: start, ExpiresAt: expires}
		case "revoke":
			if _, err := uuid.Parse(c.GrantID); err != nil {
				return operationResult{}, ErrOperation
			}
			tag, e := tx.Exec(ctx, "UPDATE app.permission_grants SET revoked_at=coalesce(revoked_at,now()) WHERE id=$1 AND account_id=$2", c.GrantID, target.ID)
			err = e
			if e == nil && tag.RowsAffected() != 1 {
				return operationResult{}, ErrOperation
			}
		default:
			return operationResult{}, ErrOperation
		}
		if err != nil {
			return operationResult{}, err
		}
		revision := target.Revision + 1
		if _, err := tx.Exec(ctx, "UPDATE app.authorization_anchors SET revision=$2 WHERE account_id=$1", target.ID, revision); err != nil {
			return operationResult{}, err
		}
		if _, err := tx.Exec(ctx, "UPDATE app.accounts SET security_pending=$2 WHERE id=$1", target.ID, c.OperationID); err != nil {
			return operationResult{}, err
		}
		if c.Kind == "status" && c.Blocked {
			if _, err := tx.Exec(ctx, "UPDATE app.identity_sessions SET revoked=true WHERE account_id=$1", target.ID); err != nil {
				return operationResult{}, err
			}
		}
		if c.Kind == "status" {
			if _, err := tx.Exec(ctx, "UPDATE app.identity_security SET revision=revision+1,lease_id=NULL,lease_until=NULL WHERE (issuer,subject)=(SELECT provider_issuer,provider_subject FROM app.accounts WHERE id=$1)", target.ID); err != nil {
				return operationResult{}, err
			}
		}
		_, err = tx.Exec(ctx, "INSERT INTO app.audit_events(id,actor_id,action,resource_id,revision,operation_id,reason) VALUES($1,$2,$3,$4,$5,$6,$7)", uuid.NewString(), actor.ID, c.Kind, target.ID, revision, c.OperationID, c.Reason)
		return operationResult{AccountID: target.ID, Revision: revision, Grant: grantReceipt}, err
	})
	status := models.OperationStatus{OperationID: c.OperationID, Status: "confirmed", AccountID: result.AccountID, Revision: result.Revision}
	if errors.Is(err, identity.ErrRecoveryUnavailable) {
		status.Status = "pending"
	}
	return status, err
}
func (s *IdentityStore) Bootstrap(ctx context.Context, id, opID string) (models.OperationStatus, error) {
	result, err := s.critical(ctx, opID, "bootstrap", "", id, map[string]string{"account_id": id}, func(ctx context.Context, tx pgx.Tx) (operationResult, error) {
		var complete bool
		var count int
		if err := tx.QueryRow(ctx, "SELECT bootstrap_complete FROM app.security_guard WHERE singleton").Scan(&complete); err != nil {
			return operationResult{}, err
		}
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM app.accounts WHERE role='super_admin'").Scan(&count); err != nil {
			return operationResult{}, err
		}
		if complete || count != 0 {
			return operationResult{}, ErrOperation
		}
		a, err := currentAccount(ctx, tx, id)
		if err != nil {
			return operationResult{}, err
		}
		if a.Blocked || !a.EmailVerified || !a.ProfileComplete {
			return operationResult{}, identity.ErrForbidden
		}
		if _, err := tx.Exec(ctx, "UPDATE app.accounts SET role='super_admin',security_pending=$2 WHERE id=$1", id, opID); err != nil {
			return operationResult{}, err
		}
		if _, err := tx.Exec(ctx, "UPDATE app.authorization_anchors SET revision=revision+1 WHERE account_id=$1", id); err != nil {
			return operationResult{}, err
		}
		if _, err := tx.Exec(ctx, "UPDATE app.security_guard SET bootstrap_complete=true WHERE singleton"); err != nil {
			return operationResult{}, err
		}
		_, err = tx.Exec(ctx, "INSERT INTO app.audit_events(id,action,resource_id,revision,operation_id,reason) VALUES($1,'bootstrap',$2,$3,$4,'operator command')", uuid.NewString(), id, a.Revision+1, opID)
		return operationResult{AccountID: id, Revision: a.Revision + 1}, err
	})
	return models.OperationStatus{OperationID: opID, Status: "confirmed", AccountID: result.AccountID, Revision: result.Revision}, err
}
func (s *IdentityStore) Operation(ctx context.Context, session identity.Session, id string) (models.OperationStatus, error) {
	historyCurrent := s.CheckHistory(ctx) == nil
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (models.OperationStatus, error) {
		if err := lockAnchors(ctx, tx, false, session.Account.ID); err != nil {
			return models.OperationStatus{}, err
		}
		a, err := currentAccount(ctx, tx, session.Account.ID)
		if err != nil || a.Blocked {
			return models.OperationStatus{}, identity.ErrForbidden
		}
		v, _, err := scanSession(tx.QueryRow(ctx, sessionSelect+" WHERE s.id=$1", session.ID))
		if err != nil || !liveSession(v, time.Now()) || v.Rotating || v.Generation != session.Generation || v.AccessHash != session.AccessHash {
			return models.OperationStatus{}, identity.ErrSessionStale
		}
		var state, actor, target string
		var body []byte
		if err := tx.QueryRow(ctx, "SELECT state,coalesce(actor_id::text,''),coalesce(target_id::text,''),result_body FROM app.security_operations WHERE id=$1", id).Scan(&state, &actor, &target, &body); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return models.OperationStatus{}, ErrNotFound
			}
			return models.OperationStatus{}, err
		}
		if a.ID != actor && a.ID != target && !(historyCurrent && a.Role == "super_admin") {
			return models.OperationStatus{}, identity.ErrForbidden
		}
		out := models.OperationStatus{OperationID: id, Status: "pending"}
		if state == "confirmed" {
			var r operationResult
			if err := json.Unmarshal(body, &r); err != nil {
				return out, err
			}
			out.Status = "confirmed"
			out.AccountID = r.AccountID
			out.Revision = r.Revision
			out.Error = r.Error
			out.ResourceType = r.ResourceType
			out.ResourceID = r.ResourceID
		}
		return out, nil
	})
}
