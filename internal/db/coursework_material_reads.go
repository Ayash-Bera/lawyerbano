package db

import (
	"context"
	"errors"
	"github.com/Ayash-Bera/lawyerbano/internal/authorization"
	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

func (s *CourseworkStore) Materials(ctx context.Context, session identity.Session, batch, cursor string, limit int) (coursework.MaterialPage, error) {
	out := coursework.MaterialPage{Materials: []coursework.Material{}}
	if !canonicalID(batch) || (cursor != "" && !canonicalID(cursor)) || limit < 1 || limit > 100 {
		return out, coursework.ErrValidation
	}
	p, err := s.securityProof(ctx)
	if err != nil {
		return out, err
	}
	lp, le := s.learning.learningProof(ctx)
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (coursework.MaterialPage, error) {
		student, err := s.readAt(ctx, tx, session, batch, p, lp, le)
		if err != nil {
			return out, err
		}
		rows, err := tx.Query(ctx, `SELECT m.id FROM app.coursework_materials m JOIN app.coursework_material_revisions r ON r.material_id=m.id AND r.revision=m.revision WHERE m.batch_id=$1 AND NOT r.removed AND ($2='' OR m.id>nullif($2,'')::uuid) AND (NOT $3 OR r.published) ORDER BY m.id LIMIT $4`, batch, cursor, student, limit+1)
		if err != nil {
			return out, err
		}
		ids := []string{}
		for rows.Next() {
			var id string
			if err = rows.Scan(&id); err != nil {
				rows.Close()
				return out, err
			}
			ids = append(ids, id)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return out, err
		}
		if len(ids) > limit {
			ids = ids[:limit]
			out.NextCursor = &ids[len(ids)-1]
		}
		for _, id := range ids {
			m, err := readMaterial(ctx, tx, id, false)
			if err != nil {
				return out, err
			}
			out.Materials = append(out.Materials, m)
		}
		return out, nil
	})
}
func (s *CourseworkStore) readAt(ctx context.Context, tx pgx.Tx, session identity.Session, batch string, p securityHistory, lp learningProof, learningErr error) (bool, error) {
	if err := s.securityAt(ctx, tx, p); err != nil {
		return false, err
	}
	actor, err := s.accounts.currentActor(ctx, tx, session, false)
	if err != nil {
		return false, err
	}
	if actor.Role == "student" {
		if learningErr != nil {
			return true, learningErr
		}
		_, err = s.learning.learningAt(ctx, tx, session, batch, true, lp)
		return true, err
	}
	_, err = s.staffAt(ctx, tx, session, batch, authorization.ViewLearningState, p)
	return false, err
}
func (s *CourseworkStore) Batches(ctx context.Context, session identity.Session, cursor string, limit int) (coursework.BatchPage, error) {
	out := coursework.BatchPage{Batches: []coursework.Batch{}}
	if (cursor != "" && !canonicalID(cursor)) || limit < 1 || limit > 100 {
		return out, coursework.ErrValidation
	}
	p, err := s.securityProof(ctx)
	if err != nil {
		return out, err
	}
	lp, le := s.learning.learningProof(ctx)
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (coursework.BatchPage, error) {
		if err := s.securityAt(ctx, tx, p); err != nil {
			return out, err
		}
		actor, _, err := s.learning.browserActor(ctx, tx, session)
		if err != nil {
			return out, err
		}
		student := actor.Role == "student"
		if student {
			if le != nil {
				return out, le
			}
			epoch, revision, err := s.learning.payments.lock(ctx, tx)
			if err != nil {
				return out, err
			}
			if epoch != lp.Finance.Epoch || revision != lp.Finance.Revision {
				return out, identity.ErrRecoveryUnavailable
			}
			if err = learningFinanceCurrent(ctx, tx, lp.Finance); err != nil {
				return out, err
			}
		}
		rows, err := tx.Query(ctx, `SELECT b.id,b.course_id,b.title,c.title,CASE WHEN e.state='active' AND e.access_expires_at<=clock_timestamp() THEN 'expired' ELSE coalesce(e.state,'assigned') END FROM app.batches b JOIN app.courses c ON c.id=b.course_id LEFT JOIN app.purchase_enrollments e ON e.batch_id=b.id AND e.student_id=$1 WHERE ($2='' OR b.id>nullif($2,'')::uuid) AND (($3 AND e.student_id IS NOT NULL) OR (NOT $3 AND ($4 IN ('admin','super_admin') OR EXISTS(SELECT 1 FROM app.instructor_assignments a WHERE a.account_id=$1 AND a.batch_id=b.id AND a.revoked_at IS NULL AND a.starts_at<=clock_timestamp() AND (a.expires_at IS NULL OR a.expires_at>clock_timestamp()))))) ORDER BY b.id LIMIT $5`, actor.ID, cursor, student, actor.Role, limit+1)
		if err != nil {
			return out, err
		}
		candidates := []coursework.Batch{}
		for rows.Next() {
			var b coursework.Batch
			if err = rows.Scan(&b.ID, &b.CourseID, &b.Title, &b.CourseTitle, &b.AccessState); err != nil {
				rows.Close()
				return out, err
			}
			candidates = append(candidates, b)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return out, err
		}
		if len(candidates) > limit {
			candidates = candidates[:limit]
			out.NextCursor = &candidates[len(candidates)-1].ID
		}
		for _, b := range candidates {
			if student {
				_, err = s.learning.learningAt(ctx, tx, session, b.ID, true, lp)
				if errors.Is(err, identity.ErrForbidden) {
					if b.AccessState == "active" {
						b.AccessState = "unavailable"
					}
				} else if err != nil {
					return out, err
				}
			} else {
				if _, err = s.staffAt(ctx, tx, session, b.ID, authorization.ViewLearningState, p); errors.Is(err, identity.ErrForbidden) {
					continue
				} else if err != nil {
					return out, err
				}
				_, err = s.staffAt(ctx, tx, session, b.ID, authorization.UploadMaterial, p)
				b.CanUpload = err == nil
				if err != nil && !errors.Is(err, identity.ErrForbidden) {
					return out, err
				}
				b.AccessState = "assigned"
			}
			out.Batches = append(out.Batches, b)
		}
		return out, nil
	})
}
