package db

import (
	"context"
	"fmt"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/jackc/pgx/v5"
)

type liveDeliveryKey struct{}

func (s *LiveStore) BeginLiveDelivery(ctx context.Context, msg jobs.Message) (context.Context, error) {
	if ctx == nil || s == nil || s.pool == nil || msg.ID <= 0 || msg.ReadCount < 1 || msg.ReadCount > jobs.MaxDeliveries || !canonicalID(msg.OperationKey) {
		return nil, jobs.ErrInvalidContract
	}
	switch msg.Kind {
	case "live_webhook", "live_host", "live_schedule", "live_registration", "live_permit_registration", "live_recording", "live_media_prepare":
	default:
		return nil, jobs.ErrInvalidContract
	}
	deadline, ok := ctx.Deadline()
	if !ok || deadline.After(time.Now().Add(20*time.Second)) {
		return nil, ErrStaleAttempt
	}
	err := withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var until *time.Time
		if err := tx.QueryRow(ctx, "SELECT app.claim_live_delivery($1,$2,$3,$4)", msg.ID, msg.ReadCount, msg.Kind, msg.OperationKey).Scan(&until); err != nil {
			return fmt.Errorf("claim live delivery: %w", err)
		}
		if until == nil || deadline.After(*until) {
			return ErrStaleAttempt
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return context.WithValue(ctx, liveDeliveryKey{}, msg), nil
}

func (s *LiveStore) CompleteLiveDelivery(ctx context.Context) error {
	if ctx == nil || s == nil || s.pool == nil {
		return ErrStaleAttempt
	}
	msg, ok := ctx.Value(liveDeliveryKey{}).(jobs.Message)
	if !ok {
		return ErrStaleAttempt
	}
	var proof liveProof
	var learning learningProof
	if msg.Kind == "live_media_prepare" {
		var err error
		proof, err = s.proof(ctx, "", "")
		if err != nil {
			return err
		}
		learning, err = s.learningProof(ctx)
		if err != nil {
			return err
		}
	}
	return withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if msg.Kind == "live_media_prepare" {
			if err := s.checkProof(ctx, tx, proof); err != nil {
				return err
			}
			if err := s.checkLearningProof(ctx, tx, learning); err != nil {
				return err
			}
			if err := s.discoveryConfirmedDeliveryAt(ctx, tx, msg); err != nil {
				return err
			}
		}
		var completed bool
		if err := tx.QueryRow(ctx, "SELECT app.complete_live_delivery($1,$2,$3,$4)", msg.ID, msg.ReadCount, msg.Kind, msg.OperationKey).Scan(&completed); err != nil {
			return fmt.Errorf("complete live delivery: %w", err)
		}
		if !completed {
			return ErrStaleAttempt
		}
		return nil
	})
}

func checkLiveDelivery(ctx context.Context, tx pgx.Tx) error {
	msg, ok := ctx.Value(liveDeliveryKey{}).(jobs.Message)
	if !ok {
		return nil
	}
	var current bool
	if err := tx.QueryRow(ctx, "SELECT app.check_live_delivery($1,$2,$3,$4)", msg.ID, msg.ReadCount, msg.Kind, msg.OperationKey).Scan(&current); err != nil {
		return fmt.Errorf("check live delivery: %w", err)
	}
	if !current {
		return ErrStaleAttempt
	}
	return nil
}
