package db

import (
	"context"
	"fmt"
	"strings"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type AssessmentCatalogue struct {
	pool     *pgxpool.Pool
	verified assessments.Catalogue
}

func NewAssessmentCatalogue(pool *pgxpool.Pool, verified assessments.Catalogue) *AssessmentCatalogue {
	return &AssessmentCatalogue{pool: pool, verified: verified}
}

func (s *AssessmentCatalogue) Offers(ctx context.Context) ([]assessments.Offer, error) {
	if s == nil || s.pool == nil {
		return nil, assessments.ErrUnavailable
	}
	empty, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (bool, error) {
		tables := []string{"assessment_banks", "assessment_offers", "assessment_choices", "assessment_publications", "assessment_attempts", "assessment_orders", "assessment_order_items", "assessment_certificates", "assessment_revocations", "financial_operations"}
		names, reads := make([]string, 0, len(tables)), make([]string, 0, len(tables))
		for _, table := range tables {
			names = append(names, "app."+table)
			reads = append(reads, "SELECT 1 FROM app."+table)
		}
		// Keep policy DDL from changing visibility between the policy check and read.
		if _, err := tx.Exec(ctx, "LOCK TABLE "+strings.Join(names, ",")+" IN ACCESS SHARE MODE"); err != nil {
			return false, err
		}
		var visible bool
		if err := tx.QueryRow(ctx, `SELECT count(*)=cardinality($1::text[]) AND coalesce(bool_and(
 c.relkind='r' AND c.relrowsecurity AND row_security_active(c.oid)
 AND pg_has_role(current_user,'lawyerbano_runtime','USAGE')
 AND (SELECT count(*)=1 AND coalesce(bool_and(p.polpermissive AND p.polcmd='*'
  AND p.polroles=ARRAY['lawyerbano_runtime'::regrole::oid]
  AND pg_get_expr(p.polqual,p.polrelid)='true'),false)
  FROM pg_policy p WHERE p.polrelid=c.oid)),false)
 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
 WHERE n.nspname='app' AND c.relname=ANY($1::text[])`, tables).Scan(&visible); err != nil {
			return false, err
		}
		if !visible {
			return false, assessments.ErrUnavailable
		}
		// Retained financial intent prevents treating a missing catalogue as pristine.
		var empty bool
		err := tx.QueryRow(ctx, "SELECT NOT EXISTS("+strings.Join(reads, " UNION ALL ")+")").Scan(&empty)
		return empty, err
	})
	if err != nil {
		return nil, fmt.Errorf("read assessment catalogue state: %w", err)
	}
	if empty {
		return []assessments.Offer{}, nil
	}
	if s.verified == nil {
		return nil, assessments.ErrUnavailable
	}
	return s.verified.Offers(ctx)
}
