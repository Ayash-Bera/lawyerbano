package db

import (
	"context"
	"errors"

	"github.com/Ayash-Bera/lawyerbano/internal/discussions"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/jackc/pgx/v5"
)

func discussionRead[T any](ctx context.Context, s *DiscussionStore, session identity.Session, batch string, fn func(context.Context, pgx.Tx, models.Account) (T, error)) (T, error) {
	var zero T
	if !canonicalID(batch) {
		return zero, discussions.ErrValidation
	}
	p, err := s.access.learningProof(ctx)
	if err != nil {
		return zero, err
	}
	return withTx(ctx, s.access.pool, func(ctx context.Context, tx pgx.Tx) (T, error) {
		if err := s.lockAuthority(ctx, tx, p, session.Account.ID); err != nil {
			return zero, err
		}
		a, err := s.batch(ctx, tx, session, batch, p)
		if err != nil {
			return zero, err
		}
		if err = scheduleLocks(ctx, tx, "discussion_batch:"+batch); err != nil {
			return zero, err
		}
		out, err := fn(ctx, tx, a)
		if err == nil {
			_, err = s.batch(ctx, tx, session, batch, p)
		}
		if err != nil {
			return zero, err
		}
		return out, nil
	})
}
func (s *DiscussionStore) Question(ctx context.Context, session identity.Session, batch, id string) (discussions.Question, error) {
	if !canonicalID(id) {
		return discussions.Question{}, discussions.ErrValidation
	}
	return discussionRead(ctx, s, session, batch, func(ctx context.Context, tx pgx.Tx, a models.Account) (discussions.Question, error) {
		q, err := discussionQuestionAt(ctx, tx, batch, id)
		if err != nil {
			return q, err
		}
		if q.Hidden && a.Role != "super_admin" {
			return discussions.Question{}, discussions.ErrNotFound
		}
		q.Actions = discussionActions(a, q)
		return q, nil
	})
}
func (s *DiscussionStore) Questions(ctx context.Context, session identity.Session, batch string, query discussions.Query) (discussions.Page[discussions.Question], error) {
	if err := query.Validate(); err != nil {
		return discussions.Page[discussions.Question]{}, err
	}
	return discussionRead(ctx, s, session, batch, func(ctx context.Context, tx pgx.Tx, a models.Account) (discussions.Page[discussions.Question], error) {
		page := discussions.Page[discussions.Question]{Items: []discussions.Question{}}
		if query.Hidden && a.Role != "super_admin" {
			return page, identity.ErrForbidden
		}
		rows, err := tx.Query(ctx, "SELECT "+discussionQuestionColumns+` FROM app.discussion_questions WHERE batch_id=$1 AND ($2='' OR id>nullif($2,'')::uuid) AND (NOT hidden OR $3) ORDER BY id LIMIT $4`, batch, query.After, query.Hidden, query.Limit+1)
		if err != nil {
			return page, err
		}
		defer rows.Close()
		for rows.Next() {
			q, err := scanDiscussionQuestion(rows)
			if err != nil {
				return page, err
			}
			q.Actions = discussionActions(a, q)
			page.Items = append(page.Items, q)
		}
		if len(page.Items) > query.Limit {
			page.Items = page.Items[:query.Limit]
			page.NextCursor = &page.Items[query.Limit-1].ID
		}
		return page, rows.Err()
	})
}
func (s *DiscussionStore) Replies(ctx context.Context, session identity.Session, batch, id string, query discussions.Query) (discussions.Page[discussions.Reply], error) {
	if err := query.Validate(); err != nil || !canonicalID(id) {
		return discussions.Page[discussions.Reply]{}, discussions.ErrValidation
	}
	return discussionRead(ctx, s, session, batch, func(ctx context.Context, tx pgx.Tx, a models.Account) (discussions.Page[discussions.Reply], error) {
		page := discussions.Page[discussions.Reply]{Items: []discussions.Reply{}}
		q, err := discussionQuestionAt(ctx, tx, batch, id)
		if err != nil {
			return page, err
		}
		if q.Hidden && a.Role != "super_admin" {
			return page, discussions.ErrNotFound
		}
		if query.Hidden && a.Role != "super_admin" {
			return page, identity.ErrForbidden
		}
		rows, err := tx.Query(ctx, `SELECT id,question_id,batch_id,author_id,body,hidden,created_at FROM app.discussion_replies WHERE question_id=$1 AND batch_id=$2 AND ($3='' OR id>nullif($3,'')::uuid) AND (NOT hidden OR $4) ORDER BY id LIMIT $5`, id, batch, query.After, query.Hidden, query.Limit+1)
		if err != nil {
			return page, err
		}
		defer rows.Close()
		for rows.Next() {
			var r discussions.Reply
			if err = rows.Scan(&r.ID, &r.QuestionID, &r.BatchID, &r.AuthorID, &r.Body, &r.Hidden, &r.CreatedAt); err != nil {
				return page, err
			}
			r.CanEdit = r.AuthorID == a.ID && (a.Role == "instructor" || a.Role == "super_admin") && !r.Hidden && !q.Hidden
			page.Items = append(page.Items, r)
		}
		if len(page.Items) > query.Limit {
			page.Items = page.Items[:query.Limit]
			page.NextCursor = &page.Items[query.Limit-1].ID
		}
		return page, rows.Err()
	})
}
func (s *DiscussionStore) History(ctx context.Context, session identity.Session, batch, id string, query discussions.Query) (discussions.Page[discussions.History], error) {
	if err := query.Validate(); err != nil || !canonicalID(id) {
		return discussions.Page[discussions.History]{}, discussions.ErrValidation
	}
	return discussionRead(ctx, s, session, batch, func(ctx context.Context, tx pgx.Tx, a models.Account) (discussions.Page[discussions.History], error) {
		page := discussions.Page[discussions.History]{Items: []discussions.History{}}
		if a.Role != "super_admin" {
			return page, identity.ErrForbidden
		}
		if _, err := discussionQuestionAt(ctx, tx, batch, id); err != nil {
			return page, err
		}
		rows, err := tx.Query(ctx, `SELECT id,question_id,reply_id,actor_id,kind,revision,title,body,hidden,reason,created_at FROM app.discussion_history WHERE question_id=$1 AND batch_id=$2 AND ($3='' OR id>nullif($3,'')::uuid) ORDER BY id LIMIT $4`, id, batch, query.After, query.Limit+1)
		if err != nil {
			return page, err
		}
		defer rows.Close()
		for rows.Next() {
			var h discussions.History
			if err = rows.Scan(&h.ID, &h.QuestionID, &h.ReplyID, &h.ActorID, &h.Kind, &h.Revision, &h.Title, &h.Body, &h.Hidden, &h.Reason, &h.CreatedAt); err != nil {
				return page, err
			}
			page.Items = append(page.Items, h)
		}
		if len(page.Items) > query.Limit {
			page.Items = page.Items[:query.Limit]
			page.NextCursor = &page.Items[query.Limit-1].ID
		}
		return page, rows.Err()
	})
}
func (s *DiscussionStore) Batches(ctx context.Context, session identity.Session, query discussions.Query) (discussions.Page[discussions.Batch], error) {
	page := discussions.Page[discussions.Batch]{Items: []discussions.Batch{}}
	if query.Validate() != nil || query.Hidden {
		return page, discussions.ErrValidation
	}
	p, err := s.access.learningProof(ctx)
	if err != nil {
		return page, err
	}
	return withTx(ctx, s.access.pool, func(ctx context.Context, tx pgx.Tx) (discussions.Page[discussions.Batch], error) {
		if err := s.lockAuthority(ctx, tx, p, session.Account.ID); err != nil {
			return page, err
		}
		a, err := s.actor(ctx, tx, session)
		if err != nil {
			return page, err
		}
		if a.Role == "admin" {
			return page, identity.ErrForbidden
		}
		rows, err := tx.Query(ctx, `SELECT b.id,b.course_id,b.title FROM app.batches b WHERE ($1='' OR b.id>nullif($1,'')::uuid) AND
  ($2='super_admin' OR ($2='student' AND EXISTS(SELECT 1 FROM app.purchase_enrollments e WHERE e.student_id=$3 AND e.batch_id=b.id AND e.state='active' AND e.access_expires_at>clock_timestamp())) OR
  ($2='instructor' AND EXISTS(SELECT 1 FROM app.instructor_assignments i WHERE i.account_id=$3 AND i.batch_id=b.id AND i.revoked_at IS NULL AND i.starts_at<=clock_timestamp() AND (i.expires_at IS NULL OR i.expires_at>clock_timestamp())))) ORDER BY b.id LIMIT $4`, query.After, a.Role, a.ID, query.Limit+1)
		if err != nil {
			return page, err
		}
		candidates := []discussions.Batch{}
		for rows.Next() {
			var b discussions.Batch
			if err = rows.Scan(&b.ID, &b.CourseID, &b.Title); err != nil {
				rows.Close()
				return page, err
			}
			candidates = append(candidates, b)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return page, err
		}
		if len(candidates) > query.Limit {
			candidates = candidates[:query.Limit]
			page.NextCursor = &candidates[query.Limit-1].ID
		}
		for _, b := range candidates {
			if _, err = s.batch(ctx, tx, session, b.ID, p); err == nil {
				page.Items = append(page.Items, b)
			} else if !errors.Is(err, identity.ErrForbidden) && !errors.Is(err, live.ErrNotFound) {
				return page, err
			}
		}
		_, err = s.actor(ctx, tx, session)
		return page, err
	})
}

var _ discussions.Repository = (*DiscussionStore)(nil)
