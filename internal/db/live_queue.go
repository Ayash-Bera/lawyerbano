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
	discovery                   bool
	coursework                  *CourseworkStore
	attachments                 bool
}

func NewProductQueue(queue *LiveQueue, coursework *CourseworkStore, attachments bool) *LiveQueue {
	if queue == nil {
		return nil
	}
	q := *queue
	q.coursework, q.attachments = coursework, attachments
	return &q
}

func NewMediaDiscoveryQueue(store *Store, live *LiveStore, intake, scheduling, joining, discovery bool) *LiveQueue {
	q := NewLiveQueue(store, live, intake, scheduling, joining)
	q.discovery = intake && discovery
	return q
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
	var security securityHistory
	attachmentsReady := false
	if q.attachments && q.coursework != nil && q.coursework.pool == q.Store.pool {
		bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
		var err error
		security, err = q.coursework.securityProof(bounded)
		attachmentsReady = err == nil
		cancel()
	}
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
	read := func(enabled, attachments bool) (liveQueueMessage, error) {
		return withTx(ctx, q.Store.pool, func(ctx context.Context, tx pgx.Tx) (liveQueueMessage, error) {
			if attachments {
				if err := q.coursework.securityAt(ctx, tx, security); err != nil {
					return liveQueueMessage{}, err
				}
			}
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
			err := tx.QueryRow(ctx, "SELECT msg_id,read_count,message FROM app.read_product_job($1,$2,$3,$4,$5)", enabled && q.intake, enabled && q.scheduling, enabled && q.joining, enabled && q.discovery, attachments).Scan(&out.id, &out.count, &out.raw)
			if errors.Is(err, pgx.ErrNoRows) {
				return liveQueueMessage{}, nil
			}
			if err != nil {
				return out, err
			}
			err = tx.QueryRow(ctx, `SELECT $2::jsonb IS DISTINCT FROM jsonb_build_object('kind',kind,'operation_key',id::text)
 FROM app.attachment_work WHERE message_id=$1 FOR SHARE`, out.id, string(out.raw)).Scan(&out.invalid)
			if errors.Is(err, pgx.ErrNoRows) {
				err = nil
			}
			return out, err
		})
	}
	out, err := read(ready, attachmentsReady)
	// A held live proof must not spend retries or starve independent maintenance.
	if (ready || attachmentsReady) && err != nil && ctx.Err() == nil {
		out, err = read(false, false)
	}
	if err != nil {
		return nil, fmt.Errorf("read released queue: %w", err)
	}
	if out.id == 0 {
		return nil, nil
	}
	msg, err := jobs.Decode(out.id, out.raw)
	msg.ReadCount = out.count
	if out.invalid {
		return &msg, jobs.ErrInvalidContract
	}
	return &msg, err
}

func (q *LiveQueue) Archive(ctx context.Context, msg jobs.Message) error {
	if attachmentJob(msg.Kind) {
		return q.attachmentDelivery(ctx, msg, func(ctx context.Context, tx pgx.Tx) (bool, error) {
			var ok bool
			err := tx.QueryRow(ctx, "SELECT app.archive_job($1,$2)", msg.ID, msg.ReadCount).Scan(&ok)
			return ok, err
		})
	}
	if msg.Kind != "live_media_prepare" {
		return q.Store.Archive(ctx, msg)
	}
	if !q.discovery || q.live == nil {
		return live.ErrUnavailable
	}
	p, err := q.live.proof(ctx, "", "")
	if err != nil {
		return err
	}
	learning, err := q.live.learningProof(ctx)
	if err != nil {
		return err
	}
	return withTxErr(ctx, q.Store.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := q.live.checkProof(ctx, tx, p); err != nil {
			return err
		}
		if err := q.live.checkLearningProof(ctx, tx, learning); err != nil {
			return err
		}
		if err := q.live.discoveryConfirmedDeliveryAt(ctx, tx, msg); err != nil {
			return err
		}
		var ok bool
		if err := tx.QueryRow(ctx, "SELECT app.archive_job($1,$2)", msg.ID, msg.ReadCount).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return ErrStaleAttempt
		}
		return nil
	})
}

func (q *LiveQueue) Fail(ctx context.Context, msg jobs.Message, reason string, terminal bool) error {
	if attachmentJob(msg.Kind) {
		if reason == "invalid_contract" {
			return q.Store.Fail(ctx, msg, reason, terminal)
		}
		return q.attachmentDelivery(ctx, msg, func(ctx context.Context, tx pgx.Tx) (bool, error) {
			var ok bool
			err := tx.QueryRow(ctx, "SELECT app.fail_job($1,$2,$3,$4)", msg.ID, msg.ReadCount, reason, terminal).Scan(&ok)
			return ok, err
		})
	}
	if msg.Kind != "live_media_prepare" {
		return q.Store.Fail(ctx, msg, reason, terminal)
	}
	if !q.discovery || q.Store == nil || q.Store.pool == nil || !canonicalID(msg.OperationKey) {
		return ErrStaleAttempt
	}
	return withTxErr(ctx, q.Store.pool, func(ctx context.Context, tx pgx.Tx) error {
		var recorded bool
		if err := tx.QueryRow(ctx, "SELECT app.fail_discovery_delivery($1,$2,$3,$4,$5)", msg.ID, msg.ReadCount, msg.OperationKey, reason, terminal).Scan(&recorded); err != nil {
			return fmt.Errorf("record discovery delivery failure: %w", err)
		}
		if !recorded {
			return ErrStaleAttempt
		}
		return nil
	})
}

func attachmentJob(kind string) bool {
	return kind == "attachment_finalize" || kind == "attachment_scan" || kind == "attachment_cleanup"
}

func (q *LiveQueue) attachmentDelivery(ctx context.Context, msg jobs.Message, finish func(context.Context, pgx.Tx) (bool, error)) error {
	if q == nil || !q.attachments || q.coursework == nil || q.Store == nil || q.Store.pool == nil || q.coursework.pool != q.Store.pool || !canonicalID(msg.OperationKey) || msg.Kind == "attachment_cleanup" {
		return ErrStaleAttempt
	}
	proof, err := q.coursework.securityProof(ctx)
	if err != nil {
		return err
	}
	return withTxErr(ctx, q.Store.pool, func(ctx context.Context, tx pgx.Tx) error {
		store := NewAttachmentStore(q.Store.pool, q.coursework)
		if err := store.workAuthorityAt(ctx, tx, msg.OperationKey, proof); err != nil {
			return err
		}
		var bound bool
		if err := tx.QueryRow(ctx, "SELECT app.attachment_message_current($1,$2,$3,$4)", msg.ID, msg.ReadCount, msg.Kind, msg.OperationKey).Scan(&bound); err != nil {
			return err
		}
		if !bound {
			return ErrStaleAttempt
		}
		ok, err := finish(ctx, tx)
		if err != nil {
			return err
		}
		if !ok {
			return ErrStaleAttempt
		}
		if err = store.workAuthorityAt(ctx, tx, msg.OperationKey, proof); err != nil {
			return err
		}
		if err = tx.QueryRow(ctx, "SELECT app.attachment_delivery_retained($1,$2,$3,$4)", msg.ID, msg.ReadCount, msg.Kind, msg.OperationKey).Scan(&bound); err != nil {
			return err
		}
		if !bound {
			return ErrStaleAttempt
		}
		return nil
	})
}

type liveQueueMessage struct {
	id      int64
	count   int
	raw     []byte
	invalid bool
}
