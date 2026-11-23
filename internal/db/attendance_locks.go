package db

import (
	"context"
	"sort"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/jackc/pgx/v5"
)

type liveAuthorityAnchorKey struct{}
type liveAuthorityAnchorPlan struct{ ids []string }

// The carrier requests locks only; it grants no authority and skips no proof.
func withLiveAuthorityAnchors(ctx context.Context, ids ...string) context.Context {
	frozen := append([]string{}, ids...)
	sort.Strings(frozen)
	return context.WithValue(ctx, liveAuthorityAnchorKey{}, liveAuthorityAnchorPlan{ids: frozen})
}

// The shared security guard must already be held before acquiring these anchors.
func liveAuthorityAnchors(ctx context.Context, tx pgx.Tx) error {
	p, ok := ctx.Value(liveAuthorityAnchorKey{}).(liveAuthorityAnchorPlan)
	if !ok {
		return nil
	}
	ids := []string{}
	for _, id := range p.ids {
		if !canonicalID(id) {
			return live.ErrValidation
		}
		if len(ids) == 0 || ids[len(ids)-1] != id {
			ids = append(ids, id)
		}
	}
	return attendanceAnchors(ctx, tx, ids...)
}

func attendanceAnchors(ctx context.Context, tx pgx.Tx, ids ...string) error {
	if len(ids) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT grantor_id FROM app.instructor_assignments WHERE account_id=ANY($1::uuid[])
 UNION SELECT granted_by FROM app.permission_grants WHERE account_id=ANY($1::uuid[])`, ids)
	if err != nil {
		return err
	}
	anchors := append([]string{}, ids...)
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		anchors = append(anchors, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	return lockAnchors(ctx, tx, false, anchors...)
}
