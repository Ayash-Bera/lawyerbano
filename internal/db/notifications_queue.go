package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/notifications"
	"github.com/jackc/pgx/v5"
)

func validNotificationMessage(m jobs.Message) bool {
	return m.ID > 0 && m.ReadCount > 0 && m.Kind == "notification_project" && canonicalID(m.OperationKey)
}

func (s *NotificationStore) Next(ctx context.Context) (*jobs.Message, error) {
	p, err := s.proof(ctx)
	if err != nil {
		return nil, err
	}
	invalid := false
	message, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (*jobs.Message, error) {
		if err := s.access.lockAuthority(ctx, tx, p); err != nil {
			return nil, err
		}
		var m jobs.Message
		var raw []byte
		err := tx.QueryRow(ctx, "SELECT msg_id,read_count,message FROM app.read_notification()").Scan(&m.ID, &m.ReadCount, &raw)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		quarantine := func() (*jobs.Message, error) {
			var ok bool
			err := tx.QueryRow(ctx, "SELECT app.quarantine_notification($1,$2)", m.ID, m.ReadCount).Scan(&ok)
			if err != nil {
				return nil, err
			}
			if !ok {
				return nil, notifications.ErrConflict
			}
			invalid = true
			return nil, nil
		}
		d := json.NewDecoder(bytes.NewReader(raw))
		d.DisallowUnknownFields()
		if len(raw) > 1024 || d.Decode(&m) != nil || d.Decode(new(any)) != io.EOF || !validNotificationMessage(m) {
			return quarantine()
		}
		w, err := notificationWorkAt(ctx, tx, m.OperationKey, false)
		if err != nil {
			if errors.Is(err, notifications.ErrNotFound) {
				return quarantine()
			}
			return nil, err
		}
		if err = notificationFence(ctx, tx, m, w.Generation); err != nil {
			if errors.Is(err, notifications.ErrConflict) {
				return quarantine()
			}
			return nil, err
		}
		return &m, nil
	})
	if err == nil && invalid {
		return nil, jobs.ErrInvalidContract
	}
	return message, err
}

func (s *NotificationStore) Archive(ctx context.Context, m jobs.Message) error {
	if !validNotificationMessage(m) {
		return jobs.ErrInvalidContract
	}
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
		if _, err = notificationPreference(ctx, tx, w.Account, p.Security.Epoch); err != nil {
			return err
		}
		w, err = notificationWorkAt(ctx, tx, m.OperationKey, true)
		if err != nil {
			return err
		}
		if w.State == "pending" {
			return notifications.ErrConflict
		}
		if w.State == "in_app_stored" {
			current, err := s.sourceAt(ctx, tx, w.Source.Kind, w.Source.EventID, w.Account, p)
			if err != nil {
				return err
			}
			if !sameNotificationSource(current, w.Source) {
				return notifications.ErrUnavailable
			}
			if _, err = liveAuthorityAt(ctx, tx, w.Account); err != nil {
				return err
			}
		}
		if err = notificationFence(ctx, tx, m, w.Generation); err != nil {
			return err
		}
		var ok bool
		if err = tx.QueryRow(ctx, "SELECT app.archive_notification($1,$2,$3)", m.OperationKey, m.ID, m.ReadCount).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return notifications.ErrConflict
		}
		return nil
	})
}

func (s *NotificationStore) Fail(ctx context.Context, m jobs.Message, reason string, terminal bool) error {
	if !validNotificationMessage(m) {
		return jobs.ErrInvalidContract
	}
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
		if w.State == "in_app_stored" || w.State == "suppressed" || w.State == "failed_unresolved" {
			return notifications.ErrConflict
		}
		var resolved bool
		if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.notification_attempts WHERE work_id=$1 AND generation=$2 AND read_count=$3)", w.ID, w.Generation, m.ReadCount).Scan(&resolved); err != nil {
			return err
		}
		if resolved {
			return notifications.ErrConflict
		}
		account, err := currentAccount(ctx, tx, w.Account)
		if err != nil {
			return err
		}
		source, sourceErr := s.sourceAt(ctx, tx, w.Source.Kind, w.Source.EventID, w.Account, p)
		before, authorityErr := liveAuthorityAt(ctx, tx, w.Account)
		failures := w.Failures + 1
		state, code := "held", "technical_failure"
		if terminal || failures >= 5 {
			state, code = "failed_unresolved", "retry_exhausted"
		}
		if reason == "invalid_contract" {
			state, code = "failed_unresolved", "invalid_contract"
		}
		if sourceErr != nil {
			state, code = "held", "source_unavailable"
		} else if !sameNotificationSource(source, w.Source) {
			state, code = "held", "binding_mismatch"
		}
		if authorityErr != nil {
			state, code = "held", "recipient_unavailable"
		}
		technical := code == "technical_failure" || code == "retry_exhausted" || code == "invalid_contract"
		if err = notificationOutcome(ctx, tx, w, m, p, pref, account.Revision, state, code); err != nil {
			return err
		}
		// Stable per-work jitter keeps retries bounded without a shared random source.
		delay := 30*(1<<min(failures, 6)) + int(w.Source.Hash[0])
		if delay > 3600 {
			delay = 3600
		}
		if technical {
			if _, err = tx.Exec(ctx, "UPDATE app.notification_work SET failures=$2,next_at=clock_timestamp()+make_interval(secs=>$3) WHERE id=$1", w.ID, failures, delay); err != nil {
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
		if err = notificationFence(ctx, tx, m, w.Generation); err != nil {
			return err
		}
		var ok bool
		if err = tx.QueryRow(ctx, "SELECT app.archive_notification($1,$2,$3)", w.ID, m.ID, m.ReadCount).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return notifications.ErrConflict
		}
		return nil
	})
}

var _ jobs.Queue = (*NotificationStore)(nil)
