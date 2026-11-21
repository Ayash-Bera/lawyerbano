package db

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/authorization"
	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

func (s *CourseworkStore) staffAt(ctx context.Context, tx pgx.Tx, session identity.Session, batchID string, action authorization.Action, proof securityHistory) (authorization.Resource, error) {
	var resource authorization.Resource
	if err := s.securityAt(ctx, tx, proof); err != nil {
		return resource, err
	}
	ids := []string{session.Account.ID}
	rows, err := tx.Query(ctx, `SELECT granted_by FROM app.permission_grants WHERE account_id=$1
 UNION SELECT grantor_id FROM app.instructor_assignments WHERE account_id=$1 AND batch_id=$2`, session.Account.ID, batchID)
	if err != nil {
		return resource, err
	}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return resource, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return resource, err
	}
	if err = lockAnchors(ctx, tx, false, ids...); err != nil {
		return resource, err
	}
	actor, _, err := s.learning.browserActor(ctx, tx, session, "super_admin", "admin", "instructor")
	if err != nil {
		return resource, err
	}
	if !actor.ProfileComplete || !actor.EmailVerified || actor.Blocked {
		return resource, identity.ErrForbidden
	}
	err = tx.QueryRow(ctx, `SELECT b.course_id,b.id FROM app.batches b JOIN app.courses c ON c.id=b.course_id
 WHERE b.id=$1 AND (b.change_operation_id IS NULL OR EXISTS(SELECT 1 FROM app.security_operations WHERE id=b.change_operation_id AND state='confirmed'))
 AND (c.change_operation_id IS NULL OR EXISTS(SELECT 1 FROM app.security_operations WHERE id=c.change_operation_id AND state='confirmed')) FOR SHARE OF b,c`, batchID).Scan(&resource.CourseID, &resource.BatchID)
	if err != nil {
		return resource, courseworkError(err)
	}
	principal := authorization.Principal{ID: actor.ID, Role: authorization.Role(actor.Role), Active: true, Revision: actor.Revision}
	rows, err = tx.Query(ctx, `SELECT i.id,i.grantor_id,i.starts_at,i.expires_at,o.actor_id,o.intent_body,o.result_body FROM app.instructor_assignments i
 JOIN app.security_operations o ON o.id=i.operation_id AND o.state='confirmed' AND o.kind='catalogue_assignment_create' WHERE i.account_id=$1 AND i.batch_id=$2 AND i.course_id=$3 AND i.revoked_at IS NULL ORDER BY i.id LIMIT 1001`, actor.ID, batchID, resource.CourseID)
	if err != nil {
		return resource, err
	}
	for rows.Next() {
		a := authorization.Assignment{Scope: authorization.Scope{Kind: authorization.BatchScope, ID: batchID}, CourseID: resource.CourseID}
		var end *time.Time
		var id, grantor, operationActor string
		var intent, result []byte
		if err = rows.Scan(&id, &grantor, &a.StartsAt, &end, &operationActor, &intent, &result); err != nil {
			rows.Close()
			return resource, err
		}
		if end != nil {
			a.EndsAt = *end
		}
		var in struct {
			Request catalog.Change `json:"request"`
		}
		var receipt operationResult
		if json.Unmarshal(intent, &in) != nil || json.Unmarshal(result, &receipt) != nil {
			rows.Close()
			return resource, identity.ErrRecoveryUnavailable
		}
		c := in.Request
		if c.OperationID != id || c.Kind != "assignment_create" || c.CourseID != resource.CourseID || c.Assignment.AccountID != actor.ID || c.Assignment.Scope.Kind != "batch" || c.Assignment.Scope.ID != batchID || !c.Assignment.StartsAt.Equal(a.StartsAt) || !sameExportTime(c.Assignment.ExpiresAt, end) || grantor != operationActor || receipt.Error != "" || receipt.ResourceID != id || receipt.ResourceType != "assignment" {
			rows.Close()
			return resource, identity.ErrRecoveryUnavailable
		}
		principal.Assignments = append(principal.Assignments, a)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return resource, err
	}
	if len(principal.Assignments) > 1000 {
		return resource, identity.ErrRecoveryUnavailable
	}
	principal.Grants, err = courseworkGrants(ctx, tx, actor.ID, action)
	if err != nil {
		return resource, err
	}
	var now time.Time
	if err = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return resource, err
	}
	if !authorization.Authorize(principal, action, resource, now).Allowed {
		return resource, identity.ErrForbidden
	}
	return resource, nil
}

func courseworkGrants(ctx context.Context, tx pgx.Tx, id string, action authorization.Action) ([]authorization.Grant, error) {
	rows, err := tx.Query(ctx, `SELECT g.id,g.granted_by,g.action,g.resource_type,coalesce(g.resource_id::text,''),g.starts_at,g.expires_at,g.revoked_at,o.state,o.result_body
 FROM app.permission_grants g JOIN app.security_operations o ON o.id=g.id WHERE g.account_id=$1 AND g.action=$2 ORDER BY g.id LIMIT 1001`, id, string(action))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	grants := []authorization.Grant{}
	for rows.Next() {
		var g grantEvidence
		var revoked *time.Time
		var state string
		var body []byte
		if err = rows.Scan(&g.ID, &g.GrantorID, &g.Action, &g.ScopeKind, &g.ScopeID, &g.StartsAt, &g.ExpiresAt, &revoked, &state, &body); err != nil {
			return nil, err
		}
		g.GranteeID = id
		var receipt operationResult
		if state != "confirmed" || json.Unmarshal(body, &receipt) != nil || receipt.Error != "" || receipt.Grant == nil {
			return nil, identity.ErrRecoveryUnavailable
		}
		r := receipt.Grant
		if g.ID != r.ID || g.GrantorID != r.GrantorID || g.GranteeID != r.GranteeID || g.Action != r.Action || g.ScopeKind != r.ScopeKind || g.ScopeID != r.ScopeID || !g.StartsAt.Equal(r.StartsAt) || !sameExportTime(g.ExpiresAt, r.ExpiresAt) {
			return nil, fmt.Errorf("coursework grant receipt mismatch: %w", identity.ErrRecoveryUnavailable)
		}
		grant := authorization.Grant{Action: action, Scope: authorization.Scope{Kind: authorization.ScopeKind(g.ScopeKind), ID: g.ScopeID}, GrantorID: g.GrantorID, GranteeID: id, StartsAt: g.StartsAt}
		if g.ExpiresAt != nil {
			grant.EndsAt = *g.ExpiresAt
		}
		if revoked != nil {
			grant.RevokedAt = *revoked
		}
		grants = append(grants, grant)
	}
	if len(grants) > 1000 {
		return nil, identity.ErrRecoveryUnavailable
	}
	return grants, rows.Err()
}
