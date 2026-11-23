package db

import (
	"context"
	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

func (s *CertificateStore) Batches(ctx context.Context, session identity.Session, q certificates.Query) (certificates.BatchPage, error) {
	var out certificates.BatchPage
	if err := q.Validate(); err != nil {
		return out, err
	}
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return out, err
	}
	return withCertificateTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (certificates.BatchPage, error) {
		out.Items = []certificates.BatchSummary{}
		if err := s.lockProof(ctx, tx, p, session.Account.ID); err != nil {
			return out, err
		}
		if _, err := s.actor(ctx, tx, session, false); err != nil {
			return out, err
		}
		account, err := currentAccount(ctx, tx, session.Account.ID)
		if err != nil {
			return out, err
		}
		if account.Role != "super_admin" && account.Role != "admin" && account.Role != "instructor" {
			return out, identity.ErrForbidden
		}
		rows, err := tx.Query(ctx, "SELECT b.id,b.title,c.title,b.course_id FROM app.batches b JOIN app.courses c ON c.id=b.course_id WHERE ($1='' OR b.id>nullif($1,'')::uuid) ORDER BY b.id LIMIT 101", q.After)
		if err != nil {
			return out, err
		}
		type candidate struct {
			v      certificates.BatchSummary
			course string
		}
		var values []candidate
		for rows.Next() {
			var c candidate
			if err = rows.Scan(&c.v.ID, &c.v.Title, &c.v.Course, &c.course); err != nil {
				rows.Close()
				return out, err
			}
			values = append(values, c)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return out, err
		}
		for n, c := range values {
			if n >= 100 {
				out.NextCursor = values[n-1].v.ID
				break
			}
			if account.Role == "instructor" {
				if err = discussionAssignment(ctx, tx, account.ID, c.course, c.v.ID); err != nil {
					if err == identity.ErrForbidden {
						continue
					}
					return out, err
				}
			}
			out.Items = append(out.Items, c.v)
			if len(out.Items) == q.Limit {
				if n+1 < len(values) {
					out.NextCursor = c.v.ID
				}
				break
			}
		}
		if err = s.checkProof(ctx, tx, p); err != nil {
			return out, err
		}
		_, err = s.actor(ctx, tx, session, false)
		if err != nil {
			return out, err
		}
		ids := make([]string, 0, len(out.Items))
		if account.Role == "instructor" {
			for _, batch := range out.Items {
				if err = s.certificateStaffAt(ctx, tx, session, batch.ID); err != nil {
					return out, err
				}
				ids = append(ids, batch.ID)
			}
		}
		return out, certificateStaffClockAt(ctx, tx, session, ids)
	})
}
