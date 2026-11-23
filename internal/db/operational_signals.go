package db

import (
	"context"
	"fmt"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/observability"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type OperationalStore struct {
	pool     *pgxpool.Pool
	identity *IdentityStore
}

func NewOperationalStore(pool *pgxpool.Pool, accounts *IdentityStore) *OperationalStore {
	return &OperationalStore{pool: pool, identity: accounts}
}

func (s *OperationalStore) WriteObservation(parent context.Context, o observability.Observation) error {
	if s == nil || s.pool == nil {
		return identity.ErrRecoveryUnavailable
	}
	if err := o.Validate(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	_, err := s.pool.Exec(ctx, `INSERT INTO app.operational_observations(signal,component,value,observed_at,complete) VALUES($1,$2,$3,$4,$5)
 ON CONFLICT(signal,component) DO UPDATE SET
 value=CASE WHEN EXCLUDED.observed_at=app.operational_observations.observed_at THEN app.operational_observations.value ELSE EXCLUDED.value END,
 observed_at=EXCLUDED.observed_at,
 complete=CASE WHEN EXCLUDED.observed_at=app.operational_observations.observed_at
 THEN app.operational_observations.complete AND EXCLUDED.complete AND app.operational_observations.value=EXCLUDED.value ELSE EXCLUDED.complete END
 WHERE EXCLUDED.observed_at>=app.operational_observations.observed_at`, o.Signal, o.Component, o.Value, o.ObservedAt, o.Complete)
	if err != nil {
		return fmt.Errorf("store operational observation: %w", err)
	}
	return nil
}

// QueueObservations measures metadata only. It neither consumes nor releases work.
func (s *OperationalStore) QueueObservations(parent context.Context) ([]observability.Observation, error) {
	if s == nil || s.pool == nil {
		return nil, identity.ErrRecoveryUnavailable
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	var age, failures int64
	var at time.Time
	var complete bool
	if err := s.pool.QueryRow(ctx, "SELECT oldest_seconds,failures_last_15m,observed_at,complete FROM app.operational_queue_sample()").Scan(&age, &failures, &at, &complete); err != nil {
		return nil, fmt.Errorf("sample queue metadata: %w", err)
	}
	return []observability.Observation{{Key: observability.Key{Signal: observability.QueueAge, Component: observability.Main}, Value: age, ObservedAt: at, Complete: complete}, {Key: observability.Key{Signal: observability.QueueFailures, Component: observability.Main}, Value: failures, ObservedAt: at, Complete: complete}}, nil
}

func (s *OperationalStore) OperationalObservations(ctx context.Context, session identity.Session) ([]observability.Observation, error) {
	if s == nil || s.pool == nil || s.identity == nil || s.identity.pool != s.pool || s.identity.journal == nil {
		return nil, identity.ErrRecoveryUnavailable
	}
	proof, err := s.identity.history(ctx)
	if err != nil {
		return nil, identity.ErrRecoveryUnavailable
	}
	if err = s.identity.journal.Verify(ctx, proof.Epoch, proof.Records); err != nil {
		return nil, identity.ErrRecoveryUnavailable
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) ([]observability.Observation, error) {
		if err := s.operationalSecurityGuard(ctx, tx, proof, session.Account.ID); err != nil {
			return nil, err
		}
		actor, err := s.identity.currentActor(ctx, tx, session, true)
		if err != nil {
			return nil, err
		}
		if actor.Role != "super_admin" || actor.Blocked {
			return nil, identity.ErrForbidden
		}
		rows, err := tx.Query(ctx, "SELECT signal,component,value,observed_at,complete FROM app.operational_observations ORDER BY signal,component LIMIT 15")
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := make([]observability.Observation, 0, observability.MaxObservations)
		for rows.Next() {
			var o observability.Observation
			if err := rows.Scan(&o.Signal, &o.Component, &o.Value, &o.ObservedAt, &o.Complete); err != nil {
				return nil, err
			}
			if o.Validate() != nil || len(out) >= observability.MaxObservations {
				return nil, observability.ErrInvalidObservation
			}
			out = append(out, o)
		}
		return out, rows.Err()
	})
}
