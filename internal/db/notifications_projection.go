package db

import (
	"bytes"
	"context"
	"errors"
	"sort"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/notifications"
	"github.com/jackc/pgx/v5"
)

type notificationWork struct {
	ID, Account, State, Reason string
	Source                     notificationSource
	Generation                 int64
	Failures                   int
	Holds                      int
	CreatedAt                  time.Time
	ConsentEpoch               int64
	PreferenceRevision         uint64
	OptedIn                    bool
	PublicationEventID         *string
}

func notificationWorkAt(ctx context.Context, tx pgx.Tx, id string, lock bool) (notificationWork, error) {
	var w notificationWork
	suffix := ""
	if lock {
		suffix = " FOR UPDATE OF w"
	}
	err := tx.QueryRow(ctx, `SELECT w.id,w.account_id,w.state,w.reason,w.generation,w.failures,w.holds,w.created_at,w.consent_epoch,w.preference_revision,w.opted_in,w.publication_event_id,
 s.id,s.kind,s.event_id,coalesce(s.operation_id::text,''),s.resource_id,s.category,s.revision,s.binding_hash,s.source_at
 FROM app.notification_work w JOIN app.notification_sources s ON s.id=w.source_id WHERE w.id=$1`+suffix, id).Scan(&w.ID, &w.Account, &w.State, &w.Reason, &w.Generation, &w.Failures, &w.Holds, &w.CreatedAt, &w.ConsentEpoch, &w.PreferenceRevision, &w.OptedIn, &w.PublicationEventID, &w.Source.ID, &w.Source.Kind, &w.Source.EventID, &w.Source.OperationID, &w.Source.ResourceID, &w.Source.Category, &w.Source.Revision, &w.Source.Hash, &w.Source.At)
	if errors.Is(err, pgx.ErrNoRows) {
		err = notifications.ErrNotFound
	}
	if err == nil {
		err = notificationWorkBinding(w, id)
	}
	if err != nil {
		return notificationWork{}, err
	}
	return w, err
}
func sameNotificationSource(a, b notificationSource) bool {
	return a.ID == b.ID && a.Kind == b.Kind && a.EventID == b.EventID && a.OperationID == b.OperationID && a.ResourceID == b.ResourceID && a.Category == b.Category && a.Revision == b.Revision && bytes.Equal(a.Hash, b.Hash) && a.At.Equal(b.At)
}
func installNotification(ctx context.Context, tx pgx.Tx, source notificationSource, account string, pref notifications.Preferences, epoch int64) error {
	var stored notificationSource
	err := tx.QueryRow(ctx, `SELECT id,kind,event_id,coalesce(operation_id::text,''),resource_id,category,revision,binding_hash,source_at FROM app.notification_sources WHERE id=$1`, source.ID).Scan(&stored.ID, &stored.Kind, &stored.EventID, &stored.OperationID, &stored.ResourceID, &stored.Category, &stored.Revision, &stored.Hash, &stored.At)
	if errors.Is(err, pgx.ErrNoRows) {
		var purchase, publication, operation any
		if source.Kind == notifications.PurchaseEffect {
			purchase = source.EventID
			operation = source.OperationID
		} else {
			publication = source.EventID
		}
		_, err = tx.Exec(ctx, `INSERT INTO app.notification_sources(id,kind,event_id,purchase_effect_id,publication_event_id,operation_id,revision,binding_hash,category,resource_id,source_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`, source.ID, source.Kind, source.EventID, purchase, publication, operation, source.Revision, source.Hash, source.Category, source.ResourceID, source.At)
	} else if err == nil && !sameNotificationSource(source, stored) {
		return notifications.ErrUnavailable
	}
	if err != nil {
		return err
	}
	id, err := notifications.Identity(source.Kind, source.EventID, account)
	if err != nil {
		return err
	}
	old, err := notificationWorkAt(ctx, tx, id, true)
	if err == nil {
		if old.Account != account || !sameNotificationSource(source, old.Source) {
			return notifications.ErrUnavailable
		}
		return nil
	}
	if !errors.Is(err, notifications.ErrNotFound) {
		return err
	}
	var publication any
	if source.Kind == notifications.AnnouncementPublication {
		publication = source.EventID
	}
	_, err = tx.Exec(ctx, `INSERT INTO app.notification_work(id,source_id,account_id,publication_event_id,consent_epoch,preference_revision,opted_in) VALUES($1,$2,$3,$4,$5,$6,$7)`, id, source.ID, account, publication, epoch, pref.Revision, pref.PromotionsInApp && pref.ConsentEpoch == epoch)
	return err
}

func (s *NotificationStore) Sync(ctx context.Context, limit int) error {
	if limit < 1 || limit > 100 {
		return notifications.ErrValidation
	}
	p, err := s.proof(ctx)
	if err != nil {
		return err
	}
	return withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.access.lockAuthority(ctx, tx, p); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT kind,event,account FROM (
 SELECT 'purchase_effect' AS kind,o.id AS event,c.student_id AS account FROM app.purchase_outbox o JOIN app.checkout_orders c ON c.id=o.order_id
 WHERE o.kind='purchase_notification' AND NOT EXISTS(SELECT 1 FROM app.notification_sources s JOIN app.notification_work w ON w.source_id=s.id WHERE s.kind='purchase_effect' AND s.event_id=o.id AND w.account_id=c.student_id)
 UNION ALL SELECT 'announcement_publication',o.event_id,o.account_id FROM app.announcement_outbox o WHERE o.state='pending_delivery'
 AND NOT EXISTS(SELECT 1 FROM app.notification_sources s JOIN app.notification_work w ON w.source_id=s.id WHERE s.kind='announcement_publication' AND s.event_id=o.event_id AND w.account_id=o.account_id)
 ) candidate ORDER BY event,account LIMIT $1`, limit)
		if err != nil {
			return err
		}
		type candidate struct {
			Kind           notifications.SourceKind
			Event, Account string
		}
		candidates, err := pgx.CollectRows(rows, pgx.RowToStructByPos[candidate])
		if err != nil {
			return err
		}
		anchors := []string{}
		for _, c := range candidates {
			anchors = append(anchors, c.Account)
		}
		if err = s.access.lockAuthority(ctx, tx, p, anchors...); err != nil {
			return err
		}
		sort.Strings(anchors)
		preferences := make(map[string]notifications.Preferences, len(anchors))
		for _, account := range anchors {
			if _, exists := preferences[account]; exists {
				continue
			}
			pref, err := notificationPreference(ctx, tx, account, p.Security.Epoch)
			if err != nil {
				return err
			}
			preferences[account] = pref
		}
		for _, c := range candidates {
			var source notificationSource
			if c.Kind == notifications.AnnouncementPublication {
				source, err = notificationAnnouncementBinding(ctx, tx, c.Event)
			} else {
				source, err = s.sourceAt(ctx, tx, c.Kind, c.Event, c.Account, p)
			}
			if err != nil {
				return err
			}
			if err = installNotification(ctx, tx, source, c.Account, preferences[c.Account], p.Security.Epoch); err != nil {
				return err
			}
		}
		rows, err = tx.Query(ctx, `SELECT id FROM app.notification_work WHERE state IN ('pending','held') AND next_at<=clock_timestamp() ORDER BY next_at,id LIMIT $1`, limit)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, id := range ids {
			if _, err = tx.Exec(ctx, "SELECT app.enqueue_notification($1)", id); err != nil {
				return err
			}
		}
		return nil
	})
}

func notificationFence(ctx context.Context, tx pgx.Tx, m jobs.Message, generation int64) error {
	var valid bool
	if err := tx.QueryRow(ctx, "SELECT app.fence_notification($1,$2,$3,$4)", m.OperationKey, m.ID, m.ReadCount, generation).Scan(&valid); err != nil {
		return err
	}
	if !valid {
		return notifications.ErrConflict
	}
	return nil
}

func notificationOutcome(ctx context.Context, tx pgx.Tx, w notificationWork, m jobs.Message, p learningProof, pref notifications.Preferences, revision uint64, state, reason string) error {
	var oldState, oldReason string
	var hash []byte
	err := tx.QueryRow(ctx, `SELECT state,reason,source_hash FROM app.notification_attempts WHERE work_id=$1 AND generation=$2 AND read_count=$3 AND msg_id=$4`, w.ID, w.Generation, m.ReadCount, m.ID).Scan(&oldState, &oldReason, &hash)
	if err == nil {
		if oldState != state || oldReason != reason || !bytes.Equal(hash, w.Source.Hash) {
			return notifications.ErrUnavailable
		}
		return notificationFence(ctx, tx, m, w.Generation)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	holds := w.Holds
	if state == "held" && reason != "technical_failure" {
		holds++
		now, err := scheduleClock(ctx, tx)
		if err != nil {
			return err
		}
		if holds >= 24 || !now.Before(w.CreatedAt.Add(24*time.Hour)) {
			state, reason = "failed_unresolved", "hold_exhausted"
		}
	}
	if _, err = tx.Exec(ctx, `INSERT INTO app.notification_attempts(work_id,generation,read_count,msg_id,source_hash,recovery_epoch,account_revision,preference_revision,state,reason) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, w.ID, w.Generation, m.ReadCount, m.ID, w.Source.Hash, p.Security.Epoch, revision, pref.Revision, state, reason); err != nil {
		return err
	}
	if notificationTerminalState(w.State) {
		return notificationFence(ctx, tx, m, w.Generation)
	}
	if _, err = tx.Exec(ctx, `UPDATE app.notification_work SET state=$2,reason=$3,holds=$4,next_at=clock_timestamp()+make_interval(secs=>$5) WHERE id=$1`, w.ID, state, reason, holds, 3300+int(w.Source.Hash[0])); err != nil {
		return err
	}
	return notificationFence(ctx, tx, m, w.Generation)
}

func (s *NotificationStore) Project(parent context.Context, m jobs.Message) error {
	if !validNotificationMessage(m) {
		return jobs.ErrInvalidContract
	}
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	p, err := s.proof(ctx)
	if err != nil {
		return err
	}
	return withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.access.lockAuthority(ctx, tx, p); err != nil {
			return err
		}
		w, err := notificationWorkAt(ctx, tx, m.OperationKey, false)
		if err != nil {
			return err
		}
		if err = s.access.lockAuthority(ctx, tx, p, w.Account); err != nil {
			return err
		}
		pref, err := notificationPreference(ctx, tx, w.Account, p.Security.Epoch)
		if err != nil {
			return err
		}
		w, err = notificationWorkAt(ctx, tx, m.OperationKey, true)
		if err != nil {
			return err
		}
		if err = notificationFence(ctx, tx, m, w.Generation); err != nil {
			return err
		}
		account, err := currentAccount(ctx, tx, w.Account)
		if err != nil {
			return err
		}
		if notificationTerminalState(w.State) {
			if err = s.completedAt(ctx, tx, w, m, p); err != nil {
				return err
			}
			if err = notificationOutcome(ctx, tx, w, m, p, pref, account.Revision, w.State, w.Reason); err != nil {
				return err
			}
			if err = s.completedAt(ctx, tx, w, m, p); err != nil {
				return err
			}
			return notificationFence(ctx, tx, m, w.Generation)
		}
		state, reason := "in_app_stored", ""
		source, sourceErr := s.sourceAt(ctx, tx, w.Source.Kind, w.Source.EventID, w.Account, p)
		if sourceErr != nil {
			state, reason = "held", "source_unavailable"
		} else if !sameNotificationSource(w.Source, source) {
			state, reason = "held", "binding_mismatch"
		}
		before, authorityErr := liveAuthorityAt(ctx, tx, w.Account)
		if authorityErr != nil {
			state, reason = "held", "recipient_unavailable"
		}
		if state == "in_app_stored" && w.State != "in_app_stored" {
			now, err := scheduleClock(ctx, tx)
			if err != nil {
				return err
			}
			var last *time.Time
			if err = tx.QueryRow(ctx, `SELECT max(i.created_at) FROM app.notification_inbox i JOIN app.notification_work w ON w.id=i.id JOIN app.notification_sources s ON s.id=w.source_id WHERE i.account_id=$1 AND s.category='promotional'`, w.Account).Scan(&last); err != nil {
				return err
			}
			reason = notifications.PromotionDecision(w.Source.Category, pref, p.Security.Epoch, last, now)
			if w.Source.Category == notifications.Promotional && (w.ConsentEpoch != p.Security.Epoch || !w.OptedIn || w.PreferenceRevision != pref.Revision) {
				reason = "consent_epoch"
			}
			if reason == "unclassified" {
				state = "held"
			} else if reason != "" {
				state = "suppressed"
			}
		}
		if state == "in_app_stored" {
			var owner string
			var policy int
			err = tx.QueryRow(ctx, "SELECT account_id,policy_version FROM app.notification_inbox WHERE id=$1", w.ID).Scan(&owner, &policy)
			if errors.Is(err, pgx.ErrNoRows) {
				if w.State == "in_app_stored" {
					return notifications.ErrUnavailable
				}
				_, err = tx.Exec(ctx, "INSERT INTO app.notification_inbox(id,account_id,policy_version) VALUES($1,$2,$3)", w.ID, w.Account, notifications.PromotionPolicy)
			} else if err == nil && (owner != w.Account || policy != notifications.PromotionPolicy) {
				return notifications.ErrUnavailable
			}
			if err != nil {
				return err
			}
			final, err := s.sourceAt(ctx, tx, w.Source.Kind, w.Source.EventID, w.Account, p)
			if err != nil {
				return err
			}
			after, err := liveAuthorityAt(ctx, tx, w.Account)
			if err != nil {
				return err
			}
			if before != after || !sameNotificationSource(final, w.Source) {
				return notifications.ErrUnavailable
			}
		}
		if w.State == "in_app_stored" && state != "in_app_stored" {
			return notifications.ErrUnavailable
		}
		if err = notificationOutcome(ctx, tx, w, m, p, pref, account.Revision, state, reason); err != nil {
			return err
		}
		if state == "in_app_stored" {
			final, err := s.sourceAt(ctx, tx, w.Source.Kind, w.Source.EventID, w.Account, p)
			if err != nil {
				return err
			}
			after, err := liveAuthorityAt(ctx, tx, w.Account)
			if err != nil {
				return err
			}
			if before != after || !sameNotificationSource(final, w.Source) {
				return notifications.ErrUnavailable
			}
		}
		return notificationFence(ctx, tx, m, w.Generation)
	})
}
