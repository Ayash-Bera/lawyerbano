package db

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/jackc/pgx/v5"
)

type liveHistory struct {
	Epoch, Revision int64
	Operations      []liveOperation
}
type liveProof struct {
	History  liveHistory
	Security securityHistory
}

func liveHistoryAt(ctx context.Context, tx pgx.Tx) (liveHistory, error) {
	h := liveHistory{Operations: []liveOperation{}}
	var held bool
	if err := tx.QueryRow(ctx, "SELECT epoch,held,(SELECT revision FROM app.live_guard WHERE singleton) FROM app.recovery_barrier WHERE singleton").Scan(&h.Epoch, &held, &h.Revision); err != nil {
		return h, err
	}
	if held {
		return h, live.ErrRecovery
	}
	rows, err := tx.Query(ctx, "SELECT "+liveColumns+" FROM app.live_operations ORDER BY id LIMIT 501")
	if err != nil {
		return h, err
	}
	defer rows.Close()
	for rows.Next() {
		o, e := scanLive(rows)
		if e != nil {
			return h, e
		}
		if len(h.Operations) >= 500 || o.Epoch != h.Epoch {
			return h, live.ErrRecovery
		}
		if _, e = operationAuthority(o); e != nil {
			return h, e
		}
		h.Operations = append(h.Operations, o)
	}
	return h, rows.Err()
}
func (s *LiveStore) securityProof(ctx context.Context) (securityHistory, error) {
	if s == nil || s.accounts == nil || s.accounts.journal == nil {
		return securityHistory{}, live.ErrRecovery
	}
	h, err := s.accounts.history(ctx)
	if err != nil {
		return h, live.ErrRecovery
	}
	if err = s.accounts.journal.Verify(ctx, h.Epoch, h.Records); err != nil {
		if ctx.Err() != nil {
			return h, ctx.Err()
		}
		return h, identity.ErrRecoveryUnavailable
	}
	return h, nil
}
func (s *LiveStore) proof(ctx context.Context, own, minimum string) (liveProof, error) {
	var p liveProof
	if s == nil || s.pool == nil || s.journal == nil {
		return p, live.ErrRecovery
	}
	var err error
	p.Security, err = s.securityProof(ctx)
	if err != nil {
		return p, err
	}
	p.History, err = withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (liveHistory, error) { return liveHistoryAt(ctx, tx) })
	if err != nil {
		return p, err
	}
	if p.Security.Epoch != p.History.Epoch {
		return p, live.ErrRecovery
	}
	records := []recovery.Evidence{}
	var pending *liveOperation
	for i := range p.History.Operations {
		o := p.History.Operations[i]
		if o.State != "confirmed" {
			if o.ID != own || pending != nil {
				return p, live.ErrRecovery
			}
			pending = &o
			continue
		}
		records = append(records, recovery.Evidence{OperationID: o.ID, Kind: o.Kind, Stage: "intent", Body: o.Intent}, recovery.Evidence{OperationID: o.ID, Kind: o.Kind, Stage: "applied", Body: liveReceipt(o)})
	}
	candidates := [][]recovery.Evidence{records}
	if pending != nil {
		o := *pending
		intent := append(append([]recovery.Evidence{}, records...), recovery.Evidence{OperationID: o.ID, Kind: o.Kind, Stage: "intent", Body: o.Intent})
		candidates = [][]recovery.Evidence{intent}
		if o.State == "applied" {
			full := append(append([]recovery.Evidence{}, intent...), recovery.Evidence{OperationID: o.ID, Kind: o.Kind, Stage: "applied", Body: liveReceipt(o)})
			candidates = [][]recovery.Evidence{full}
			if minimum != "applied" {
				candidates = append(candidates, intent)
			}
		} else if minimum == "applied" {
			return p, live.ErrRecovery
		} else if minimum == "" {
			candidates = append(candidates, records)
		}
	}
	for _, candidate := range candidates {
		if err = s.journal.Verify(ctx, p.History.Epoch, candidate); err == nil {
			return p, nil
		}
		if ctx.Err() != nil {
			return p, ctx.Err()
		}
	}
	return p, live.ErrRecovery
}
func (s *LiveStore) checkProof(ctx context.Context, tx pgx.Tx, p liveProof) error {
	epoch, revision, err := s.lock(ctx, tx)
	if err != nil {
		return err
	}
	if epoch != p.History.Epoch || revision != p.History.Revision {
		return live.ErrRecovery
	}
	if err = exportSecurityCurrent(ctx, tx, p.Security); err != nil {
		return err
	}
	got, err := liveHistoryAt(ctx, tx)
	if err != nil {
		return err
	}
	before, _ := json.Marshal(p.History)
	after, _ := json.Marshal(got)
	if sha256.Sum256(before) != sha256.Sum256(after) {
		return live.ErrRecovery
	}
	return nil
}
func (s *LiveStore) CheckHistory(ctx context.Context) error {
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return err
	}
	return withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error { return s.checkProof(ctx, tx, p) })
}
func (s *LiveStore) confirm(ctx context.Context, o liveOperation) error {
	if o.State == "confirmed" {
		return nil
	}
	if o.State != "applied" {
		return live.ErrRecovery
	}
	if err := s.journal.Record(ctx, recovery.Evidence{OperationID: o.ID, Kind: o.Kind, Stage: "applied", Body: liveReceipt(o)}); err != nil {
		return livePending(ctx)
	}
	p, err := s.proof(ctx, o.ID, "applied")
	if err != nil {
		return err
	}
	return withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.checkProof(ctx, tx, p); err != nil {
			return err
		}
		current, err := scanLive(tx.QueryRow(ctx, "SELECT "+liveColumns+" FROM app.live_operations WHERE id=$1", o.ID))
		if err != nil {
			return err
		}
		confirmed := current.State == "confirmed"
		a, _ := json.Marshal(current)
		b, _ := json.Marshal(o)
		if confirmed {
			current.State = "applied"
			a, _ = json.Marshal(current)
		}
		if string(a) != string(b) {
			return live.ErrRecovery
		}
		if confirmed {
			return nil
		}
		_, err = tx.Exec(ctx, "UPDATE app.live_operations SET state='confirmed',confirmed_at=clock_timestamp() WHERE id=$1 AND state='applied'", o.ID)
		return err
	})
}

func (s *LiveStore) ReconcileLive(ctx context.Context) error {
	if s == nil || s.pool == nil || s.journal == nil || s.accounts == nil {
		return live.ErrRecovery
	}
	for count := 0; count < 20; count++ {
		var id string
		err := s.pool.QueryRow(ctx, "SELECT id FROM app.live_operations WHERE state='applied' OR (state='prepared' AND created_at<clock_timestamp()-interval '2 minutes') ORDER BY created_at,id LIMIT 1").Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		p, err := s.proof(ctx, id, "")
		if err != nil {
			return err
		}
		var o liveOperation
		for _, item := range p.History.Operations {
			if item.ID == id {
				o = item
			}
		}
		if o.ID == "" {
			return live.ErrRecovery
		}
		if err = s.journal.Record(ctx, recovery.Evidence{OperationID: id, Kind: o.Kind, Stage: "intent", Body: o.Intent}); err != nil {
			return livePending(ctx)
		}
		p, err = s.proof(ctx, id, "intent")
		if err != nil {
			return err
		}
		o, err = withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (liveOperation, error) {
			if err := s.checkProof(ctx, tx, p); err != nil {
				return liveOperation{}, err
			}
			current, err := scanLive(tx.QueryRow(ctx, "SELECT "+liveColumns+" FROM app.live_operations WHERE id=$1", id))
			if err != nil {
				return current, err
			}
			if current.State != "prepared" {
				return current, nil
			}
			current.Result = []byte(`{"error":"operation_aborted"}`)
			tag, err := tx.Exec(ctx, "UPDATE app.live_operations SET state='applied',result_body=$2 WHERE id=$1 AND state='prepared' AND created_at<clock_timestamp()-interval '2 minutes'", id, current.Result)
			if err == nil && tag.RowsAffected() != 1 {
				return current, live.ErrConflict
			}
			current.State = "applied"
			return current, err
		})
		if err != nil {
			return err
		}
		if err = s.confirm(ctx, o); err != nil {
			return err
		}
	}
	return nil
}
