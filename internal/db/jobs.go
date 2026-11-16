package db

import (
	"context"
	"errors"
	"fmt"

	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/jackc/pgx/v5"
)

var ErrStaleAttempt = errors.New("job attempt lease is stale")

func (s *Store) EnqueueCleanup(ctx context.Context) error {
	return withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var id int64
		if err := tx.QueryRow(ctx, "SELECT app.enqueue_rate_cleanup()").Scan(&id); err != nil {
			return fmt.Errorf("enqueue cleanup: %w", err)
		}
		return nil
	})
}
func (s *Store) Next(ctx context.Context) (*jobs.Message, error) {
	var raw []byte
	msg, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (*jobs.Message, error) {
		msg := &jobs.Message{}
		err := tx.QueryRow(ctx, "SELECT msg_id,read_count,message FROM app.read_job()").Scan(&msg.ID, &msg.ReadCount, &raw)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read queue: %w", err)
		}
		return msg, nil
	})
	if err != nil || msg == nil {
		return msg, err
	}
	decoded, err := jobs.Decode(msg.ID, raw)
	decoded.ReadCount = msg.ReadCount
	return &decoded, err
}

func (s *Store) Archive(ctx context.Context, msg jobs.Message) error {
	return withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var archived bool
		if err := tx.QueryRow(ctx, "SELECT app.archive_job($1,$2)", msg.ID, msg.ReadCount).Scan(&archived); err != nil {
			return fmt.Errorf("archive job: %w", err)
		}
		if !archived {
			return ErrStaleAttempt
		}
		return nil
	})
}

func (s *Store) ClaimAttempt(ctx context.Context, key string) (int64, bool, error) {
	type attempt struct {
		revision  int64
		completed bool
	}
	value, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (attempt, error) {
		if key == "" || len(key) > 200 {
			return attempt{}, errors.New("invalid operation key")
		}
		var revision int64
		var completed bool
		err := tx.QueryRow(ctx, `INSERT INTO app.job_attempts(operation_key,revision,lease_until) VALUES($1,1,now()+interval '30 seconds')
 ON CONFLICT(operation_key) DO UPDATE SET revision=app.job_attempts.revision+1,lease_until=now()+interval '30 seconds'
 WHERE app.job_attempts.completed_at IS NOT NULL OR app.job_attempts.lease_until<=now()
 RETURNING revision,completed_at IS NOT NULL`, key).Scan(&revision, &completed)
		if errors.Is(err, pgx.ErrNoRows) {
			return attempt{}, ErrStaleAttempt
		}
		if err != nil {
			return attempt{}, fmt.Errorf("claim job attempt: %w", err)
		}
		return attempt{revision, completed}, nil
	})
	return value.revision, value.completed, err
}

func (s *Store) CompleteCleanup(ctx context.Context, key string, revision int64) error {
	return withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var current int64
		var live, done bool
		err := tx.QueryRow(ctx, "SELECT revision,lease_until>clock_timestamp(),completed_at IS NOT NULL FROM app.job_attempts WHERE operation_key=$1 FOR UPDATE", key).Scan(&current, &live, &done)
		if err != nil {
			return fmt.Errorf("lock cleanup attempt: %w", err)
		}
		if current != revision || !live {
			return ErrStaleAttempt
		}
		if done {
			return nil
		}
		if _, err := tx.Exec(ctx, "DELETE FROM app.rate_windows WHERE window_start<now()-interval '2 days'"); err != nil {
			return fmt.Errorf("prune rate windows: %w", err)
		}
		if _, err := tx.Exec(ctx, "UPDATE app.job_attempts SET completed_at=now() WHERE operation_key=$1 AND revision=$2", key, revision); err != nil {
			return fmt.Errorf("complete cleanup: %w", err)
		}
		return nil
	})
}

func (s *Store) HandleJob(ctx context.Context, msg jobs.Message) error {
	if msg.Kind != "prune_rate_windows" {
		return errors.New("job kind is not implemented")
	}
	revision, done, err := s.ClaimAttempt(ctx, msg.OperationKey)
	if err != nil {
		return err
	}
	if done {
		return nil
	}
	return s.CompleteCleanup(ctx, msg.OperationKey, revision)
}

func (s *Store) Fail(ctx context.Context, msg jobs.Message, reason string, terminal bool) error {
	return withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var recorded bool
		if err := tx.QueryRow(ctx, "SELECT app.fail_job($1,$2,$3,$4)", msg.ID, msg.ReadCount, reason, terminal).Scan(&recorded); err != nil {
			return fmt.Errorf("record job failure: %w", err)
		}
		if !recorded {
			return ErrStaleAttempt
		}
		return nil
	})
}
