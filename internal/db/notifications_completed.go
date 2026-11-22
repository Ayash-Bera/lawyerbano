package db

import (
	"bytes"
	"context"
	"errors"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/notifications"
	"github.com/jackc/pgx/v5"
)

func notificationTerminalState(state string) bool {
	return state == "in_app_stored" || state == "suppressed" || state == "failed_unresolved"
}

// Acknowledging an already committed outcome does not renew recipient access.
func (s *NotificationStore) completedAt(ctx context.Context, tx pgx.Tx, w notificationWork, m jobs.Message, p learningProof) error {
	var complete bool
	var err error
	if w.State == "in_app_stored" {
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.notification_inbox i WHERE i.id=$1 AND i.account_id=$2 AND i.policy_version=$3
 AND EXISTS(SELECT 1 FROM app.notification_attempts a JOIN app.notification_schedules j ON j.work_id=a.work_id AND j.generation=a.generation AND j.msg_id=a.msg_id
 WHERE a.work_id=i.id AND a.state='in_app_stored' AND a.source_hash=$4))`, w.ID, w.Account, notifications.PromotionPolicy, w.Source.Hash).Scan(&complete)
	} else if w.State == "suppressed" || w.State == "failed_unresolved" {
		id, idErr := notifications.Identity(w.Source.Kind, w.Source.EventID, w.Account)
		if idErr != nil || id != w.ID || w.State == "suppressed" && w.Source.Category != notifications.Promotional {
			return notifications.ErrUnavailable
		}
		var state, reason string
		var hash []byte
		err = tx.QueryRow(ctx, `SELECT a.state,a.reason,a.source_hash FROM app.notification_attempts a
 JOIN app.notification_schedules j ON j.work_id=a.work_id AND j.generation=a.generation AND j.msg_id=a.msg_id
 WHERE a.work_id=$1 AND a.generation=$2 AND a.msg_id=$3 AND a.read_count<=$4
 AND a.state IN ('suppressed','failed_unresolved') ORDER BY a.read_count LIMIT 1`, w.ID, w.Generation, m.ID, m.ReadCount).Scan(&state, &reason, &hash)
		if errors.Is(err, pgx.ErrNoRows) {
			return notifications.ErrUnavailable
		}
		if err != nil {
			return err
		}
		if state != w.State || reason != w.Reason || !bytes.Equal(hash, w.Source.Hash) {
			return notifications.ErrUnavailable
		}
		err = tx.QueryRow(ctx, "SELECT NOT EXISTS(SELECT 1 FROM app.notification_inbox WHERE id=$1)", w.ID).Scan(&complete)
	}
	if err != nil {
		return err
	}
	if !complete {
		return notifications.ErrUnavailable
	}
	var source notificationSource
	if w.Source.Kind == notifications.AnnouncementPublication {
		source, err = notificationAnnouncementBinding(ctx, tx, w.Source.EventID)
		if err != nil {
			return err
		}
		var original bool
		if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.announcement_outbox WHERE event_id=$1 AND account_id=$2 AND state='pending_delivery')", w.Source.EventID, w.Account).Scan(&original); err != nil {
			return err
		}
		if !original {
			return notifications.ErrUnavailable
		}
	} else {
		source, err = s.sourceAt(ctx, tx, w.Source.Kind, w.Source.EventID, w.Account, p)
		if err != nil {
			return err
		}
	}
	if !sameNotificationSource(source, w.Source) {
		return notifications.ErrUnavailable
	}
	// Current denials are observed, but cannot undo an immutable historical receipt.
	if _, err = s.sourceAt(ctx, tx, w.Source.Kind, w.Source.EventID, w.Account, p); err != nil && !errors.Is(err, notifications.ErrNotFound) && !errors.Is(err, identity.ErrForbidden) {
		return err
	}
	if _, err = liveAuthorityAt(ctx, tx, w.Account); err != nil && !errors.Is(err, identity.ErrForbidden) {
		return err
	}
	var fresh bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.accounts a JOIN app.identity_security s
 ON s.issuer=a.provider_issuer AND s.subject=a.provider_subject WHERE a.id=$1 AND a.security_pending IS NULL
 AND a.provider_issuer<>'' AND a.provider_subject<>'' AND s.checked_at<=clock_timestamp()
 AND s.checked_at>clock_timestamp()-interval '5 minutes')`, w.Account).Scan(&fresh); err != nil {
		return err
	}
	if !fresh {
		return notifications.ErrUnavailable
	}
	return nil
}

func (s *NotificationStore) archiveAt(ctx context.Context, tx pgx.Tx, w notificationWork, m jobs.Message, p learningProof) error {
	var ok bool
	if err := tx.QueryRow(ctx, "SELECT app.archive_notification($1,$2,$3)", w.ID, m.ID, m.ReadCount).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return notifications.ErrConflict
	}
	if notificationTerminalState(w.State) {
		if err := s.completedAt(ctx, tx, w, m, p); err != nil {
			return err
		}
	}
	if err := tx.QueryRow(ctx, "SELECT app.fence_notification_archive($1,$2,$3,$4)", w.ID, m.ID, m.ReadCount, w.Generation).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return notifications.ErrConflict
	}
	return nil
}
