package db

import (
	"context"
	"errors"

	"github.com/Ayash-Bera/lawyerbano/internal/announcements"
	"github.com/Ayash-Bera/lawyerbano/internal/discussions"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

func (s *AnnouncementStore) List(ctx context.Context, session identity.Session, scope announcements.Scope, q discussions.Query) (discussions.Page[announcements.Announcement], error) {
	page := discussions.Page[announcements.Announcement]{Items: []announcements.Announcement{}}
	if scope.Validate() != nil || q.Validate() != nil || q.Hidden {
		return page, announcements.ErrValidation
	}
	p, err := s.access.access.learningProof(ctx)
	if err != nil {
		return page, err
	}
	return withTx(ctx, s.access.access.pool, func(ctx context.Context, tx pgx.Tx) (discussions.Page[announcements.Announcement], error) {
		if err := s.access.lockAuthority(ctx, tx, p, session.Account.ID); err != nil {
			return page, err
		}
		if _, err = s.author(ctx, tx, session, scope); err != nil {
			return page, err
		}
		rows, err := tx.Query(ctx, `SELECT id FROM app.announcements WHERE scope_kind=$1 AND coalesce(batch_id::text,course_id::text,'')=$2 AND ($3='' OR id>nullif($3,'')::uuid) ORDER BY id LIMIT $4`, scope.Kind, scope.ID, q.After, q.Limit+1)
		if err != nil {
			return page, err
		}
		ids := []string{}
		for rows.Next() {
			var id string
			if err = rows.Scan(&id); err != nil {
				rows.Close()
				return page, err
			}
			ids = append(ids, id)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return page, err
		}
		if len(ids) > q.Limit {
			ids = ids[:q.Limit]
			page.NextCursor = &ids[q.Limit-1]
		}
		for _, id := range ids {
			v, e := announcementAt(ctx, tx, id, 0)
			if e != nil {
				return page, e
			}
			page.Items = append(page.Items, v)
		}
		_, err = s.author(ctx, tx, session, scope)
		return page, err
	})
}
func (s *AnnouncementStore) History(ctx context.Context, session identity.Session, id string, q discussions.Query) (discussions.Page[announcements.Announcement], error) {
	page := discussions.Page[announcements.Announcement]{Items: []announcements.Announcement{}}
	if !canonicalID(id) || q.Validate() != nil || q.Hidden {
		return page, announcements.ErrValidation
	}
	p, err := s.access.access.learningProof(ctx)
	if err != nil {
		return page, err
	}
	return withTx(ctx, s.access.access.pool, func(ctx context.Context, tx pgx.Tx) (discussions.Page[announcements.Announcement], error) {
		if err := s.access.lockAuthority(ctx, tx, p, session.Account.ID); err != nil {
			return page, err
		}
		a, err := announcementAt(ctx, tx, id, 0)
		if err != nil {
			return page, err
		}
		if _, err = s.author(ctx, tx, session, a.Scope); err != nil {
			return page, err
		}
		rows, err := tx.Query(ctx, "SELECT id,revision FROM app.announcement_revisions WHERE announcement_id=$1 AND ($2='' OR id>nullif($2,'')::uuid) ORDER BY id LIMIT $3", id, q.After, q.Limit+1)
		if err != nil {
			return page, err
		}
		type entry struct {
			id       string
			revision uint64
		}
		revs := []entry{}
		for rows.Next() {
			var e entry
			if err = rows.Scan(&e.id, &e.revision); err != nil {
				rows.Close()
				return page, err
			}
			revs = append(revs, e)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return page, err
		}
		if len(revs) > q.Limit {
			revs = revs[:q.Limit]
			page.NextCursor = &revs[q.Limit-1].id
		}
		for _, e := range revs {
			v, err := announcementAt(ctx, tx, id, e.revision)
			if err != nil {
				return page, err
			}
			page.Items = append(page.Items, v)
		}
		_, err = s.author(ctx, tx, session, a.Scope)
		return page, err
	})
}

func announcementNoticeAt(ctx context.Context, tx pgx.Tx, account, event string, p learningProof) (announcements.Notice, error) {
	var n announcements.Notice
	err := tx.QueryRow(ctx, `SELECT p.event_id,p.announcement_id,p.revision,a.scope_kind,coalesce(a.batch_id::text,a.course_id::text,''),r.title,r.body,p.created_at
 FROM app.announcement_recipients recipient JOIN app.announcement_publications p ON p.event_id=recipient.event_id
 JOIN app.announcements a ON a.id=p.announcement_id JOIN app.announcement_revisions r ON r.announcement_id=p.announcement_id AND r.revision=p.revision
 WHERE recipient.account_id=$1 AND p.event_id=$2`, account, event).Scan(&n.EventID, &n.AnnouncementID, &n.Revision, &n.Scope.Kind, &n.Scope.ID, &n.Title, &n.Body, &n.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return announcements.Notice{}, announcements.ErrNotFound
	}
	if err != nil {
		return announcements.Notice{}, err
	}
	if n.Scope.Kind == "platform" {
		return n, nil
	}
	rows, err := tx.Query(ctx, `SELECT b.batch_id FROM app.announcement_recipient_batches b JOIN app.batches batch ON batch.id=b.batch_id
 WHERE b.event_id=$1 AND b.account_id=$2 AND (($3='batch' AND batch.id=$4) OR ($3='course' AND batch.course_id=$4)) ORDER BY b.batch_id`, event, account, n.Scope.Kind, n.Scope.ID)
	if err != nil {
		return announcements.Notice{}, err
	}
	batches := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return announcements.Notice{}, err
		}
		batches = append(batches, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return announcements.Notice{}, err
	}
	for _, batch := range batches {
		if err = announcementPurchase(ctx, tx, account, batch, p); err == nil {
			return n, nil
		}
		if !errors.Is(err, identity.ErrForbidden) {
			return announcements.Notice{}, err
		}
	}
	return announcements.Notice{}, announcements.ErrNotFound
}

func (s *AnnouncementStore) Notice(ctx context.Context, session identity.Session, event string) (announcements.Notice, error) {
	if !canonicalID(event) {
		return announcements.Notice{}, announcements.ErrValidation
	}
	p, err := s.access.access.learningProof(ctx)
	if err != nil {
		return announcements.Notice{}, err
	}
	return withTx(ctx, s.access.access.pool, func(ctx context.Context, tx pgx.Tx) (announcements.Notice, error) {
		if err := s.access.lockAuthority(ctx, tx, p, session.Account.ID); err != nil {
			return announcements.Notice{}, err
		}
		if _, err = s.access.actor(ctx, tx, session); err != nil {
			return announcements.Notice{}, err
		}
		n, err := announcementNoticeAt(ctx, tx, session.Account.ID, event, p)
		if err != nil {
			return announcements.Notice{}, err
		}
		if _, err = s.access.actor(ctx, tx, session); err != nil {
			return announcements.Notice{}, err
		}
		return n, nil
	})
}
func (s *AnnouncementStore) Notices(ctx context.Context, session identity.Session, q discussions.Query) (discussions.Page[announcements.Notice], error) {
	page := discussions.Page[announcements.Notice]{Items: []announcements.Notice{}}
	if q.Validate() != nil || q.Hidden {
		return page, announcements.ErrValidation
	}
	p, err := s.access.access.learningProof(ctx)
	if err != nil {
		return page, err
	}
	return withTx(ctx, s.access.access.pool, func(ctx context.Context, tx pgx.Tx) (discussions.Page[announcements.Notice], error) {
		if err := s.access.lockAuthority(ctx, tx, p, session.Account.ID); err != nil {
			return page, err
		}
		if _, err = s.access.actor(ctx, tx, session); err != nil {
			return page, err
		}
		rows, err := tx.Query(ctx, "SELECT event_id FROM app.announcement_recipients WHERE account_id=$1 AND ($2='' OR event_id>nullif($2,'')::uuid) ORDER BY event_id LIMIT $3", session.Account.ID, q.After, q.Limit+1)
		if err != nil {
			return page, err
		}
		ids := []string{}
		for rows.Next() {
			var id string
			if err = rows.Scan(&id); err != nil {
				rows.Close()
				return page, err
			}
			ids = append(ids, id)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return page, err
		}
		if len(ids) > q.Limit {
			ids = ids[:q.Limit]
			page.NextCursor = &ids[q.Limit-1]
		}
		for _, id := range ids {
			n, e := announcementNoticeAt(ctx, tx, session.Account.ID, id, p)
			if errors.Is(e, announcements.ErrNotFound) {
				continue
			}
			if e != nil {
				return page, e
			}
			page.Items = append(page.Items, n)
		}
		if _, err = s.access.actor(ctx, tx, session); err != nil {
			return discussions.Page[announcements.Notice]{}, err
		}
		return page, nil
	})
}

// This returns an authorized intent projection, never a delivery acknowledgement.
func (s *AnnouncementStore) AuthorizeDelivery(ctx context.Context, event, account string) (announcements.Notice, error) {
	if !canonicalID(event) || !canonicalID(account) {
		return announcements.Notice{}, announcements.ErrValidation
	}
	p, err := s.access.access.learningProof(ctx)
	if err != nil {
		return announcements.Notice{}, err
	}
	return withTx(ctx, s.access.access.pool, func(ctx context.Context, tx pgx.Tx) (announcements.Notice, error) {
		if err := s.access.lockAuthority(ctx, tx, p, account); err != nil {
			return announcements.Notice{}, err
		}
		before, err := liveAuthorityAt(ctx, tx, account)
		if err != nil {
			return announcements.Notice{}, err
		}
		n, err := announcementNoticeAt(ctx, tx, account, event, p)
		if err != nil {
			return announcements.Notice{}, err
		}
		after, err := liveAuthorityAt(ctx, tx, account)
		if err != nil {
			return announcements.Notice{}, err
		}
		if before != after {
			return announcements.Notice{}, identity.ErrForbidden
		}
		return n, nil
	})
}

var _ announcements.Repository = (*AnnouncementStore)(nil)
