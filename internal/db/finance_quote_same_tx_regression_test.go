package db

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestFinanceQuoteSameTX71PureOptIn(t *testing.T) {
	owner := "postgres://owner:local@127.0.0.1:55471/lawyerbano_test?sslmode=disable"
	runtime := strings.Replace(owner, "owner:", "runtime:", 1)
	for _, tc := range []struct {
		name, enabled, owner, runtime string
		accepted, rejected            bool
	}{
		{"parked", "", "", "", false, false},
		{"explicit", "1", owner, runtime, true, false},
		{"typo", "true", owner, runtime, false, true},
		{"missing_owner", "1", "", runtime, false, true},
		{"missing_runtime", "1", owner, "", false, true},
		{"same_role", "1", owner, owner, false, true},
		{"different_server", "1", owner, strings.Replace(runtime, "55471", "55472", 1), false, true},
		{"remote", "1", owner, strings.Replace(runtime, "127.0.0.1", "remote.invalid", 1), false, true},
		{"routing_override", "1", owner, runtime + "&host=remote.invalid", false, true},
		{"wrong_database", "1", strings.Replace(owner, "lawyerbano_test", "production", 1), runtime, false, true},
		{"fragment", "1", owner, runtime + "#hidden", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := quoteSameTX71Inputs(tc.enabled, tc.owner, tc.runtime)
			if got != tc.accepted || (err != nil) != tc.rejected {
				t.Fatalf("gate accepted=%v rejected=%v", got, err != nil)
			}
		})
	}
}

func TestFinanceQuoteSameTX71PureUnionAndDeadline(t *testing.T) {
	t.Run("union_bound_and_detachment", func(t *testing.T) {
		g, ctx, tx, _ := quoteOfferFixture(t)
		g.plan.actors = []string{quoteSameTX71ID(20), quoteSameTX71ID(30)}
		g.plan.grantors = []string{quoteSameTX71ID(10), quoteSameTX71ID(20)}
		got, err := g.plan.anchors()
		want := []string{quoteSameTX71ID(10), quoteSameTX71ID(20), quoteSameTX71ID(30)}
		if err != nil || !slices.Equal(got, want) {
			t.Fatal("incomplete sorted union", got, err)
		}
		got[0] = quoteSameTX71ID(99)
		if g.plan.grantors[0] != quoteSameTX71ID(10) || g.plan.actors[0] != quoteSameTX71ID(20) {
			t.Fatal("union aliases retained plan")
		}
		g.plan.actors = make([]string, quoteOfferAnchorLimit)
		for i := range g.plan.actors {
			g.plan.actors[i] = quoteSameTX71ID(i + 1)
		}
		g.plan.grantors = []string{quoteSameTX71ID(quoteOfferAnchorLimit + 1)}
		if _, err := g.plan.anchors(); !errors.Is(err, checkout.ErrUnavailable) {
			t.Fatal("combined bound accepted", err)
		}
		if err := lockDefaultQuoteOffer(ctx, tx, &PaymentStore{}); !errors.Is(err, checkout.ErrUnavailable) {
			t.Fatal("foreign store accepted", err)
		}
	})
	t.Run("extended_context_refused", func(t *testing.T) {
		g, _, tx, _ := quoteOfferFixture(t)
		ctx, cancel := context.WithDeadline(context.Background(), g.deadline.Add(time.Minute))
		defer cancel()
		_, err := g.use(g.context(ctx), tx, g.original, func(context.Context, pgx.Tx, checkout.QuoteSnapshot) error {
			t.Fatal("extended deadline used")
			return nil
		})
		if !errors.Is(err, checkout.ErrUnavailable) {
			t.Fatal("deadline extension accepted", err)
		}
	})
	t.Run("expiry_crossed_inside_callback", func(t *testing.T) {
		g, ctx, tx, _ := quoteOfferFixture(t)
		original := g.original.Quote.ExpiresAt
		_, err := g.use(ctx, tx, g.original, func(context.Context, pgx.Tx, checkout.QuoteSnapshot) error {
			g.original.Quote.ExpiresAt = time.Now().Add(-time.Second)
			return nil
		})
		if !errors.Is(err, checkout.ErrUnavailable) || original.IsZero() {
			t.Fatal("expired callback result accepted", err)
		}
	})
}

func TestFinanceQuoteSameTX71PureCleanup(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	joined := make(chan struct{})
	released := make(chan struct{})
	r := &quoteSameTX71Run{cancel: cancel, joined: joined}
	go func() {
		<-ctx.Done()
		<-released
		close(joined)
	}()
	want := errors.New("cleanup connection failed")
	err := r.stop(func(cleanup context.Context) error {
		defer close(released)
		select {
		case <-joined:
			t.Error("worker joined before blocker release")
		default:
		}
		deadline, ok := cleanup.Deadline()
		if ctx.Err() == nil || cleanup.Err() != nil || !ok || time.Until(deadline) <= 0 || time.Until(deadline) > 2*time.Second {
			t.Error("cleanup lost its independent finite deadline")
		}
		return want
	})
	if !errors.Is(err, want) {
		t.Fatal("cleanup error was discarded", err)
	}
	select {
	case <-joined:
	default:
		t.Fatal("cleanup returned before worker settlement")
	}
	if err := quoteSameTX71CleanupCall(func(context.Context) error { return pgx.ErrTxClosed }); err != nil {
		t.Fatal("completed transaction cleanup failed", err)
	}
}

func TestFinanceQuoteSameTX71SQL(t *testing.T) {
	quoteSameTX71Gate(t)
	run := func(name string, fn func(*testing.T)) {
		if !t.Run(name, fn) {
			t.Fatal("SQL case failed; stop before another fixture reset")
		}
	}
	run("sorted_union_before_common_locks", quoteSameTX71SortedUnion)
	for _, name := range []string{"plan_actor", "plan_resource", "default_offer", "terms", "grantor"} {
		run("drift_after_wait/"+name, func(t *testing.T) { quoteSameTX71Drift(t, name) })
	}
	run("original_expiry_retained", quoteSameTX71Retained)
	run("original_expiry_crossed", quoteSameTX71Expired)
	run("deadline_during_wait", quoteSameTX71Deadline)
	run("frozen_replay", quoteSameTX71Replay)
}

func quoteSameTX71Probe(t *testing.T, ctx context.Context, probe pgx.Tx, query string, blocked bool, args ...any) {
	t.Helper()
	savepoint, err := probe.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, err = savepoint.Exec(ctx, query, args...)
	rollback := quoteSameTX71CleanupCall(savepoint.Rollback)
	if rollback != nil {
		t.Fatal(rollback)
	}
	var pgerr *pgconn.PgError
	if blocked {
		if !errors.As(err, &pgerr) || pgerr.Code != "55P03" {
			t.Fatalf("earlier anchor not held: %v", err)
		}
	} else if err != nil {
		t.Fatalf("later lock taken before union: %v", err)
	}
}

func quoteSameTX71SortedUnion(t *testing.T) {
	f := quoteSameTX71New(t)
	ctx, cancel := context.WithTimeout(f.ctx, 30*time.Second)
	defer cancel()
	g, _ := f.offer(t, ctx)
	wantActors := f.expectedActors()
	wantGrantors := []string{f.grantor, f.assignmentGrantor, f.session.Account.ID}
	slices.Sort(wantGrantors)
	if !slices.Equal(g.plan.actors, wantActors) || !slices.Equal(g.plan.grantors, wantGrantors) {
		t.Fatalf("wrong caller/schedule/direct-grantor plan: %+v", g.plan)
	}
	ids, err := g.plan.anchors()
	if err != nil || slices.Contains(ids, f.indirect) || len(g.plan.keys) == 0 {
		t.Fatal("invalid direct union", ids, err)
	}
	probe := f.transaction(t)
	for i, id := range ids {
		r := quoteSameTX71Start(t, ctx, f, time.Time{})
		blocker, err := f.owner.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { r.cleanup(t, blocker) })
		if err := lockAnchors(ctx, blocker, true, id); err != nil {
			t.Fatal(err)
		}
		close(r.resume)
		pid := quoteSameTX71PID(t, r)
		quoteSameTX71Wait(t, ctx, f.owner, pid, f.owner.PgConn().PID())
		quoteSameTX71Probe(t, ctx, probe, "SELECT singleton FROM app.security_guard WHERE singleton FOR UPDATE NOWAIT", true)
		for j, other := range ids {
			if j == i {
				continue
			}
			quoteSameTX71Probe(t, ctx, probe, "SELECT revision FROM app.authorization_anchors WHERE account_id=$1 FOR UPDATE NOWAIT", j < i, other)
		}
		quoteSameTX71Probe(t, ctx, probe, "SELECT revision FROM app.authorization_anchors WHERE account_id=$1 FOR UPDATE NOWAIT", false, f.indirect)
		for _, table := range []string{"recovery_barrier", "financial_guard", "live_guard"} {
			quoteSameTX71Probe(t, ctx, probe, "SELECT singleton FROM app."+table+" WHERE singleton FOR UPDATE NOWAIT", false)
		}
		quoteSameTX71Probe(t, ctx, probe, "SELECT id FROM app.batches WHERE id=$1 FOR UPDATE NOWAIT", false, f.batch)
		quoteSameTX71Probe(t, ctx, probe, "SELECT id FROM app.courses WHERE id=$1 FOR UPDATE NOWAIT", false, f.course)
		for _, key := range g.plan.keys {
			savepoint, err := probe.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var free bool
			err = savepoint.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock(hashtextextended($1,724021))", key).Scan(&free)
			rollback := quoteSameTX71CleanupCall(savepoint.Rollback)
			if err != nil || rollback != nil || !free {
				t.Fatalf("resource %s taken before union: %v %v", key, err, rollback)
			}
		}
		if err := blocker.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		out := quoteSameTX71Result(t, r)
		if out.err != nil || out.quote.ID != r.gate.original.Quote.ID {
			t.Fatalf("released union refused quote: %v", out.err)
		}
	}
}

func quoteSameTX71Drift(t *testing.T, change string) {
	f := quoteSameTX71New(t)
	var mutation scheduleMutation
	planDrift := change == "plan_actor" || change == "plan_resource"
	if planDrift {
		mutation = f.driftMutation(t, change == "plan_resource")
	}
	ctx, cancel := context.WithTimeout(f.ctx, 15*time.Second)
	defer cancel()
	r := quoteSameTX71Start(t, ctx, f, time.Time{})
	blocker, err := f.owner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer r.cleanup(t, blocker)
	var lock string
	switch change {
	case "plan_actor", "plan_resource", "grantor":
		lock = "SELECT revision FROM app.authorization_anchors WHERE account_id=$1 FOR UPDATE"
	case "default_offer":
		lock = "SELECT revision FROM app.live_guard WHERE singleton FOR UPDATE"
	case "terms":
		lock = "SELECT revision FROM app.financial_guard WHERE singleton FOR UPDATE"
	}
	args := []any{}
	if planDrift || change == "grantor" {
		args = append(args, f.grantor)
	}
	if _, err := blocker.Exec(ctx, lock, args...); err != nil {
		t.Fatal(err)
	}
	close(r.resume)
	quoteSameTX71Wait(t, ctx, f.owner, quoteSameTX71PID(t, r), f.owner.PgConn().PID())
	switch change {
	case "plan_actor", "plan_resource":
		err = f.reserveDrift(ctx, blocker, mutation)
	case "grantor":
		_, err = blocker.Exec(ctx, "UPDATE app.permission_grants SET granted_by=$2 WHERE account_id=$1", f.caller, f.replacement)
	case "default_offer":
		_, err = blocker.Exec(ctx, "UPDATE app.batches SET has_held_classes=true WHERE id=$1", f.batch)
	case "terms":
		_, err = blocker.Exec(ctx, "UPDATE app.courses SET title='Changed during quote wait' WHERE id=$1", f.course)
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := blocker.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	out := quoteSameTX71Result(t, r)
	if !errors.Is(out.err, checkout.ErrUnavailable) {
		t.Fatalf("%s drift did not refuse: %v", change, out.err)
	}
	if planDrift || change == "grantor" {
		if len(r.plans) != 2 {
			t.Fatal("expected planning immediately before and after the anchor wait")
		}
		before, after := <-r.plans, <-r.plans
		if before.err != nil || after.err != nil || !r.gate.plan.equal(before.plan) || before.plan.equal(after.plan) {
			t.Fatal("refusal did not follow a valid changed SQL plan", before.err, after.err)
		}
		actorsEqual := slices.Equal(before.plan.actors, after.plan.actors)
		keysEqual := slices.Equal(before.plan.keys, after.plan.keys)
		grantorsEqual := slices.Equal(before.plan.grantors, after.plan.grantors)
		switch change {
		case "plan_actor":
			if actorsEqual || keysEqual || !grantorsEqual || !slices.Contains(after.plan.actors, mutation.Instructor.AccountID) {
				t.Fatal("actor drift was not isolated from grantor drift")
			}
		case "plan_resource":
			if !actorsEqual || keysEqual || !grantorsEqual || !slices.Contains(after.plan.keys, "person:"+f.caller) {
				t.Fatal("resource drift was not isolated from actor and grantor drift")
			}
		case "grantor":
			if !actorsEqual || !keysEqual || grantorsEqual {
				t.Fatal("grantor drift was not isolated")
			}
		}
	}
	quoteSameTX71NoReservation(t, f, r.gate.original.Quote.ID)
}

func quoteSameTX71NoReservation(t *testing.T, f *quoteSameTX71Fixture, id string) {
	t.Helper()
	var rows int
	if err := f.owner.QueryRow(f.ctx, "SELECT (SELECT count(*) FROM app.payment_quotes WHERE id=$1)+(SELECT count(*) FROM app.financial_operations WHERE id=$1)", id).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("refused quote left financial rows: %d %v", rows, err)
	}
	j := f.payments.journal.(*liveTestJournal)
	j.mu.Lock()
	defer j.mu.Unlock()
	if len(j.records) != 0 {
		t.Fatal("refused reservation wrote journal evidence")
	}
}

func quoteSameTX71HoldRecovery(t *testing.T, f *quoteSameTX71Fixture, ctx context.Context, r *quoteSameTX71Run) pgx.Tx {
	t.Helper()
	blocker, err := f.owner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.cleanup(t, blocker) })
	if _, err := blocker.Exec(ctx, "SELECT epoch FROM app.recovery_barrier WHERE singleton FOR UPDATE"); err != nil {
		t.Fatal(err)
	}
	close(r.resume)
	quoteSameTX71Wait(t, ctx, f.owner, quoteSameTX71PID(t, r), f.owner.PgConn().PID())
	return blocker
}

func quoteSameTX71Retained(t *testing.T) {
	f := quoteSameTX71New(t)
	ctx, cancel := context.WithTimeout(f.ctx, 15*time.Second)
	defer cancel()
	r := quoteSameTX71Start(t, ctx, f, time.Time{})
	blocker := quoteSameTX71HoldRecovery(t, f, ctx, r)
	before := r.gate.original.Quote
	deadline, _ := ctx.Deadline()
	if err := blocker.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	out := quoteSameTX71Result(t, r)
	if out.err != nil || !out.quote.IssuedAt.Equal(before.IssuedAt) || !out.quote.ExpiresAt.Equal(before.ExpiresAt) || !r.gate.deadline.Equal(deadline) {
		t.Fatalf("original quote lifetime changed: %v", out.err)
	}
	var issued, expires time.Time
	if err := f.owner.QueryRow(f.ctx, "SELECT issued_at,expires_at FROM app.payment_quotes WHERE id=$1", out.quote.ID).Scan(&issued, &expires); err != nil || !issued.Equal(before.IssuedAt) || !expires.Equal(before.ExpiresAt) {
		t.Fatalf("stored lifetime changed: %v", err)
	}
}

func quoteSameTX71Expired(t *testing.T) {
	f := quoteSameTX71New(t)
	ctx, cancel := context.WithTimeout(f.ctx, 15*time.Second)
	defer cancel()
	// Shorten only the prepared contract so the real SQL wait can cross its expiry.
	expires := time.Now().UTC().Add(2 * time.Second).Truncate(time.Microsecond)
	r := quoteSameTX71Start(t, ctx, f, expires)
	blocker := quoteSameTX71HoldRecovery(t, f, ctx, r)
	if !time.Now().Before(expires) {
		t.Fatal("expiry was not reached during the observed wait")
	}
	timer := time.NewTimer(time.Until(expires) + 10*time.Millisecond)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := blocker.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	out := quoteSameTX71Result(t, r)
	if !errors.Is(out.err, checkout.ErrUnavailable) || !r.gate.original.Quote.ExpiresAt.Equal(expires) {
		t.Fatalf("expired original refreshed: %v", out.err)
	}
	quoteSameTX71NoReservation(t, f, r.gate.original.Quote.ID)
}

func quoteSameTX71Deadline(t *testing.T) {
	f := quoteSameTX71New(t)
	ctx, cancel := context.WithTimeout(f.ctx, 2*time.Second)
	defer cancel()
	r := quoteSameTX71Start(t, ctx, f, time.Time{})
	blocker := quoteSameTX71HoldRecovery(t, f, ctx, r)
	deadline, _ := ctx.Deadline()
	out := quoteSameTX71Result(t, r)
	if !errors.Is(out.err, context.DeadlineExceeded) || !r.gate.deadline.Equal(deadline) || f.ctx.Err() != nil {
		t.Fatalf("deadline lost after SQL wait: %v", out.err)
	}
	if err := quoteSameTX71CleanupCall(blocker.Rollback); err != nil {
		t.Fatal(err)
	}
	quoteSameTX71NoReservation(t, f, r.gate.original.Quote.ID)
}

func quoteSameTX71Replay(t *testing.T) {
	f := quoteSameTX71New(t)
	ctx, cancel := context.WithTimeout(f.ctx, 15*time.Second)
	defer cancel()
	r := quoteSameTX71Start(t, ctx, f, time.Time{})
	close(r.resume)
	out := quoteSameTX71Result(t, r)
	if out.err != nil {
		t.Fatal(out.err)
	}
	var body, hash []byte
	var revision int64
	if err := f.owner.QueryRow(ctx, "SELECT snapshot,snapshot_hash,(SELECT revision FROM app.financial_guard WHERE singleton) FROM app.payment_quotes WHERE id=$1", out.quote.ID).Scan(&body, &hash, &revision); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(ctx, "UPDATE app.batches SET has_held_classes=true WHERE id=$1", f.batch); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(ctx, "UPDATE app.permission_grants SET granted_by=$2 WHERE account_id=$1", f.caller, f.replacement); err != nil {
		t.Fatal(err)
	}
	// A replay must bypass fresh planning even while a former direct grantor is locked.
	blocker, err := f.owner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer r.cleanup(t, blocker)
	if err := lockAnchors(ctx, blocker, true, f.grantor); err != nil {
		t.Fatal(err)
	}
	got, err := f.repo.CreateQuote(ctx, f.student, out.quote.ID, f.request)
	if err != nil {
		t.Fatal("frozen replay depended on current offer", err)
	}
	got.ServerNow, out.quote.ServerNow = time.Time{}, time.Time{}
	if !sameRecoveryHistory(got, out.quote) {
		t.Fatal("replay changed frozen quote")
	}
	var after, afterHash []byte
	var afterRevision int64
	if err := blocker.QueryRow(ctx, "SELECT snapshot,snapshot_hash,(SELECT revision FROM app.financial_guard WHERE singleton) FROM app.payment_quotes WHERE id=$1", got.ID).Scan(&after, &afterHash, &afterRevision); err != nil || !slices.Equal(body, after) || !slices.Equal(hash, afterHash) || revision != afterRevision {
		t.Fatalf("replay mutated persisted contract: %v", err)
	}
}
