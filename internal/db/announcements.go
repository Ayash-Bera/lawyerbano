package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/Ayash-Bera/lawyerbano/internal/announcements"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type AnnouncementStore struct{ access *DiscussionStore }

func NewAnnouncementStore(pool *pgxpool.Pool, accounts *IdentityStore, payments *PaymentStore) *AnnouncementStore {
	return &AnnouncementStore{NewDiscussionStore(pool, accounts, payments)}
}
func (s *AnnouncementStore) Change(ctx context.Context, session identity.Session, c announcements.Change) (announcements.Receipt, error) {
	if err := c.Validate(); err != nil {
		return announcements.Receipt{}, err
	}
	p, err := s.access.access.learningProof(ctx)
	if err != nil {
		return announcements.Receipt{}, err
	}
	return withTx(ctx, s.access.access.pool, func(ctx context.Context, tx pgx.Tx) (announcements.Receipt, error) {
		var out announcements.Receipt
		if err := s.access.lockAuthority(ctx, tx, p); err != nil {
			return out, err
		}
		candidates := []announcementRecipient{}
		anchors := []string{session.Account.ID}
		if c.Kind == "publish" {
			candidates, err = announcementCandidates(ctx, tx, c.Scope)
			if err != nil {
				return out, err
			}
			for _, r := range candidates {
				anchors = append(anchors, r.AccountID)
			}
		}
		if err = s.access.lockAuthority(ctx, tx, p, anchors...); err != nil {
			return out, err
		}
		a, err := s.author(ctx, tx, session, c.Scope)
		if err != nil {
			return out, err
		}
		if err = scheduleLocks(ctx, tx, "announcement_command:"+a.ID+":"+c.Key, "announcement:"+c.ID); err != nil {
			return out, err
		}
		hash := hashBytes(scheduleJSON(c))
		var oldHash, raw []byte
		err = tx.QueryRow(ctx, "SELECT request_hash,result FROM app.announcement_commands WHERE actor_id=$1 AND command_key=$2", a.ID, c.Key).Scan(&oldHash, &raw)
		if err == nil {
			if !bytes.Equal(hash, oldHash) {
				return out, announcements.ErrConflict
			}
			if json.Unmarshal(raw, &out) != nil {
				return out, identity.ErrRecoveryUnavailable
			}
			if out.Publication != nil {
				proof, e := announcementPublicationAt(ctx, tx, out.Publication.EventID)
				if e != nil {
					return announcements.Receipt{}, e
				}
				if proof.Notice.AnnouncementID != out.ID || proof.Publication.Revision != out.Revision || proof.Publication.Category != c.Category {
					return announcements.Receipt{}, identity.ErrRecoveryUnavailable
				}
				out.Publication = &proof.Publication
			}
			_, err = s.author(ctx, tx, session, c.Scope)
			return out, err
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return out, err
		}
		var v announcements.Announcement
		if c.Kind == "create" {
			resource, e := announcementScope(ctx, tx, c.Scope)
			if e != nil {
				return out, e
			}
			out.ID = uuid.NewString()
			out.Revision = 1
			_, err = tx.Exec(ctx, "INSERT INTO app.announcements(id,scope_kind,course_id,batch_id,author_id,revision) VALUES($1,$2,nullif($3,'')::uuid,nullif($4,'')::uuid,$5,1)", out.ID, c.Scope.Kind, resource.CourseID, resource.BatchID, a.ID)
		} else {
			v, err = announcementAt(ctx, tx, c.ID, 0)
			if err != nil {
				return out, err
			}
			if v.Scope != c.Scope {
				return out, identity.ErrForbidden
			}
			if v.Revision != c.ExpectedRevision {
				return out, announcements.ErrConflict
			}
			out.ID, out.Revision = v.ID, v.Revision
			if c.Kind == "edit" {
				if v.Revision >= 1<<53-1 {
					return out, announcements.ErrConflict
				}
				out.Revision++
				_, err = tx.Exec(ctx, "UPDATE app.announcements SET revision=$2 WHERE id=$1", out.ID, out.Revision)
			}
		}
		if err != nil {
			return out, err
		}
		if c.Kind == "create" || c.Kind == "edit" {
			_, err = tx.Exec(ctx, "INSERT INTO app.announcement_revisions(id,announcement_id,revision,author_id,title,body) VALUES($1,$2,$3,$4,$5,$6)", uuid.NewString(), out.ID, out.Revision, a.ID, c.Title, c.Body)
		} else if v.Publication != nil {
			if v.Publication.Category != c.Category {
				return out, announcements.ErrConflict
			}
			out.Publication = v.Publication
		} else {
			recipients := map[string][]string{}
			for _, r := range candidates {
				if r.BatchID != "" {
					if err = announcementPurchase(ctx, tx, r.AccountID, r.BatchID, p); err != nil {
						return out, err
					}
				}
				recipients[r.AccountID] = append(recipients[r.AccountID], r.BatchID)
			}
			publication := announcements.Publication{EventID: uuid.NewString(), Revision: out.Revision, Category: c.Category, RecipientCount: len(recipients), DeliveryStatus: "pending_delivery"}
			notice := announcements.Notice{EventID: publication.EventID, AnnouncementID: out.ID, Revision: out.Revision, Category: c.Category, Scope: v.Scope, Title: v.Title, Body: v.Body}
			body := announcementPublicationBody(notice, a.ID, c.Key, hash, len(recipients))
			err = tx.QueryRow(ctx, "INSERT INTO app.announcement_publications(event_id,announcement_id,revision,publisher_id,recipient_count,category,command_key,request_hash,canonical_body,body_hash) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING created_at", publication.EventID, out.ID, out.Revision, a.ID, len(recipients), c.Category, c.Key, hash, body, hashBytes(body)).Scan(&publication.CreatedAt)
			if err != nil {
				return out, err
			}
			for account, batches := range recipients {
				if _, err = tx.Exec(ctx, "INSERT INTO app.announcement_recipients(event_id,account_id) VALUES($1,$2)", publication.EventID, account); err != nil {
					return out, err
				}
				for _, batch := range batches {
					if batch != "" {
						if _, err = tx.Exec(ctx, "INSERT INTO app.announcement_recipient_batches(event_id,account_id,batch_id) VALUES($1,$2,$3)", publication.EventID, account, batch); err != nil {
							return out, err
						}
					}
				}
				if _, err = tx.Exec(ctx, "INSERT INTO app.announcement_outbox(event_id,account_id) VALUES($1,$2)", publication.EventID, account); err != nil {
					return out, err
				}
			}
			for _, r := range candidates {
				if r.BatchID != "" {
					if err = announcementPurchase(ctx, tx, r.AccountID, r.BatchID, p); err != nil {
						return out, err
					}
				}
			}
			out.Publication = &publication
		}
		if err == nil {
			_, err = tx.Exec(ctx, "INSERT INTO app.announcement_commands(actor_id,command_key,request_hash,announcement_id,result) VALUES($1,$2,$3,$4,$5)", a.ID, c.Key, hash, out.ID, scheduleJSON(out))
		}
		if err == nil {
			_, err = s.author(ctx, tx, session, c.Scope)
		}
		return out, err
	})
}

func announcementAt(ctx context.Context, tx pgx.Tx, id string, revision uint64) (announcements.Announcement, error) {
	var a announcements.Announcement
	err := tx.QueryRow(ctx, `SELECT a.id,a.scope_kind,coalesce(a.batch_id::text,a.course_id::text,''),r.title,r.body,r.revision,r.created_at FROM app.announcements a JOIN app.announcement_revisions r ON r.announcement_id=a.id AND r.revision=CASE WHEN $2=0 THEN a.revision ELSE $2 END WHERE a.id=$1`, id, revision).Scan(&a.ID, &a.Scope.Kind, &a.Scope.ID, &a.Title, &a.Body, &a.Revision, &a.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, announcements.ErrNotFound
	}
	if err != nil {
		return a, err
	}
	var event string
	err = tx.QueryRow(ctx, "SELECT event_id FROM app.announcement_publications WHERE announcement_id=$1 AND revision=$2", a.ID, a.Revision).Scan(&event)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, nil
	}
	if err != nil {
		return a, err
	}
	proof, err := announcementPublicationAt(ctx, tx, event)
	if err != nil {
		return a, err
	}
	a.Publication = &proof.Publication
	if a.Publication.DeliveryStatus == "pending_delivery" {
		var count int
		var sent bool
		if err = tx.QueryRow(ctx, `SELECT count(*),coalesce(bool_and(delivery_status='sent'),false)
 FROM app.announcement_outbox WHERE event_id=$1`, event).Scan(&count, &sent); err != nil {
			return a, err
		}
		if count != a.Publication.RecipientCount {
			return a, identity.ErrRecoveryUnavailable
		}
		if sent {
			a.Publication.DeliveryStatus = "sent"
		}
	}
	return a, nil
}
