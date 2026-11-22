package db

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/authorization"
	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

func readAssignment(ctx context.Context, tx pgx.Tx, id string, write bool) (coursework.Assignment, error) {
	suffix := " FOR SHARE OF a"
	if write {
		suffix = " FOR UPDATE OF a"
	}
	var a coursework.Assignment
	err := tx.QueryRow(ctx, `SELECT a.id,a.course_id,a.batch_id,a.revision,r.title,r.instructions,r.opens_at,r.due_at,r.maximum_marks::text,r.published,a.created_at FROM app.coursework_assignments a JOIN app.coursework_assignment_revisions r ON r.assignment_id=a.id AND r.batch_id=a.batch_id AND r.revision=a.revision WHERE a.id=$1`+suffix, id).Scan(&a.ID, &a.CourseID, &a.BatchID, &a.Revision, &a.Title, &a.Instructions, &a.OpensAt, &a.DueAt, &a.MaximumMarks, &a.Published, &a.CreatedAt)
	return a, courseworkError(err)
}

func (s *CourseworkStore) Assignment(ctx context.Context, session identity.Session, id string) (coursework.Assignment, error) {
	if !canonicalID(id) {
		return coursework.Assignment{}, coursework.ErrValidation
	}
	p, err := s.securityProof(ctx)
	if err != nil {
		return coursework.Assignment{}, err
	}
	lp, le := s.learning.learningProof(ctx)
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (coursework.Assignment, error) {
		if err := s.securityAt(ctx, tx, p); err != nil {
			return coursework.Assignment{}, err
		}
		var batch string
		if err := tx.QueryRow(ctx, "SELECT batch_id FROM app.coursework_assignments WHERE id=$1", id).Scan(&batch); err != nil {
			return coursework.Assignment{}, courseworkError(err)
		}
		student, err := s.readAt(ctx, tx, session, batch, p, lp, le)
		if err != nil {
			return coursework.Assignment{}, err
		}
		a, err := readAssignment(ctx, tx, id, false)
		if err != nil {
			return a, err
		}
		if student && !a.Published {
			return coursework.Assignment{}, identity.ErrForbidden
		}
		if _, err = s.readAt(ctx, tx, session, batch, p, lp, le); err != nil {
			return coursework.Assignment{}, err
		}
		if err = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&a.EvaluatedAt); err != nil {
			return coursework.Assignment{}, err
		}
		err = assignmentStateAt(ctx, tx, &a, a.EvaluatedAt)
		return a, err
	})
}

func (s *CourseworkStore) Assignments(ctx context.Context, session identity.Session, batch, cursor string, limit int) (coursework.AssignmentPage, error) {
	out := coursework.AssignmentPage{Assignments: []coursework.Assignment{}}
	if !canonicalID(batch) || (cursor != "" && !canonicalID(cursor)) || limit < 1 || limit > 100 {
		return out, coursework.ErrValidation
	}
	p, err := s.securityProof(ctx)
	if err != nil {
		return out, err
	}
	lp, le := s.learning.learningProof(ctx)
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (coursework.AssignmentPage, error) {
		student, err := s.readAt(ctx, tx, session, batch, p, lp, le)
		if err != nil {
			return out, err
		}
		rows, err := tx.Query(ctx, `SELECT a.id FROM app.coursework_assignments a JOIN app.coursework_assignment_revisions r ON r.assignment_id=a.id AND r.revision=a.revision WHERE a.batch_id=$1 AND ($2='' OR a.id>nullif($2,'')::uuid) AND (NOT $3 OR r.published) ORDER BY a.id LIMIT $4`, batch, cursor, student, limit+1)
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
			a, err := readAssignment(ctx, tx, id, false)
			if err != nil {
				return out, err
			}
			if student && !a.Published {
				continue
			}
			out.Assignments = append(out.Assignments, a)
		}
		if _, err = s.readAt(ctx, tx, session, batch, p, lp, le); err != nil {
			return coursework.AssignmentPage{}, err
		}
		var now time.Time
		if err = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
			return out, err
		}
		for i := range out.Assignments {
			a := &out.Assignments[i]
			if err = assignmentStateAt(ctx, tx, a, now); err != nil {
				return coursework.AssignmentPage{}, err
			}
		}
		return out, nil
	})
}

func assignmentStateAt(ctx context.Context, tx pgx.Tx, a *coursework.Assignment, now time.Time) error {
	a.EvaluatedAt = now
	a.WindowState = a.Window(now)
	return tx.QueryRow(ctx, `SELECT coalesce((SELECT due_at<=$2 FROM app.coursework_assignment_revisions WHERE assignment_id=$1 AND published ORDER BY revision DESC LIMIT 1),false)`, a.ID, now).Scan(&a.ReopenRequired)
}

func (s *CourseworkStore) AssignmentOperation(ctx context.Context, session identity.Session, key string) (coursework.AssignmentOperation, error) {
	if !canonicalID(key) {
		return coursework.AssignmentOperation{}, coursework.ErrValidation
	}
	p, err := s.securityProof(ctx)
	if err != nil {
		return coursework.AssignmentOperation{}, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (coursework.AssignmentOperation, error) {
		if err := s.securityAt(ctx, tx, p); err != nil {
			return coursework.AssignmentOperation{}, err
		}
		var actor, batch string
		var body []byte
		if err := tx.QueryRow(ctx, "SELECT actor_id,batch_id,result_body FROM app.coursework_operations WHERE id=$1 AND assignment_id IS NOT NULL AND kind IN ('assignment_create','assignment_edit','assignment_publish','assignment_reopen')", key).Scan(&actor, &batch, &body); err != nil {
			return coursework.AssignmentOperation{}, courseworkError(err)
		}
		if actor != session.Account.ID {
			return coursework.AssignmentOperation{}, coursework.ErrNotFound
		}
		if _, err := s.staffAt(ctx, tx, session, batch, authorization.CreateAssignment, p); err != nil {
			return coursework.AssignmentOperation{}, err
		}
		var out coursework.AssignmentOperation
		err := json.Unmarshal(body, &out)
		return out, err
	})
}
