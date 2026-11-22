package db

import (
	"context"
	"errors"

	"github.com/Ayash-Bera/lawyerbano/internal/announcements"
	"github.com/Ayash-Bera/lawyerbano/internal/discussions"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

func (s *AnnouncementStore) Scopes(ctx context.Context, session identity.Session, kind string, q discussions.Query) (discussions.Page[announcements.ScopeChoice], error) {
	empty := discussions.Page[announcements.ScopeChoice]{Items: []announcements.ScopeChoice{}}
	if (kind != "platform" && kind != "course" && kind != "batch") || q.Validate() != nil || q.Hidden || (kind == "platform" && q.After != "") {
		return empty, announcements.ErrValidation
	}
	if s == nil || s.access == nil || s.access.access == nil || s.access.access.pool == nil || s.access.access.accounts == nil || s.access.access.payments == nil {
		return empty, announcements.ErrUnavailable
	}
	p, err := s.access.access.learningProof(ctx)
	if err != nil {
		return empty, err
	}
	result, err := withTx(ctx, s.access.access.pool, func(ctx context.Context, tx pgx.Tx) (discussions.Page[announcements.ScopeChoice], error) {
		page := discussions.Page[announcements.ScopeChoice]{Items: []announcements.ScopeChoice{}}
		if e := s.access.lockAuthority(ctx, tx, p, session.Account.ID); e != nil {
			return page, e
		}
		actor, e := s.access.actor(ctx, tx, session)
		if e != nil {
			return page, e
		}
		if actor.Role != "super_admin" && actor.Role != "admin" {
			return page, identity.ErrForbidden
		}
		if kind == "platform" {
			if _, e = s.author(ctx, tx, session, announcements.Scope{Kind: kind}); errors.Is(e, identity.ErrForbidden) {
				return page, nil
			} else if e != nil {
				return page, e
			}
			page.Items = append(page.Items, announcements.ScopeChoice{Scope: announcements.Scope{Kind: kind}, Label: "Platform"})
		} else {
			source := `SELECT c.id AS id,left(c.title,160) AS label,c.id AS course_id FROM app.courses c`
			if kind == "batch" {
				source = `SELECT b.id AS id,left(c.title,160)||': '||left(b.title,160) AS label,b.course_id FROM app.batches b JOIN app.courses c ON c.id=b.course_id`
			}
			rows, e := tx.Query(ctx, `SELECT r.id,r.label FROM (`+source+`) r
    WHERE ($3='' OR r.id>nullif($3,'')::uuid) AND ($2 OR EXISTS(
     SELECT 1 FROM app.permission_grants g JOIN app.security_operations o ON o.id=g.id AND o.state='confirmed' AND o.kind='grant'
     JOIN app.accounts grantor ON grantor.id=g.granted_by AND grantor.role='super_admin' AND NOT grantor.blocked AND grantor.security_pending IS NULL
     WHERE g.account_id=$1 AND g.action='announcement.publish' AND g.revoked_at IS NULL AND g.starts_at<=clock_timestamp()
     AND (g.expires_at IS NULL OR g.expires_at>clock_timestamp()) AND
     ((g.resource_type='platform' AND g.resource_id IS NULL) OR (g.resource_type='course' AND g.resource_id=r.course_id) OR ($5='batch' AND g.resource_type='batch' AND g.resource_id=r.id))))
    ORDER BY r.id LIMIT $4`, actor.ID, actor.Role == "super_admin", q.After, q.Limit+1, kind)
			if e != nil {
				return page, e
			}
			for rows.Next() {
				var choice announcements.ScopeChoice
				choice.Scope.Kind = kind
				if e = rows.Scan(&choice.Scope.ID, &choice.Label); e != nil {
					rows.Close()
					return page, e
				}
				page.Items = append(page.Items, choice)
			}
			e = rows.Err()
			rows.Close()
			if e != nil {
				return page, e
			}
			if len(page.Items) > q.Limit {
				page.Items = page.Items[:q.Limit]
				cursor := page.Items[q.Limit-1].Scope.ID
				page.NextCursor = &cursor
			}
		}
		for _, choice := range page.Items {
			if !discussions.ValidText(choice.Label, 400) {
				return empty, announcements.ErrUnavailable
			}
			if _, e = s.author(ctx, tx, session, choice.Scope); e != nil {
				return empty, e
			}
		}
		_, e = s.access.actor(ctx, tx, session)
		return page, e
	})
	if err != nil {
		return empty, err
	}
	return result, nil
}
