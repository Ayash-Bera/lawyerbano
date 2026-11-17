package db

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/jackc/pgx/v5"
)

type LiveQueue struct {
	*Store
	live                        *LiveStore
	intake, scheduling, joining bool
}

func NewLiveQueue(store *Store, live *LiveStore, intake, scheduling, joining bool) *LiveQueue {
	return &LiveQueue{Store: store, live: live, intake: intake, scheduling: intake && scheduling, joining: intake && scheduling && joining}
}

func (q *LiveQueue) Next(ctx context.Context) (*jobs.Message, error) {
	if ctx == nil || q == nil || q.Store == nil || q.Store.pool == nil {
		return nil, jobs.ErrInvalidContract
	}
	var p liveProof
	var finance learningProof
	ready := false
	if q.intake && q.live != nil && q.live.pool == q.Store.pool {
		bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
		var err error
		p, err = q.live.proof(bounded, "", "")
		if err == nil {
			finance, err = q.live.learningProof(bounded)
		}
		ready = err == nil
		cancel()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	read := func(enabled bool) (liveQueueMessage, error) {
		return withTx(ctx, q.Store.pool, func(ctx context.Context, tx pgx.Tx) (liveQueueMessage, error) {
			if enabled {
				if err := q.live.checkProof(ctx, tx, p); err != nil {
					return liveQueueMessage{}, err
				}
				epoch, revision, err := q.live.payments.lock(ctx, tx)
				if err != nil {
					return liveQueueMessage{}, err
				}
				if epoch != finance.Finance.Epoch || revision != finance.Finance.Revision || finance.Security.Epoch != epoch {
					return liveQueueMessage{}, live.ErrRecovery
				}
				if err = exportSecurityCurrent(ctx, tx, finance.Security); err != nil {
					return liveQueueMessage{}, err
				}
				if err = learningFinanceCurrent(ctx, tx, finance.Finance); err != nil {
					return liveQueueMessage{}, err
				}
			}
			var out liveQueueMessage
			err := tx.QueryRow(ctx, "SELECT msg_id,read_count,message FROM app.read_live_job($1,$2,$3)", enabled && q.intake, enabled && q.scheduling, enabled && q.joining).Scan(&out.id, &out.count, &out.raw)
			if errors.Is(err, pgx.ErrNoRows) {
				return liveQueueMessage{}, nil
			}
			return out, err
		})
	}
	out, err := read(ready)
	// A held live proof must not spend retries or starve independent maintenance.
	if ready && err != nil && ctx.Err() == nil {
		out, err = read(false)
	}
	if err != nil {
		return nil, fmt.Errorf("read released queue: %w", err)
	}
	if out.id == 0 {
		return nil, nil
	}
	msg, err := jobs.Decode(out.id, out.raw)
	msg.ReadCount = out.count
	return &msg, err
}

type liveQueueMessage struct {
	id    int64
	count int
	raw   []byte
}
