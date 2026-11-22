package db

import (
	"context"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/notifications"
	"github.com/jackc/pgx/v5"
)

func (s *NotificationStore) itemAt(ctx context.Context, tx pgx.Tx, account, id string, p learningProof) (notifications.Item, error) {
	var item notifications.Item
	w, err := notificationWorkAt(ctx, tx, id, false)
	if err != nil {
		return item, err
	}
	if w.Account != account || w.State != "in_app_stored" {
		return item, notifications.ErrNotFound
	}
	if err = tx.QueryRow(ctx, `SELECT i.id,i.created_at,r.created_at FROM app.notification_inbox i LEFT JOIN app.notification_reads r ON r.id=i.id AND r.account_id=i.account_id WHERE i.id=$1 AND i.account_id=$2`, id, account).Scan(&item.ID, &item.CreatedAt, &item.ReadAt); errors.Is(err, pgx.ErrNoRows) {
		return item, notifications.ErrNotFound
	}
	if err != nil {
		return item, err
	}
	source, err := s.sourceAt(ctx, tx, w.Source.Kind, w.Source.EventID, account, p)
	if err != nil {
		return item, err
	}
	if !sameNotificationSource(source, w.Source) {
		return item, notifications.ErrUnavailable
	}
	item.Category = source.Category
	switch source.Kind {
	case notifications.PurchaseEffect:
		item.Title = "Purchase confirmed"
		item.Resource = notifications.Resource{Kind: "order", ID: source.ResourceID}
	case notifications.AnnouncementPublication:
		item.Title = "New announcement"
		item.Resource = notifications.Resource{Kind: "announcement", ID: source.EventID}
	default:
		return item, notifications.ErrUnavailable
	}
	return item, nil
}
func (s *NotificationStore) Get(ctx context.Context, session identity.Session, id string) (notifications.Item, error) {
	if !canonicalID(id) {
		return notifications.Item{}, notifications.ErrValidation
	}
	p, err := s.proof(ctx)
	if err != nil {
		return notifications.Item{}, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (notifications.Item, error) {
		if _, err := s.browser(ctx, tx, session, p); err != nil {
			return notifications.Item{}, err
		}
		item, err := s.itemAt(ctx, tx, session.Account.ID, id, p)
		if err != nil {
			return notifications.Item{}, err
		}
		_, err = s.access.actor(ctx, tx, session)
		return item, err
	})
}
func (s *NotificationStore) List(ctx context.Context, session identity.Session, q notifications.Query) (notifications.Page, error) {
	page := notifications.Page{Items: []notifications.Item{}}
	if err := q.Validate(); err != nil {
		return page, err
	}
	p, err := s.proof(ctx)
	if err != nil {
		return page, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (notifications.Page, error) {
		if _, err := s.browser(ctx, tx, session, p); err != nil {
			return page, err
		}
		var before *time.Time
		if q.After != "" {
			anchor, err := s.itemAt(ctx, tx, session.Account.ID, q.After, p)
			if err != nil {
				return page, err
			}
			before = &anchor.CreatedAt
		}
		rows, err := tx.Query(ctx, `SELECT id FROM app.notification_inbox WHERE account_id=$1 AND ($2::timestamptz IS NULL OR (created_at,id)<($2,nullif($3,'')::uuid)) ORDER BY created_at DESC,id DESC LIMIT 1001`, session.Account.ID, before, q.After)
		if err != nil {
			return page, err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return page, err
		}
		for i, id := range ids {
			if i == 1000 {
				return notifications.Page{}, notifications.ErrUnavailable
			}
			item, err := s.itemAt(ctx, tx, session.Account.ID, id, p)
			if errors.Is(err, notifications.ErrNotFound) {
				continue
			}
			if err != nil {
				return notifications.Page{}, err
			}
			if len(page.Items) == q.Limit {
				cursor := page.Items[len(page.Items)-1].ID
				page.NextCursor = &cursor
				break
			}
			page.Items = append(page.Items, item)
		}
		// Recheck time-sensitive entitlement after all candidate/resource waits.
		for _, item := range page.Items {
			if _, err = s.itemAt(ctx, tx, session.Account.ID, item.ID, p); err != nil {
				return notifications.Page{}, err
			}
		}
		_, err = s.access.actor(ctx, tx, session)
		return page, err
	})
}
func (s *NotificationStore) MarkRead(ctx context.Context, session identity.Session, id, key string) (notifications.Item, error) {
	if !canonicalID(id) || !canonicalID(key) {
		return notifications.Item{}, notifications.ErrValidation
	}
	p, err := s.proof(ctx)
	if err != nil {
		return notifications.Item{}, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (notifications.Item, error) {
		if _, err := s.browser(ctx, tx, session, p); err != nil {
			return notifications.Item{}, err
		}
		item, err := s.itemAt(ctx, tx, session.Account.ID, id, p)
		if err != nil {
			return item, err
		}
		hash := hashBytes([]byte("read:" + id))
		var old notifications.Item
		replayed, err := notificationCommand(ctx, tx, session.Account.ID, key, "read", hash, &old)
		if err != nil {
			return item, err
		}
		if replayed {
			if old.ID != item.ID || old.ReadAt == nil || item.ReadAt == nil || !old.ReadAt.Equal(*item.ReadAt) {
				return item, notifications.ErrUnavailable
			}
		} else {
			if item.ReadAt == nil {
				var at time.Time
				if err = tx.QueryRow(ctx, "INSERT INTO app.notification_reads(id,account_id) VALUES($1,$2) RETURNING created_at", id, session.Account.ID).Scan(&at); err != nil {
					return item, err
				}
				item.ReadAt = &at
			}
			if _, err = tx.Exec(ctx, "INSERT INTO app.notification_commands(account_id,command_key,kind,request_hash,result) VALUES($1,$2,'read',$3,$4)", session.Account.ID, key, hash, scheduleJSON(item)); err != nil {
				return item, err
			}
		}
		item, err = s.itemAt(ctx, tx, session.Account.ID, id, p)
		if err != nil {
			return item, err
		}
		_, err = s.access.actor(ctx, tx, session)
		return item, err
	})
}
