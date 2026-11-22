package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/notifications"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type NotificationStore struct {
	pool   *pgxpool.Pool
	access *DiscussionStore
}

func NewNotificationStore(pool *pgxpool.Pool, accounts *IdentityStore, payments *PaymentStore) *NotificationStore {
	return &NotificationStore{pool, NewDiscussionStore(pool, accounts, payments)}
}
func (s *NotificationStore) proof(ctx context.Context) (learningProof, error) {
	if s == nil || s.pool == nil || s.access == nil {
		return learningProof{}, notifications.ErrUnavailable
	}
	p, err := s.access.access.learningProof(ctx)
	if err != nil {
		return p, notifications.ErrUnavailable
	}
	return p, nil
}
func notificationPreference(ctx context.Context, tx pgx.Tx, account string, epoch int64) (notifications.Preferences, error) {
	var p notifications.Preferences
	if _, err := tx.Exec(ctx, `INSERT INTO app.notification_preferences(account_id,consent_epoch) VALUES($1,$2) ON CONFLICT(account_id) DO NOTHING`, account, epoch); err != nil {
		return p, err
	}
	err := tx.QueryRow(ctx, `SELECT revision,promotions_in_app,consent_epoch FROM app.notification_preferences WHERE account_id=$1 FOR UPDATE`, account).Scan(&p.Revision, &p.PromotionsInApp, &p.ConsentEpoch)
	return p, err
}
func (s *NotificationStore) browser(ctx context.Context, tx pgx.Tx, session identity.Session, p learningProof) (notifications.Preferences, error) {
	if !canonicalID(session.Account.ID) {
		return notifications.Preferences{}, identity.ErrSessionStale
	}
	if err := s.access.lockAuthority(ctx, tx, p, session.Account.ID); err != nil {
		return notifications.Preferences{}, err
	}
	if _, err := s.access.actor(ctx, tx, session); err != nil {
		return notifications.Preferences{}, err
	}
	pref, err := notificationPreference(ctx, tx, session.Account.ID, p.Security.Epoch)
	if err != nil {
		return pref, err
	}
	var hits int
	err = tx.QueryRow(ctx, `INSERT INTO app.rate_windows(key_hash,window_start,hits) VALUES($1,date_trunc('minute',clock_timestamp()),1)
 ON CONFLICT(key_hash,window_start) DO UPDATE SET hits=app.rate_windows.hits+1 RETURNING hits`, hashBytes([]byte("notifications:v1:"+session.Account.ID))).Scan(&hits)
	if err == nil && hits > 120 {
		err = notifications.ErrRateLimited
	}
	return pref, err
}
func visiblePreferences(p notifications.Preferences, epoch int64) notifications.Preferences {
	if p.ConsentEpoch != epoch {
		p.PromotionsInApp = false
	}
	return p
}
func (s *NotificationStore) Preferences(ctx context.Context, session identity.Session) (notifications.Preferences, error) {
	p, err := s.proof(ctx)
	if err != nil {
		return notifications.Preferences{}, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (notifications.Preferences, error) {
		v, err := s.browser(ctx, tx, session, p)
		if err != nil {
			return v, err
		}
		_, err = s.access.actor(ctx, tx, session)
		return visiblePreferences(v, p.Security.Epoch), err
	})
}
func notificationCommand(ctx context.Context, tx pgx.Tx, account, key, kind string, hash []byte, out any) (bool, error) {
	var original, raw []byte
	var oldKind string
	err := tx.QueryRow(ctx, "SELECT kind,request_hash,result FROM app.notification_commands WHERE account_id=$1 AND command_key=$2", account, key).Scan(&oldKind, &original, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if oldKind != kind || !bytes.Equal(original, hash) {
		return false, notifications.ErrConflict
	}
	if json.Unmarshal(raw, out) != nil {
		return false, notifications.ErrUnavailable
	}
	return true, nil
}
func (s *NotificationStore) ChangePreferences(ctx context.Context, session identity.Session, c notifications.PreferenceChange) (notifications.Preferences, error) {
	if err := c.Validate(); err != nil {
		return notifications.Preferences{}, err
	}
	p, err := s.proof(ctx)
	if err != nil {
		return notifications.Preferences{}, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (notifications.Preferences, error) {
		current, err := s.browser(ctx, tx, session, p)
		if err != nil {
			return current, err
		}
		hash := hashBytes(scheduleJSON(c))
		var old notifications.Preferences
		replayed, err := notificationCommand(ctx, tx, session.Account.ID, c.Key, "preferences", hash, &old)
		if err != nil {
			return current, err
		}
		if replayed {
			// A previous success never rolls back later consent or a recovery epoch.
			if current.Revision != old.Revision || current.ConsentEpoch != p.Security.Epoch {
				return current, notifications.ErrConflict
			}
			_, err = s.access.actor(ctx, tx, session)
			return visiblePreferences(current, p.Security.Epoch), err
		}
		if c.ExpectedRevision != current.Revision {
			return current, notifications.ErrConflict
		}
		err = tx.QueryRow(ctx, `UPDATE app.notification_preferences SET revision=revision+1,promotions_in_app=$2,consent_epoch=$3,updated_at=clock_timestamp() WHERE account_id=$1 AND revision=$4 RETURNING revision,promotions_in_app,consent_epoch`, session.Account.ID, c.PromotionsInApp, p.Security.Epoch, c.ExpectedRevision).Scan(&current.Revision, &current.PromotionsInApp, &current.ConsentEpoch)
		if err != nil {
			return current, err
		}
		if _, err = s.access.actor(ctx, tx, session); err != nil {
			return current, err
		}
		_, err = tx.Exec(ctx, `INSERT INTO app.notification_commands(account_id,command_key,kind,request_hash,result) VALUES($1,$2,'preferences',$3,$4)`, session.Account.ID, c.Key, hash, scheduleJSON(current))
		return current, err
	})
}

var _ notifications.Repository = (*NotificationStore)(nil)
