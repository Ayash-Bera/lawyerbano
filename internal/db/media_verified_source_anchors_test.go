package db

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/media"
	"github.com/jackc/pgx/v5"
)

func sourceAnchorID(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

func TestMediaVerifiedSourceAnchorUnion(t *testing.T) {
	caller := []string{sourceAnchorID(8), sourceAnchorID(6)}
	source := []string{sourceAnchorID(4), sourceAnchorID(2), sourceAnchorID(8)}
	grantors := []string{sourceAnchorID(1), sourceAnchorID(3)}
	want := []string{sourceAnchorID(1), sourceAnchorID(2), sourceAnchorID(3), sourceAnchorID(4), sourceAnchorID(6), sourceAnchorID(8)}
	got, err := mediaSourceAnchorIDs(caller, source, grantors)
	if err != nil || !reflect.DeepEqual(got, want) || caller[0] != sourceAnchorID(8) {
		t.Fatal("complete sorted union or input preservation", got, err)
	}
	got[0] = sourceAnchorID(9)
	if grantors[0] != sourceAnchorID(1) {
		t.Fatal("union aliases input")
	}
	for _, bad := range []string{"", "bad", "00000000-0000-0000-0000-000000000000", "00000000-0000-4000-8000-00000000000A"} {
		if got, err := mediaSourceAnchorIDs(caller, []string{bad}); err == nil || got != nil {
			t.Fatal("invalid anchor accepted", bad, got, err)
		}
	}
	ids := make([]string, 500)
	for i := range ids {
		ids[i] = sourceAnchorID(i + 1)
	}
	if got, err := mediaSourceAnchorIDs(ids, ids); err != nil || len(got) != 500 {
		t.Fatal("exact boundary refused", err)
	}
	if got, err := mediaSourceAnchorIDs(ids, []string{sourceAnchorID(501)}); err == nil || got != nil {
		t.Fatal("union truncated instead of refusing", got, err)
	}
}

type sourceGrantorFixtureRows struct {
	pgx.Rows
	ids     []string
	index   int
	err     error
	closed  bool
	onClose func()
}

func (r *sourceGrantorFixtureRows) Next() bool { return r.index < len(r.ids) }
func (r *sourceGrantorFixtureRows) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*dest[0].(*string) = r.ids[r.index]
	r.index++
	return nil
}
func (r *sourceGrantorFixtureRows) Err() error { return r.err }
func (r *sourceGrantorFixtureRows) Close() {
	if !r.closed {
		r.closed = true
		if r.onClose != nil {
			r.onClose()
		}
	}
}

type sourceGrantorFixtureTx struct {
	pgx.Tx
	rows  *sourceGrantorFixtureRows
	query string
	base  []string
}

func (tx *sourceGrantorFixtureTx) Query(_ context.Context, query string, args ...any) (pgx.Rows, error) {
	tx.query = query
	tx.base = append([]string{}, args[0].([]string)...)
	return tx.rows, nil
}

func TestMediaVerifiedSourceGrantorSelection(t *testing.T) {
	base := []string{sourceAnchorID(5), sourceAnchorID(9)}
	rows := &sourceGrantorFixtureRows{ids: []string{sourceAnchorID(1), sourceAnchorID(5)}}
	tx := &sourceGrantorFixtureTx{rows: rows}
	got, err := mediaSourceGrantorsAt(context.Background(), tx, base)
	if err != nil || !reflect.DeepEqual(got, []string{sourceAnchorID(1), sourceAnchorID(5), sourceAnchorID(9)}) ||
		!reflect.DeepEqual(tx.base, base) || !rows.closed || !strings.Contains(tx.query, "UNION SELECT granted_by") ||
		!strings.Contains(tx.query, "LIMIT 501") || strings.Contains(tx.query, "FOR ") {
		t.Fatal("bounded direct selection", got, err, tx.query)
	}
	for _, mode := range []string{"scan", "malformed", "overflow", "final cancellation"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			rows := &sourceGrantorFixtureRows{ids: []string{sourceAnchorID(1)}}
			sentinel := errors.New("query refused")
			switch mode {
			case "scan":
				rows.err = sentinel
			case "malformed":
				rows.ids[0] = "bad"
			case "overflow":
				for i := 2; i <= 501; i++ {
					rows.ids = append(rows.ids, sourceAnchorID(i))
				}
			case "final cancellation":
				rows.onClose = cancel
			}
			got, err := mediaSourceGrantorsAt(ctx, &sourceGrantorFixtureTx{rows: rows}, base)
			if err == nil || got != nil || !rows.closed || mode == "scan" && !errors.Is(err, sentinel) || mode == "final cancellation" && !errors.Is(err, context.Canceled) {
				t.Fatal("failure returned usable anchors", got, err)
			}
		})
	}
}

func TestMediaVerifiedSourceAnchorDrift(t *testing.T) {
	original := func() mediaSourceAnchorPlan {
		return mediaSourceAnchorPlan{caller: []string{sourceAnchorID(8)}, base: []string{sourceAnchorID(2), sourceAnchorID(8)}, all: []string{sourceAnchorID(1), sourceAnchorID(2), sourceAnchorID(8)}, original: []byte("original chain, event, schedule, reservation keys")}
	}
	for _, field := range []string{"caller", "source", "grantor", "plan"} {
		t.Run(field, func(t *testing.T) {
			a, b := original(), original()
			switch field {
			case "caller":
				b.caller[0] = sourceAnchorID(7)
			case "source":
				b.base[0] = sourceAnchorID(3)
			case "grantor":
				b.all[0] = sourceAnchorID(4)
			case "plan":
				b.original[0] = 'x'
			}
			if mediaSourceSameAnchors(a, b) {
				t.Fatal("drift accepted")
			}
			if !mediaSourceSameAnchors(a, original()) {
				t.Fatal("restored exact plan refused")
			}
		})
	}
}

func TestMediaVerifiedSourceAnchorGuardFailure(t *testing.T) {
	sentinel := errors.New("security guard refused")
	s := &MediaStore{live: &LiveStore{accounts: &IdentityStore{}}}
	ctx, plan, err := s.mediaSourcePrepareAnchors(context.Background(), sourceGuardFailureTx{err: sentinel}, media.SourceVerificationReference{})
	if ctx != nil || !reflect.DeepEqual(plan, mediaSourceAnchorPlan{}) || !errors.Is(err, sentinel) {
		t.Fatal("guard error reached planning", ctx, plan, err)
	}
}

type sourceGuardFailureTx struct {
	pgx.Tx
	err error
}
type sourceGuardFailureRow struct{ err error }

func (r sourceGuardFailureRow) Scan(...any) error { return r.err }
func (tx sourceGuardFailureTx) QueryRow(_ context.Context, query string, _ ...any) pgx.Row {
	if query != "SELECT singleton FROM app.security_guard WHERE singleton FOR UPDATE" {
		panic("planning preceded the security guard")
	}
	return sourceGuardFailureRow{tx.err}
}
