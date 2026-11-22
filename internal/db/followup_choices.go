package db

import (
	"context"
	"errors"
	"github.com/Ayash-Bera/lawyerbano/internal/discussions"
	"github.com/Ayash-Bera/lawyerbano/internal/followup"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/jackc/pgx/v5"
)

func (s *FollowupStore) Choices(ctx context.Context, session identity.Session, action, kind string, q discussions.Query) (discussions.Page[followup.ScopeChoice], error) {
	empty := discussions.Page[followup.ScopeChoice]{Items: []followup.ScopeChoice{}}
	if (action != "read" && action != "export" && action != "events") || (kind != "platform" && kind != "course" && kind != "batch") || q.Validate() != nil || q.Hidden || (kind == "platform" && q.After != "") {
		return empty, followup.ErrValidation
	}
	return followupTx(ctx, s, session, "scopes", followup.Scope{Kind: "platform"}, func(ctx context.Context, tx pgx.Tx, p followupProof, a models.Account) (discussions.Page[followup.ScopeChoice], error) {
		page := discussions.Page[followup.ScopeChoice]{Items: []followup.ScopeChoice{}}
		if action == "events" && a.Role != "super_admin" || action == "read" && a.Role != "super_admin" && a.Role != "admin" {
			return empty, identity.ErrForbidden
		}
		if kind == "platform" {
			if _, e := s.authority(ctx, tx, session, action, followup.Scope{Kind: kind}); errors.Is(e, identity.ErrForbidden) {
				return page, nil
			} else if e != nil {
				return empty, e
			}
			page.Items = append(page.Items, followup.ScopeChoice{Scope: followup.Scope{Kind: kind}, Label: "Platform"})
		} else {
			source := `SELECT c.id,left(c.title,160) label,c.id course_id FROM app.courses c`
			if kind == "batch" {
				source = `SELECT b.id,left(c.title,160)||': '||left(b.title,160) label,b.course_id FROM app.batches b JOIN app.courses c ON c.id=b.course_id`
			}
			rows, e := tx.Query(ctx, `SELECT r.id,r.label FROM (`+source+`) r WHERE ($3='' OR r.id>nullif($3,'')::uuid) AND ($2 OR EXISTS(
    SELECT 1 FROM app.permission_grants g JOIN app.security_operations o ON o.id=g.id AND o.state='confirmed' AND o.kind='grant'
    JOIN app.accounts a ON a.id=g.granted_by AND a.role='super_admin' AND NOT a.blocked AND a.security_pending IS NULL
    WHERE g.account_id=$1 AND g.action='contacts.export' AND g.revoked_at IS NULL AND g.starts_at<=clock_timestamp() AND (g.expires_at IS NULL OR g.expires_at>clock_timestamp())
    AND ((g.resource_type='platform' AND g.resource_id IS NULL) OR (g.resource_type='course' AND g.resource_id=r.course_id) OR ($5='batch' AND g.resource_type='batch' AND g.resource_id=r.id)))) ORDER BY r.id LIMIT $4`, a.ID, a.Role == "super_admin" || action != "export", q.After, q.Limit+1, kind)
			if e != nil {
				return empty, e
			}
			page.Items, e = pgx.CollectRows(rows, func(r pgx.CollectableRow) (followup.ScopeChoice, error) {
				v := followup.ScopeChoice{Scope: followup.Scope{Kind: kind}}
				e := r.Scan(&v.Scope.ID, &v.Label)
				return v, e
			})
			if e != nil {
				return empty, e
			}
			if len(page.Items) > q.Limit {
				page.Items = page.Items[:q.Limit]
				cursor := page.Items[q.Limit-1].Scope.ID
				page.NextCursor = &cursor
			}
		}
		for _, v := range page.Items {
			if !discussions.ValidText(v.Label, 400) {
				return empty, followup.ErrUnavailable
			}
			if _, e := s.authority(ctx, tx, session, action, v.Scope); e != nil {
				return empty, e
			}
		}
		return page, nil
	})
}
