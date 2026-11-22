package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/authorization"
	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

func (s *CourseworkStore) CreateAssignment(ctx context.Context, session identity.Session, batch, key string, input coursework.AssignmentInput) (coursework.AssignmentOperation, error) {
	if input.ExpectedRevision != 0 || !input.Valid() {
		return coursework.AssignmentOperation{}, coursework.ErrValidation
	}
	return s.changeAssignment(ctx, session, batch, key, "assignment_create", 0, input, coursework.ReopenInput{})
}
func (s *CourseworkStore) EditAssignment(ctx context.Context, session identity.Session, id, key string, input coursework.AssignmentInput) (coursework.AssignmentOperation, error) {
	if input.ExpectedRevision == 0 || !input.Valid() {
		return coursework.AssignmentOperation{}, coursework.ErrValidation
	}
	return s.changeAssignment(ctx, session, id, key, "assignment_edit", input.ExpectedRevision, input, coursework.ReopenInput{})
}
func (s *CourseworkStore) PublishAssignment(ctx context.Context, session identity.Session, id, key string, revision uint64) (coursework.AssignmentOperation, error) {
	if revision == 0 {
		return coursework.AssignmentOperation{}, coursework.ErrValidation
	}
	return s.changeAssignment(ctx, session, id, key, "assignment_publish", revision, coursework.AssignmentInput{ExpectedRevision: revision}, coursework.ReopenInput{})
}
func (s *CourseworkStore) ReopenAssignment(ctx context.Context, session identity.Session, id, key string, input coursework.ReopenInput) (coursework.AssignmentOperation, error) {
	if input.ExpectedRevision == 0 || !input.Valid() {
		return coursework.AssignmentOperation{}, coursework.ErrValidation
	}
	return s.changeAssignment(ctx, session, id, key, "assignment_reopen", input.ExpectedRevision, coursework.AssignmentInput{}, input)
}

func (s *CourseworkStore) changeAssignment(ctx context.Context, session identity.Session, target, key, kind string, revision uint64, input coursework.AssignmentInput, reopen coursework.ReopenInput) (coursework.AssignmentOperation, error) {
	if !canonicalID(target) || !canonicalID(key) || revision >= 1<<63-1 {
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
		batch := target
		if kind != "assignment_create" {
			if err := tx.QueryRow(ctx, "SELECT batch_id FROM app.coursework_assignments WHERE id=$1", target).Scan(&batch); err != nil {
				return coursework.AssignmentOperation{}, courseworkError(err)
			}
		}
		resource, err := s.assignmentStaffAt(ctx, tx, session, batch, kind, p)
		if err != nil {
			return coursework.AssignmentOperation{}, err
		}
		body := any(input)
		if kind == "assignment_reopen" {
			body = reopen
		}
		digest, err := courseworkHash(kind, target, body)
		if err != nil {
			return coursework.AssignmentOperation{}, err
		}
		prior, found, err := assignmentReplay(ctx, tx, session, key, kind, digest)
		if err != nil {
			return prior, err
		}
		if found {
			_, err = s.assignmentStaffAt(ctx, tx, session, batch, kind, p)
			return prior, err
		}
		current := coursework.Assignment{ID: key, CourseID: resource.CourseID, BatchID: batch}
		var lastDue *time.Time
		if kind != "assignment_create" {
			current, err = readAssignment(ctx, tx, target, true)
			if err != nil {
				return coursework.AssignmentOperation{}, err
			}
			if current.Revision != revision {
				return coursework.AssignmentOperation{}, coursework.ErrConflict
			}
			err = tx.QueryRow(ctx, "SELECT due_at FROM app.coursework_assignment_revisions WHERE assignment_id=$1 AND published ORDER BY revision DESC LIMIT 1", target).Scan(&lastDue)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return coursework.AssignmentOperation{}, err
			}
		}
		next := current
		next.Revision = revision + 1
		next.Published = false
		switch kind {
		case "assignment_create", "assignment_edit":
			next.Title, next.Instructions, next.OpensAt, next.DueAt, next.MaximumMarks = input.Title, input.Instructions, input.OpensAt.UTC(), input.DueAt.UTC(), input.MaximumMarks
		case "assignment_publish":
			next.Published = true
		case "assignment_reopen":
			next.Published = true
			next.OpensAt, next.DueAt = reopen.OpensAt.UTC(), reopen.DueAt.UTC()
		}
		if _, err = s.assignmentStaffAt(ctx, tx, session, batch, kind, p); err != nil {
			return coursework.AssignmentOperation{}, err
		}
		var now time.Time
		if err = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
			return coursework.AssignmentOperation{}, err
		}
		if kind == "assignment_reopen" {
			if lastDue == nil || now.Before(*lastDue) || !now.Before(next.DueAt) {
				return coursework.AssignmentOperation{}, coursework.ErrConflict
			}
		} else if lastDue != nil && !now.Before(*lastDue) {
			return coursework.AssignmentOperation{}, coursework.ErrConflict
		}
		if next.Published && !now.Before(next.DueAt) {
			return coursework.AssignmentOperation{}, coursework.ErrConflict
		}
		if kind == "assignment_create" {
			if _, err = tx.Exec(ctx, "INSERT INTO app.coursework_assignments(id,course_id,batch_id,created_by,revision) VALUES($1,$2,$3,$4,1)", next.ID, next.CourseID, batch, session.Account.ID); err != nil {
				return coursework.AssignmentOperation{}, err
			}
		}
		if _, err = tx.Exec(ctx, `INSERT INTO app.coursework_assignment_revisions(assignment_id,batch_id,revision,title,instructions,opens_at,due_at,maximum_marks,published,created_by) VALUES($1,$2,$3,$4,$5,$6,$7,$8::numeric,$9,$10)`, next.ID, batch, next.Revision, next.Title, next.Instructions, next.OpensAt, next.DueAt, next.MaximumMarks, next.Published, session.Account.ID); err != nil {
			return coursework.AssignmentOperation{}, err
		}
		if kind != "assignment_create" {
			changed, err := tx.Exec(ctx, "UPDATE app.coursework_assignments SET revision=$3 WHERE id=$1 AND revision=$2", next.ID, revision, next.Revision)
			if err != nil {
				return coursework.AssignmentOperation{}, err
			}
			if changed.RowsAffected() != 1 {
				return coursework.AssignmentOperation{}, coursework.ErrConflict
			}
		}
		if kind == "assignment_reopen" {
			if _, err = tx.Exec(ctx, "INSERT INTO app.coursework_assignment_reopens(operation_id,assignment_id,batch_id,previous_revision,revision,reason,created_by) VALUES($1,$2,$3,$4,$5,$6,$7)", key, next.ID, batch, revision, next.Revision, reopen.Reason, session.Account.ID); err != nil {
				return coursework.AssignmentOperation{}, err
			}
		}
		out := coursework.AssignmentOperation{ID: key, AssignmentID: next.ID, BatchID: batch, Revision: next.Revision, Status: "confirmed"}
		raw, err := json.Marshal(out)
		if err != nil {
			return out, err
		}
		_, err = tx.Exec(ctx, `INSERT INTO app.coursework_operations(id,actor_id,session_id,kind,batch_id,assignment_id,request_hash,result_body) VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, key, session.Account.ID, session.ID, kind, batch, next.ID, digest, string(raw))
		if err != nil {
			return out, err
		}
		_, err = s.assignmentStaffAt(ctx, tx, session, batch, kind, p)
		return out, err
	})
}

func (s *CourseworkStore) assignmentStaffAt(ctx context.Context, tx pgx.Tx, session identity.Session, batch, kind string, p securityHistory) (authorization.Resource, error) {
	resource, err := s.staffAt(ctx, tx, session, batch, authorization.CreateAssignment, p)
	if err != nil {
		return resource, err
	}
	if kind == "assignment_reopen" {
		_, _, err = s.learning.browserActor(ctx, tx, session, "super_admin")
	}
	return resource, err
}

func assignmentReplay(ctx context.Context, tx pgx.Tx, session identity.Session, key, kind string, digest []byte) (coursework.AssignmentOperation, bool, error) {
	var out coursework.AssignmentOperation
	var actor, storedKind string
	var hash, body []byte
	err := tx.QueryRow(ctx, "SELECT actor_id,kind,request_hash,result_body FROM app.coursework_operations WHERE id=$1", key).Scan(&actor, &storedKind, &hash, &body)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, false, nil
	}
	if err != nil {
		return out, false, err
	}
	if actor != session.Account.ID || storedKind != kind || !bytes.Equal(hash, digest) {
		return out, true, coursework.ErrConflict
	}
	err = json.Unmarshal(body, &out)
	return out, true, err
}
