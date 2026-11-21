package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/Ayash-Bera/lawyerbano/internal/discussions"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type DiscussionStore struct{ access *LiveStore }

func NewDiscussionStore(pool *pgxpool.Pool, accounts *IdentityStore, payments *PaymentStore) *DiscussionStore {
	return &DiscussionStore{NewLiveStore(pool, accounts, payments, nil, LiveOptions{})}
}
func (s *DiscussionStore) Change(ctx context.Context, session identity.Session, c discussions.Change) (discussions.Receipt, error) {
	if err := c.Validate(); err != nil {
		return discussions.Receipt{}, err
	}
	p, err := s.access.learningProof(ctx)
	if err != nil {
		return discussions.Receipt{}, err
	}
	return withTx(ctx, s.access.pool, func(ctx context.Context, tx pgx.Tx) (discussions.Receipt, error) {
		var out discussions.Receipt
		if err := s.lockAuthority(ctx, tx, p, session.Account.ID); err != nil {
			return out, err
		}
		a, err := s.batch(ctx, tx, session, c.BatchID, p)
		if err != nil {
			return out, err
		}
		if c.Kind == "ask" && a.Role != "student" || c.Kind == "moderate" && a.Role != "super_admin" || (c.Kind == "reply" || c.Kind == "edit_reply") && a.Role != "instructor" && a.Role != "super_admin" {
			return out, identity.ErrForbidden
		}
		hash := hashBytes(scheduleJSON(c))
		if err = scheduleLocks(ctx, tx, "discussion_command:"+a.ID+":"+c.Key, "discussion_batch:"+c.BatchID); err != nil {
			return out, err
		}
		var oldHash, raw []byte
		err = tx.QueryRow(ctx, "SELECT request_hash,result FROM app.discussion_commands WHERE actor_id=$1 AND command_key=$2", a.ID, c.Key).Scan(&oldHash, &raw)
		if err == nil {
			if !bytes.Equal(hash, oldHash) {
				return out, discussions.ErrConflict
			}
			if json.Unmarshal(raw, &out) != nil {
				return out, identity.ErrRecoveryUnavailable
			}
			q, e := discussionQuestionAt(ctx, tx, c.BatchID, out.QuestionID)
			if e != nil {
				return out, e
			}
			if q.Hidden && a.Role != "super_admin" {
				return discussions.Receipt{}, discussions.ErrNotFound
			}
			if c.Kind == "edit" && a.ID != q.OwnerID {
				return discussions.Receipt{}, identity.ErrForbidden
			}
			if out.ReplyID != nil {
				var hidden bool
				if e = tx.QueryRow(ctx, "SELECT hidden FROM app.discussion_replies WHERE id=$1 AND question_id=$2", *out.ReplyID, q.ID).Scan(&hidden); e != nil {
					return out, e
				}
				if hidden && a.Role != "super_admin" {
					return discussions.Receipt{}, discussions.ErrNotFound
				}
			}
			_, err = s.batch(ctx, tx, session, c.BatchID, p)
			return out, err
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return out, err
		}
		var q discussions.Question
		title, body, hidden := c.Title, c.Body, c.Hidden
		if c.Kind == "ask" {
			q.ID = uuid.NewString()
			q.Revision = 1
			_, err = tx.Exec(ctx, "INSERT INTO app.discussion_questions(id,batch_id,owner_id,title,body,revision) VALUES($1,$2,$3,$4,$5,1)", q.ID, c.BatchID, a.ID, c.Title, c.Body)
		} else {
			q, err = discussionQuestionAt(ctx, tx, c.BatchID, c.QuestionID)
			if err != nil {
				return out, err
			}
			if q.Hidden && a.Role != "super_admin" {
				return out, discussions.ErrNotFound
			}
			if q.Revision != c.ExpectedRevision {
				return out, discussions.ErrConflict
			}
			if q.Revision >= 1<<53-1 {
				return out, discussions.ErrConflict
			}
			q.Revision++
			switch c.Kind {
			case "edit":
				if a.Role != "student" || q.OwnerID != a.ID || q.Hidden {
					return out, identity.ErrForbidden
				}
				_, err = tx.Exec(ctx, "UPDATE app.discussion_questions SET title=$2,body=$3 WHERE id=$1", q.ID, c.Title, c.Body)
			case "reply":
				if q.Hidden {
					return out, discussions.ErrNotFound
				}
				id := uuid.NewString()
				out.ReplyID = &id
				_, err = tx.Exec(ctx, "INSERT INTO app.discussion_replies(id,question_id,batch_id,author_id,body) VALUES($1,$2,$3,$4,$5)", id, q.ID, c.BatchID, a.ID, c.Body)
			case "edit_reply", "moderate":
				if c.ReplyID != "" {
					var author string
					var wasHidden bool
					err = tx.QueryRow(ctx, "SELECT author_id,body,hidden FROM app.discussion_replies WHERE id=$1 AND question_id=$2 AND batch_id=$3 FOR UPDATE", c.ReplyID, q.ID, c.BatchID).Scan(&author, &body, &wasHidden)
					if errors.Is(err, pgx.ErrNoRows) {
						return out, discussions.ErrNotFound
					}
					if err != nil {
						return out, err
					}
					out.ReplyID = &c.ReplyID
					if c.Kind == "edit_reply" {
						if author != a.ID || wasHidden || q.Hidden {
							return out, identity.ErrForbidden
						}
						body = c.Body
						hidden = wasHidden
					}
					_, err = tx.Exec(ctx, "UPDATE app.discussion_replies SET body=$2,hidden=$3 WHERE id=$1", c.ReplyID, body, hidden)
				} else {
					title, body = q.Title, q.Body
					_, err = tx.Exec(ctx, "UPDATE app.discussion_questions SET hidden=$2 WHERE id=$1", q.ID, c.Hidden)
				}
			}
			if err == nil {
				_, err = tx.Exec(ctx, "UPDATE app.discussion_questions SET revision=$2,updated_at=clock_timestamp() WHERE id=$1", q.ID, q.Revision)
			}
		}
		if err != nil {
			return out, err
		}
		out.QuestionID, out.Revision = q.ID, q.Revision
		_, err = tx.Exec(ctx, `INSERT INTO app.discussion_history(id,question_id,batch_id,reply_id,actor_id,kind,revision,title,body,hidden,reason) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`, uuid.NewString(), q.ID, c.BatchID, out.ReplyID, a.ID, c.Kind, q.Revision, title, body, hidden, c.Reason)
		if err == nil {
			_, err = tx.Exec(ctx, "INSERT INTO app.discussion_commands(actor_id,command_key,request_hash,question_id,result) VALUES($1,$2,$3,$4,$5)", a.ID, c.Key, hash, q.ID, scheduleJSON(out))
		}
		if err == nil {
			_, err = s.batch(ctx, tx, session, c.BatchID, p)
		}
		return out, err
	})
}

const discussionQuestionColumns = "id,batch_id,owner_id,title,body,revision,hidden,created_at,updated_at"

func scanDiscussionQuestion(row pgx.Row) (discussions.Question, error) {
	var q discussions.Question
	err := row.Scan(&q.ID, &q.BatchID, &q.OwnerID, &q.Title, &q.Body, &q.Revision, &q.Hidden, &q.CreatedAt, &q.UpdatedAt)
	return q, err
}
func discussionQuestionAt(ctx context.Context, tx pgx.Tx, batch, id string) (discussions.Question, error) {
	q, err := scanDiscussionQuestion(tx.QueryRow(ctx, "SELECT "+discussionQuestionColumns+" FROM app.discussion_questions WHERE id=$1 AND batch_id=$2 FOR SHARE", id, batch))
	if errors.Is(err, pgx.ErrNoRows) {
		err = discussions.ErrNotFound
	}
	return q, err
}
