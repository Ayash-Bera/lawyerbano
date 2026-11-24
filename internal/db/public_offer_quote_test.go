package db

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/jackc/pgx/v5"
)

type quoteFixtureRow func(...any) error

func (r quoteFixtureRow) Scan(dest ...any) error { return r(dest...) }

func quoteFixtureValues(values ...any) pgx.Row {
	return quoteFixtureRow(func(dest ...any) error {
		if len(dest) != len(values) {
			return fmt.Errorf("fixture scan count %d/%d", len(dest), len(values))
		}
		for i := range dest {
			reflect.ValueOf(dest[i]).Elem().Set(reflect.ValueOf(values[i]))
		}
		return nil
	})
}

type quoteFixtureRows struct {
	pgx.Rows
	ids []string
	i   int
}

func (r *quoteFixtureRows) Next() bool { r.i++; return r.i <= len(r.ids) }
func (r *quoteFixtureRows) Scan(dest ...any) error {
	return quoteFixtureValues(r.ids[r.i-1]).Scan(dest...)
}
func (r *quoteFixtureRows) Err() error { return nil }
func (r *quoteFixtureRows) Close()     {}

// SQL-shaped controls exercise the real planner and guard entry, without a database.
type quoteFixtureTx struct {
	pgx.Tx
	t        *testing.T
	events   []string
	grantors []string
	onAnchor func()
	onPlan   func()
}

func (tx *quoteFixtureTx) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch {
	case strings.Contains(query, "FROM app.schedule_reservations"):
		tx.events = append(tx.events, "plan")
		if tx.onPlan != nil {
			tx.onPlan()
		}
		return &quoteFixtureRows{}, nil
	case strings.Contains(query, "FROM app.instructor_assignments"):
		if !strings.Contains(query, "LIMIT 4097") {
			tx.t.Fatal("unbounded grantor read")
		}
		return &quoteFixtureRows{ids: slices.Clone(tx.grantors)}, nil
	default:
		tx.t.Fatalf("unexpected query: %s", query)
		return nil, errors.New("unexpected query")
	}
}

func (tx *quoteFixtureTx) QueryRow(ctx context.Context, query string, args ...any) pgx.Row {
	if err := ctx.Err(); err != nil {
		return quoteFixtureRow(func(...any) error { return err })
	}
	switch {
	case strings.Contains(query, "FROM app.security_guard"):
		tx.events = append(tx.events, "security")
		return quoteFixtureValues(true)
	case strings.Contains(query, "FROM app.authorization_anchors"):
		tx.events = append(tx.events, "anchor:"+args[0].(string))
		if tx.onAnchor != nil {
			tx.onAnchor()
		}
		return quoteFixtureValues(uint64(1))
	case strings.Contains(query, "lock_recovery_epoch"):
		tx.events = append(tx.events, "recovery")
		return quoteFixtureValues(int64(1))
	case strings.Contains(query, "FROM app.recovery_barrier"):
		return quoteFixtureValues(false)
	case strings.Contains(query, "FROM app.financial_guard"):
		tx.events = append(tx.events, "finance")
		return quoteFixtureValues(int64(1))
	case strings.Contains(query, "FROM app.payment_events"):
		return quoteFixtureValues(false)
	default:
		tx.t.Fatalf("unexpected query row: %s", query)
		return quoteFixtureRow(func(...any) error { return errors.New("unexpected query row") })
	}
}

func quoteFixtureID(n int) string { return fmt.Sprintf("10000000-0000-4000-8000-%012d", n) }

func TestDefaultQuotePlanUsesOriginalActorsAndGrantors(t *testing.T) {
	_, _, m := publicOfferHistoryFixture()
	m.Work.Authority.AccountID = quoteFixtureID(7)
	m.Owner.AccountID, m.Instructor.AccountID, m.Substitute.AccountID = quoteFixtureID(3), quoteFixtureID(2), quoteFixtureID(4)
	original := publicOfferOriginals{changes: map[string]scheduleMutation{m.Work.OperationID: m}}
	tx := &quoteFixtureTx{t: t, grantors: []string{quoteFixtureID(1)}}
	plan, err := quoteOfferPlanAt(context.Background(), tx, original, []string{quoteFixtureID(9), quoteFixtureID(2)})
	if err != nil {
		t.Fatal(err)
	}
	ids, err := plan.anchors()
	want := []string{quoteFixtureID(1), quoteFixtureID(2), quoteFixtureID(3), quoteFixtureID(4), quoteFixtureID(7), quoteFixtureID(9)}
	if err != nil || !slices.Equal(ids, want) || len(plan.keys) == 0 {
		t.Fatalf("complete sorted original union: %v %v", ids, err)
	}
	for _, tc := range []struct {
		name string
		ids  []string
	}{
		{"invalid grantor", []string{"invalid"}},
		{"overflow", make([]string, quoteOfferAnchorLimit+1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "overflow" {
				for i := range tc.ids {
					tc.ids[i] = quoteFixtureID(i + 1)
				}
			}
			tx.grantors = tc.ids
			if _, err := quoteOfferPlanAt(context.Background(), tx, original, []string{quoteFixtureID(9)}); !errors.Is(err, checkout.ErrUnavailable) {
				t.Fatalf("unsafe union accepted: %v", err)
			}
		})
	}
}

func TestDefaultQuoteGuardOrdersCompleteUnionBeforeCommonLocks(t *testing.T) {
	for _, drift := range []bool{false, true} {
		t.Run(fmt.Sprint("drift=", drift), func(t *testing.T) {
			g, ctx, tx, _ := quoteOfferFixture(t)
			if drift {
				tx.onAnchor = func() { tx.grantors = []string{quoteFixtureID(5)} }
			}
			_, _, err := g.payments.lock(ctx, tx)
			if drift {
				if !errors.Is(err, checkout.ErrUnavailable) || slices.Contains(tx.events, "recovery") || slices.Contains(tx.events, "finance") {
					t.Fatalf("plan drift crossed common guard: %v %v", tx.events, err)
				}
				return
			}
			if err != nil || tx.events[0] != "security" {
				t.Fatal(tx.events, err)
			}
			var got []string
			for _, e := range tx.events {
				if strings.HasPrefix(e, "anchor:") {
					if slices.Contains(got, "recovery") {
						t.Fatal("late account lock")
					}
					got = append(got, strings.TrimPrefix(e, "anchor:"))
				} else if e == "recovery" || e == "finance" {
					got = append(got, e)
				}
			}
			ids, _ := g.plan.anchors()
			if !slices.Equal(got, append(ids, "recovery", "finance")) {
				t.Fatalf("wrong lock order: %v", got)
			}
		})
	}
}
