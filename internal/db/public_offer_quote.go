package db

import (
	"context"
	"slices"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/jackc/pgx/v5"
)

const quoteOfferAnchorLimit = 4096
const quoteOfferResourceLimit = 8192

type quoteOfferLockPlan struct {
	actors, grantors, keys []string
}

func quoteOfferIDs(ids []string) ([]string, error) {
	if len(ids) == 0 || len(ids) > quoteOfferAnchorLimit {
		return nil, checkout.ErrUnavailable
	}
	out := slices.Clone(ids)
	slices.Sort(out)
	out = slices.Compact(out)
	if len(out) == 0 || len(out) > quoteOfferAnchorLimit {
		return nil, checkout.ErrUnavailable
	}
	for _, id := range out {
		if !canonicalID(id) {
			return nil, checkout.ErrUnavailable
		}
	}
	return out, nil
}

func (p quoteOfferLockPlan) anchors() ([]string, error) {
	return quoteOfferIDs(append(slices.Clone(p.actors), p.grantors...))
}

func (p quoteOfferLockPlan) equal(other quoteOfferLockPlan) bool {
	return slices.Equal(p.actors, other.actors) && slices.Equal(p.grantors, other.grantors) && slices.Equal(p.keys, other.keys)
}

// Planning reads request locks only. The complete original proof is checked after locking.
func quoteOfferPlanAt(ctx context.Context, tx pgx.Tx, originals publicOfferOriginals, callers []string) (quoteOfferLockPlan, error) {
	out := quoteOfferLockPlan{actors: slices.Clone(callers)}
	if len(originals.changes) == 0 || len(originals.changes) > 500 {
		return out, checkout.ErrUnavailable
	}
	ids := make([]string, 0, len(originals.changes))
	for id := range originals.changes {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		actors, keys, err := scheduleLockPlan(ctx, tx, originals.changes[id])
		if err != nil {
			return out, err
		}
		for _, actor := range actors {
			if actor != "" {
				out.actors = append(out.actors, actor)
			}
		}
		out.keys = append(out.keys, keys...)
		if len(out.actors) > quoteOfferAnchorLimit || len(out.keys) > quoteOfferResourceLimit {
			return out, checkout.ErrUnavailable
		}
	}
	var err error
	out.actors, err = quoteOfferIDs(out.actors)
	if err != nil {
		return out, err
	}
	slices.Sort(out.keys)
	out.keys = slices.Compact(out.keys)
	rows, err := tx.Query(ctx, `SELECT grantor_id FROM app.instructor_assignments WHERE account_id=ANY($1::uuid[])
 UNION SELECT granted_by FROM app.permission_grants WHERE account_id=ANY($1::uuid[])
 ORDER BY 1 LIMIT 4097`, out.actors)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return out, err
		}
		if !canonicalID(id) || len(out.grantors) >= quoteOfferAnchorLimit {
			return out, checkout.ErrUnavailable
		}
		out.grantors = append(out.grantors, id)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	slices.Sort(out.grantors)
	out.grantors = slices.Compact(out.grantors)
	_, err = out.anchors()
	return out, err
}
