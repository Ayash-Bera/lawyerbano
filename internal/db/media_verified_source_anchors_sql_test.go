package db

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/media"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// These opt-in tests use real transactions and original fixture writers, never provider calls.
func sourceAnchorSQLFixture(t *testing.T) (mediaTestFixture, media.SourceVerificationReference, string, string, string) {
	t.Helper()
	f, work, _ := mediaVerifiedFixture(t)
	caller, grantor, replacement := "ffffffff-ffff-4fff-8fff-ffffffffffff", sourceAnchorID(1), sourceAnchorID(2)
	for _, id := range []string{caller, grantor, replacement} {
		if _, err := f.owner.Exec(f.ctx, "INSERT INTO app.accounts(id,provider_issuer,provider_subject,role) VALUES($1,'source-lock-fixture',$2,'student')", id, id); err != nil {
			t.Fatal(err)
		}
		if _, err := f.owner.Exec(f.ctx, "INSERT INTO app.authorization_anchors(account_id) VALUES($1)", id); err != nil {
			t.Fatal(err)
		}
	}
	if f.work.Authority.AccountID <= grantor || f.instructor <= grantor || f.work.Authority.AccountID >= caller || f.instructor >= caller {
		t.Fatal("fixture lacks distinct lower-sorting source actors")
	}
	grant := uuid.NewString()
	// Expired selection-only row: it enlarges the lock union without granting access.
	if _, err := f.owner.Exec(f.ctx, `INSERT INTO app.permission_grants(id,account_id,granted_by,action,resource_type,resource_id,starts_at,expires_at)
 VALUES($1,$2,$3,'source-fixture','batch',$4,clock_timestamp()-interval '2 days',clock_timestamp()-interval '1 day')`, grant, f.instructor, grantor, f.batch); err != nil {
		t.Fatal(err)
	}
	ref, err := withTx(f.ctx, f.store.pool, func(ctx context.Context, tx pgx.Tx) (media.SourceVerificationReference, error) {
		chain, err := mediaChainAt(ctx, tx, work.TaskID)
		if err != nil {
			return media.SourceVerificationReference{}, err
		}
		var begin string
		for _, r := range chain {
			if r.Work.Transfer != nil && r.Work.Transfer.Step == media.TransferBegin {
				if begin != "" {
					return media.SourceVerificationReference{}, media.ErrRecovery
				}
				begin = r.Work.MutationOperationID
			}
		}
		v := work.Verification
		if v == nil || begin == "" {
			return media.SourceVerificationReference{}, media.ErrRecovery
		}
		write := media.SourceWriteReceipt{Intent: media.UploadIntent{Version: 1, Object: v.Object.Object, DispatchID: begin}, Receipt: v.Object}
		return media.SourceVerificationReference{TaskID: work.TaskID, ResultOperationID: chain[0].Plan.ResultID,
			ResultSHA256: fmt.Sprintf("%x", hashBytes(chain[0].ResultBody)), WriteOperationID: begin, WriteReceiptSHA256: mediaDigest(write)}, nil
	})
	if err != nil {
		t.Fatal("original source reference", err)
	}
	return f, ref, caller, grantor, grant
}

type sourceLockTraceTx struct {
	pgx.Tx
	mu     sync.Mutex
	locks  []string
	onLock func(string)
}

func (tx *sourceLockTraceTx) record(query string, args []any) {
	entry := ""
	switch {
	case strings.Contains(query, "app.security_guard") && strings.Contains(query, "FOR UPDATE"):
		entry = "security"
	case strings.Contains(query, "app.authorization_anchors") && strings.Contains(query, "FOR SHARE"):
		entry = "anchor:" + args[0].(string)
	case strings.Contains(query, "app.lock_recovery_epoch()"):
		entry = "recovery"
	case strings.Contains(query, "app.lock_live_guard()"):
		entry = "live"
	case strings.Contains(query, "FOR UPDATE") || strings.Contains(query, "FOR SHARE") || strings.Contains(query, "pg_advisory_xact_lock"):
		entry = "resource:" + query
	}
	if entry != "" {
		tx.mu.Lock()
		tx.locks = append(tx.locks, entry)
		tx.mu.Unlock()
		if tx.onLock != nil {
			tx.onLock(entry)
		}
	}
}
func (tx *sourceLockTraceTx) snapshot() []string {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	return append([]string{}, tx.locks...)
}
func (tx *sourceLockTraceTx) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	tx.record(query, args)
	return tx.Tx.QueryRow(ctx, query, args...)
}
func (tx *sourceLockTraceTx) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	tx.record(query, args)
	return tx.Tx.Query(ctx, query, args...)
}
func (tx *sourceLockTraceTx) Exec(ctx context.Context, query string, args ...any) (pgconn.CommandTag, error) {
	tx.record(query, args)
	return tx.Tx.Exec(ctx, query, args...)
}

func TestDisposableMediaVerifiedSourceAnchorOrder(t *testing.T) {
	f, ref, caller, grantor, _ := sourceAnchorSQLFixture(t)
	proof, err := f.store.proof(f.ctx, "", "")
	if err != nil {
		t.Fatal(err)
	}
	learning, err := f.store.learningProof(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = withTxErr(withLiveAuthorityAnchors(f.ctx, caller), f.store.pool, func(ctx context.Context, real pgx.Tx) error {
		tx := &sourceLockTraceTx{Tx: real}
		ctx, plan, err := f.media.mediaSourcePrepareAnchors(ctx, tx, ref)
		if err != nil {
			return err
		}
		want := []string{"security"}
		for _, id := range plan.all {
			want = append(want, "anchor:"+id)
		}
		if plan.all[0] != grantor || !reflect.DeepEqual(tx.snapshot(), want) || len(plan.base) < 3 {
			return fmt.Errorf("preplanning acquired a partial or late union: %v", tx.snapshot())
		}
		if err = f.store.checkProof(ctx, tx, proof); err != nil {
			return err
		}
		if err = f.media.mediaSourceCheckAnchors(ctx, tx, ref, plan); err != nil {
			return err
		}
		state, err := f.media.mediaStateAt(ctx, tx, ref.TaskID, "", learning)
		if err != nil {
			return err
		}
		if _, err = mediaVerifiedSourceAt(ctx, tx, state, ref, proof.History.Epoch); err != nil {
			return err
		}
		seen := map[string]bool{}
		common := false
		for _, entry := range tx.snapshot() {
			if entry == "recovery" {
				common = true
			}
			if strings.HasPrefix(entry, "anchor:") {
				if common && !seen[entry] {
					return fmt.Errorf("new anchor after common guard: %s", entry)
				}
				seen[entry] = true
			}
		}
		if !common || len(seen) != len(plan.all) {
			return errors.New("common guard or complete anchor set not reached")
		}
		return f.media.mediaSourceCheckAnchors(ctx, tx, ref, plan)
	})
	if err != nil {
		t.Fatal("actual guarded source transaction", err)
	}
	called := 0
	err = f.media.WithVerifiedSourceRead(withLiveAuthorityAnchors(f.ctx, caller), ref, func(ctx context.Context, _ pgx.Tx, reader media.SourceVerifiedReader) error {
		called++
		p, err := reader.ReadVerifiedSource(ctx, ref)
		if err == nil && (p.Reference != ref || !p.Confirmed || p.Held) {
			return media.ErrRecovery
		}
		return err
	})
	if err != nil || called != 1 {
		t.Fatal("current source callback not reached exactly once", called, err)
	}
}

func TestDisposableMediaVerifiedSourceAnchorDrift(t *testing.T) {
	f, ref, caller, _, grant := sourceAnchorSQLFixture(t)
	tx, err := f.store.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	ctx, plan, err := f.media.mediaSourcePrepareAnchors(withLiveAuthorityAnchors(f.ctx, caller), tx, ref)
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"grantor", "reservation plan"} {
		save, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var tag pgconn.CommandTag
		if kind == "grantor" {
			tag, err = save.Exec(ctx, "UPDATE app.permission_grants SET granted_by=$1 WHERE id=$2", sourceAnchorID(2), grant)
		} else {
			tag, err = save.Exec(ctx, "UPDATE app.schedule_reservations SET released_by=$1 WHERE class_id=$2 AND resource_kind='person' AND released_by IS NULL", ref.ResultOperationID, f.work.ClassID)
		}
		if err != nil || tag.RowsAffected() == 0 {
			t.Fatal("drift not applied in savepoint", kind, err)
		}
		traced := &sourceLockTraceTx{Tx: save}
		if err = f.media.mediaSourceCheckAnchors(ctx, traced, ref, plan); !errors.Is(err, media.ErrRecovery) || len(traced.snapshot()) != 0 {
			t.Fatal("changed plan acquired more locks or survived", kind, traced.snapshot(), err)
		}
		if err = save.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if err = f.media.mediaSourceCheckAnchors(ctx, tx, ref, plan); err != nil {
			t.Fatal("restored original plan refused", err)
		}
	}
}

func TestDisposableMediaVerifiedSourceAnchorWait(t *testing.T) {
	f, ref, caller, grantor, _ := sourceAnchorSQLFixture(t)
	proof, err := f.store.proof(f.ctx, "", "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	defer cancel()
	holder, err := f.owner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if _, err = holder.Exec(ctx, "SELECT revision FROM app.authorization_anchors WHERE account_id=$1 FOR UPDATE", grantor); err != nil {
		t.Fatal(err)
	}
	done, reached := make(chan error, 1), make(chan *sourceLockTraceTx, 1)
	joined := false
	go func() {
		done <- withTxErr(ctx, f.store.pool, func(ctx context.Context, real pgx.Tx) error {
			tx := &sourceLockTraceTx{Tx: real}
			tx.onLock = func(entry string) {
				if entry == "anchor:"+grantor {
					select {
					case reached <- tx:
					default:
					}
				}
			}
			ctx, plan, err := f.media.mediaSourcePrepareAnchors(withLiveAuthorityAnchors(ctx, caller), tx, ref)
			if err != nil {
				return err
			}
			if err = f.store.checkProof(ctx, tx, proof); err != nil {
				return err
			}
			return f.media.mediaSourceCheckAnchors(ctx, tx, ref, plan)
		})
	}()
	defer func() {
		cancel()
		_ = holder.Rollback(context.Background())
		if !joined {
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Error("source wait did not stop after cancellation")
			}
		}
	}()
	var traced *sourceLockTraceTx
	select {
	case traced = <-reached:
	case err := <-done:
		joined = true
		t.Fatal("source actor wait not reached", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	waiting := false
	until := time.Now().Add(2 * time.Second)
	for !waiting && time.Now().Before(until) {
		if err = holder.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE pg_backend_pid()=ANY(pg_blocking_pids(pid)))").Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if !waiting {
			time.Sleep(5 * time.Millisecond)
		}
	}
	if !waiting || !reflect.DeepEqual(traced.snapshot(), []string{"security", "anchor:" + grantor}) {
		t.Fatal("common or later account lock preceded lower-sorting grantor", waiting, traced.snapshot())
	}
	if err = holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-done:
		joined = true
		if err != nil {
			t.Fatal("restored source transaction after wait", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
