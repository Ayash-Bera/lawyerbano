package db

import (
	"context"
	"encoding/hex"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/announcements"
	"github.com/jackc/pgx/v5"
)

func (s *AnnouncementStore) ClaimDelivery(ctx context.Context, binding string) (*announcements.Delivery, error) {
	decoded, err := hex.DecodeString(binding)
	if err != nil || len(decoded) != 32 || hex.EncodeToString(decoded) != binding {
		return nil, announcements.ErrDelivery
	}
	if _, err = s.access.access.learningProof(ctx); err != nil {
		return nil, err
	}
	return withTx(ctx, s.access.access.pool, func(ctx context.Context, tx pgx.Tx) (*announcements.Delivery, error) {
		var d announcements.Delivery
		err := tx.QueryRow(ctx, `WITH candidate AS (
 SELECT o.event_id,o.account_id FROM app.announcement_outbox o JOIN app.announcement_publications p ON p.event_id=o.event_id
 WHERE o.delivery_status='pending_delivery' AND o.generation<5 AND p.category IN('operational','promotional')
 AND o.next_attempt_at<=clock_timestamp() AND (o.lease_until IS NULL OR o.lease_until<=clock_timestamp())
 AND (o.first_attempt_at IS NULL OR o.first_attempt_at>clock_timestamp()-interval '24 hours')
 AND (o.provider_binding='' OR o.provider_binding=$1)
 ORDER BY o.next_attempt_at,o.event_id,o.account_id LIMIT 1 FOR UPDATE OF o SKIP LOCKED)
 UPDATE app.announcement_outbox o SET generation=generation+1,provider_binding=$1,
 first_attempt_at=coalesce(first_attempt_at,clock_timestamp()),lease_until=clock_timestamp()+interval '30 seconds'
 FROM candidate c WHERE o.event_id=c.event_id AND o.account_id=c.account_id
 RETURNING o.event_id,o.account_id,o.provider_binding,o.generation`, binding).Scan(&d.EventID, &d.AccountID, &d.ProviderBinding, &d.Generation)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		return &d, nil
	})
}

func (s *AnnouncementStore) DeliverChannel(ctx context.Context, d announcements.Delivery, channel string, sender announcements.Sender) error {
	if sender == nil || sender.Binding() != d.ProviderBinding || !canonicalID(d.EventID) || !canonicalID(d.AccountID) || d.Generation < 1 || d.Generation > 5 || channel != "email" && channel != "push" {
		return announcements.ErrDelivery
	}
	p, err := s.access.access.learningProof(ctx)
	if err != nil {
		return err
	}
	return withTxErr(ctx, s.access.access.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.access.lockAuthority(ctx, tx, p, d.AccountID); err != nil {
			return err
		}
		before, err := liveAuthorityAt(ctx, tx, d.AccountID)
		if err != nil {
			return err
		}
		notice, err := announcementNoticeAt(ctx, tx, d.AccountID, d.EventID, p)
		if err != nil {
			return err
		}
		var key string
		var receipt *string
		var lease, horizon time.Time
		err = tx.QueryRow(ctx, `SELECT `+channel+`_key,`+channel+`_receipt,lease_until,first_attempt_at+interval '24 hours'
 FROM app.announcement_outbox WHERE event_id=$1 AND account_id=$2 AND generation=$3 AND provider_binding=$4 FOR UPDATE`, d.EventID, d.AccountID, d.Generation, d.ProviderBinding).Scan(&key, &receipt, &lease, &horizon)
		if err != nil {
			return announcements.ErrDelivery
		}
		now, err := scheduleClock(ctx, tx)
		if err != nil {
			return err
		}
		if !now.Before(lease) || !now.Before(horizon) {
			return announcements.ErrDelivery
		}
		if receipt != nil {
			return nil
		}
		// Authority locks span provider acceptance and its durable receipt.
		sendCtx, cancel := context.WithTimeout(ctx, min(time.Until(lease), time.Until(horizon), 10*time.Second))
		defer cancel()
		accepted, err := sender.Send(sendCtx, announcements.SendRequest{Channel: channel, AccountID: d.AccountID, IdempotencyKey: key, Notice: notice})
		if err != nil {
			return err
		}
		if !canonicalID(accepted) {
			return announcements.ErrDelivery
		}
		after, err := liveAuthorityAt(ctx, tx, d.AccountID)
		if err != nil {
			return err
		}
		if before != after {
			return announcements.ErrDelivery
		}
		result, err := tx.Exec(ctx, `UPDATE app.announcement_outbox SET `+channel+`_receipt=$5
 WHERE event_id=$1 AND account_id=$2 AND generation=$3 AND provider_binding=$4
 AND lease_until>clock_timestamp() AND first_attempt_at>clock_timestamp()-interval '24 hours'`, d.EventID, d.AccountID, d.Generation, d.ProviderBinding, accepted)
		if err != nil {
			return err
		}
		if result.RowsAffected() != 1 {
			return announcements.ErrDelivery
		}
		return nil
	})
}

func (s *AnnouncementStore) RetryDelivery(ctx context.Context, d announcements.Delivery, delay time.Duration) error {
	if delay < time.Second || delay > announcements.DeliveryHorizon {
		return announcements.ErrDelivery
	}
	result, err := s.access.access.pool.Exec(ctx, `UPDATE app.announcement_outbox SET next_attempt_at=clock_timestamp()+$5*interval '1 second'
 WHERE event_id=$1 AND account_id=$2 AND generation=$3 AND provider_binding=$4 AND lease_until>clock_timestamp()`, d.EventID, d.AccountID, d.Generation, d.ProviderBinding, int64(delay/time.Second))
	if err != nil {
		return err
	}
	if result.RowsAffected() != 1 {
		return announcements.ErrDelivery
	}
	return nil
}

var _ announcements.DeliveryRepository = (*AnnouncementStore)(nil)
