package db

import (
	"context"
	"errors"
	"fmt"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/jackc/pgx/v5"
)

func (s *LiveStore) EnqueueLiveTasks(ctx context.Context, intake, scheduling, joining bool, limit int) error {
	if ctx == nil || limit < 1 || limit > 100 {
		return live.ErrValidation
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !intake {
		return nil
	}
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return err
	}
	finance, err := s.learningProof(ctx)
	if err != nil {
		return err
	}
	err = withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.checkProof(ctx, tx, p); err != nil {
			return err
		}
		epoch, revision, err := s.payments.lock(ctx, tx)
		if err != nil {
			return err
		}
		if epoch != finance.Finance.Epoch || revision != finance.Finance.Revision || finance.Security.Epoch != epoch {
			return live.ErrRecovery
		}
		if err = exportSecurityCurrent(ctx, tx, finance.Security); err != nil {
			return err
		}
		if err = learningFinanceCurrent(ctx, tx, finance.Finance); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT c.kind,c.operation_key,c.generation FROM app.live_job_candidates($1,$2,$3) c
 WHERE NOT EXISTS(SELECT 1 FROM app.live_job_schedules s WHERE (s.kind,s.operation_key,s.generation)=(c.kind,c.operation_key,c.generation))
 ORDER BY c.kind,c.operation_key,c.generation LIMIT 501`, intake, scheduling, scheduling && joining)
		if err != nil {
			return err
		}
		tasks, err := pgx.CollectRows(rows, pgx.RowToStructByPos[liveEnqueueTask])
		if err != nil {
			return err
		}
		if len(tasks) > 500 {
			return live.ErrRecovery
		}
		queued := 0
		for _, task := range tasks {
			valid, err := s.liveEnqueueAt(ctx, tx, task)
			if err != nil {
				return err
			}
			if !valid {
				continue
			}
			if _, err = tx.Exec(ctx, "SELECT app.enqueue_live_job($1,$2,$3)", task.Kind, task.ID, task.Generation); err != nil {
				return err
			}
			queued++
			if queued == limit {
				break
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("enqueue live tasks: %w", err)
	}
	return nil
}

type liveEnqueueTask struct {
	Kind, ID   string
	Generation int64
}

// Queue publication authenticates provenance; each consumer still reloads current authority.
func (s *LiveStore) liveEnqueueAt(ctx context.Context, tx pgx.Tx, task liveEnqueueTask) (bool, error) {
	switch task.Kind {
	case "live_host":
		r, err := hostRequestAt(ctx, tx, task.ID)
		if err != nil {
			return false, err
		}
		if err = hostCurrent(ctx, tx, r); err != nil {
			return false, err
		}
		return r.Mutation.Change.Enabled, nil
	case "live_schedule":
		r, err := scheduleRequestAt(ctx, tx, task.ID)
		if err != nil {
			return false, err
		}
		if r.Operation.State != "confirmed" || scheduleApplied(r.Operation, r.Mutation) != nil {
			return false, live.ErrRecovery
		}
		a, err := s.scheduleClass(ctx, tx, r.Mutation.Work.ClassID, false)
		if err != nil {
			return false, err
		}
		if a.RequestOperationID != task.ID {
			return false, live.ErrRecovery
		}
		return true, nil
	case "live_registration":
		r, err := registrationAt(ctx, tx, task.ID)
		if err != nil {
			return false, err
		}
		head, err := registrationHead(ctx, tx, r.Request.BindingID)
		if err != nil {
			return false, err
		}
		if head.Operation.ID != task.ID || r.Operation.State != "confirmed" || scheduleApplied(r.Operation, r.Request) != nil {
			return false, live.ErrRecovery
		}
		if err = registrationHistory(ctx, tx, r.Request, ""); err != nil {
			return false, err
		}
		return true, nil
	case "live_permit_registration":
		p, err := permitAt(ctx, tx, task.ID)
		if err != nil {
			return false, err
		}
		if p.Operation.State != "confirmed" || scheduleApplied(p.Operation, p.Allocation) != nil || p.Allocation.Work.Purpose != "join" {
			return false, live.ErrRecovery
		}
		w := p.Allocation.Work
		binding := registrationBinding(live.RegistrationWork{ClassID: w.ClassID, ClassRevision: w.ClassRevision, ProviderAccountID: w.ProviderAccountID, MeetingID: w.MeetingID}, w.AccountID)
		head, err := registrationHead(ctx, tx, binding)
		if errors.Is(err, pgx.ErrNoRows) {
			return task.Generation == 0, nil
		}
		if err != nil {
			return false, err
		}
		if err = registrationHistory(ctx, tx, head.Request, ""); err != nil {
			return false, err
		}
		result, found, err := registrationResultAt(ctx, tx, head.Request, "")
		if err != nil {
			return false, err
		}
		if task.Generation == 0 {
			return !found || result.Result.Outcome != "approved", nil
		}
		return task.Generation == 1 && found && result.Result.Outcome == "pending" && head.Request.Work.Action == "create" && head.Request.PermitID == task.ID && head.Operation.State == "confirmed" && scheduleApplied(head.Operation, head.Request) == nil, nil
	case "live_recording":
		a, err := s.scheduleClass(ctx, tx, task.ID, false)
		if err != nil {
			return false, err
		}
		d, err := s.liveActivityDataAt(ctx, tx, "")
		if err != nil {
			return false, err
		}
		now, err := scheduleClock(ctx, tx)
		if err != nil {
			return false, err
		}
		state, err := liveSessionProjection(d.Events, a, now)
		return err == nil && state.StartedAt != nil && state.EndedAt == nil, err
	}
	return false, live.ErrValidation
}
