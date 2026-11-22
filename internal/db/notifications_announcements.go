package db

import (
	"context"
	"errors"

	"github.com/Ayash-Bera/lawyerbano/internal/announcements"
	"github.com/Ayash-Bera/lawyerbano/internal/notifications"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func notificationAnnouncementBinding(ctx context.Context, tx pgx.Tx, event string) (notificationSource, error) {
	v, err := announcementPublicationAt(ctx, tx, event)
	if err != nil {
		return notificationSource{}, err
	}
	if len(v.CanonicalBody) > 16<<10 {
		return notificationSource{}, notifications.ErrUnavailable
	}
	category := notifications.Category(v.Notice.Category)
	if v.Notice.Category == announcements.HeldUnclassified {
		category = "unclassified"
	}
	if category != notifications.Operational && category != notifications.Promotional && category != "unclassified" {
		return notificationSource{}, notifications.ErrUnavailable
	}
	// This is the adapter binding, not an invented legacy publication proof.
	binding := hashBytes(scheduleJSON(v))
	return notificationSource{ID: uuid.NewSHA1(uuid.NameSpaceOID, []byte("notification-source:v1:announcement_publication:"+event)).String(), EventID: event, ResourceID: v.Notice.AnnouncementID, Kind: notifications.AnnouncementPublication, Category: category, Revision: v.Notice.Revision, Hash: binding, At: v.Notice.CreatedAt}, nil
}
func notificationAnnouncementAt(ctx context.Context, tx pgx.Tx, event, account string, p learningProof) (notificationSource, error) {
	source, err := notificationAnnouncementBinding(ctx, tx, event)
	if err != nil {
		return source, err
	}
	var original bool
	if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.announcement_outbox WHERE event_id=$1 AND account_id=$2 AND state='pending_delivery')", event, account).Scan(&original); err != nil {
		return source, err
	}
	if !original {
		return source, notifications.ErrNotFound
	}
	_, err = announcementNoticeAt(ctx, tx, account, event, p)
	if errors.Is(err, announcements.ErrNotFound) {
		return source, notifications.ErrNotFound
	}
	return source, err
}
