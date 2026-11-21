package db

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/Ayash-Bera/lawyerbano/internal/announcements"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

type announcementPublicationProof struct {
	Notice                               announcements.Notice
	Publication                          announcements.Publication
	PublisherID, CommandKey              string
	RequestHash, CanonicalBody, BodyHash []byte
}

func announcementPublicationBody(n announcements.Notice, publisher, key string, requestHash []byte, count int) []byte {
	return scheduleJSON(struct {
		EventID        string              `json:"event_id"`
		AnnouncementID string              `json:"announcement_id"`
		Revision       uint64              `json:"revision"`
		PublisherID    string              `json:"publisher_id"`
		CommandKey     string              `json:"command_key"`
		RequestHash    string              `json:"request_hash"`
		Category       string              `json:"category"`
		RecipientCount int                 `json:"recipient_count"`
		Scope          announcements.Scope `json:"scope"`
		Title          string              `json:"title"`
		Body           string              `json:"body"`
	}{n.EventID, n.AnnouncementID, n.Revision, publisher, key, hex.EncodeToString(requestHash), n.Category, count, n.Scope, n.Title, n.Body})
}

// Caller holds current security/finance guards and sorted account anchors in this transaction.
func announcementPublicationAt(ctx context.Context, tx pgx.Tx, event string) (announcementPublicationProof, error) {
	var v announcementPublicationProof
	n := &v.Notice
	p := &v.Publication
	var result []byte
	err := tx.QueryRow(ctx, `SELECT p.event_id,p.announcement_id,p.revision,p.publisher_id,p.recipient_count,p.created_at,
 coalesce(p.category,'held_unclassified'),coalesce(p.command_key::text,''),p.request_hash,p.canonical_body,p.body_hash,
 a.scope_kind,coalesce(a.batch_id::text,a.course_id::text,''),r.title,r.body,c.result
 FROM app.announcement_publications p JOIN app.announcements a ON a.id=p.announcement_id
 JOIN app.announcement_revisions r ON r.announcement_id=p.announcement_id AND r.revision=p.revision
 LEFT JOIN app.announcement_commands c ON c.actor_id=p.publisher_id AND c.command_key=p.command_key
 AND c.announcement_id=p.announcement_id AND c.request_hash=p.request_hash WHERE p.event_id=$1`, event).Scan(
		&n.EventID, &n.AnnouncementID, &n.Revision, &v.PublisherID, &p.RecipientCount, &n.CreatedAt, &n.Category,
		&v.CommandKey, &v.RequestHash, &v.CanonicalBody, &v.BodyHash, &n.Scope.Kind, &n.Scope.ID, &n.Title, &n.Body, &result)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, announcements.ErrNotFound
	}
	if err != nil {
		return announcementPublicationProof{}, err
	}
	p.EventID, p.Revision, p.CreatedAt, p.Category = n.EventID, n.Revision, n.CreatedAt, n.Category
	p.DeliveryStatus = "pending_delivery"
	if n.Category == announcements.HeldUnclassified {
		if v.CommandKey != "" || len(v.RequestHash) != 0 || len(v.CanonicalBody) != 0 || len(v.BodyHash) != 0 {
			return announcementPublicationProof{}, identity.ErrRecoveryUnavailable
		}
		p.DeliveryStatus = announcements.HeldUnclassified
		return v, nil
	}
	c := announcements.Change{Kind: "publish", Key: v.CommandKey, ID: n.AnnouncementID, Scope: n.Scope, ExpectedRevision: n.Revision, Category: n.Category}
	var receipt announcements.Receipt
	if c.Validate() != nil || !bytes.Equal(v.RequestHash, hashBytes(scheduleJSON(c))) ||
		!bytes.Equal(v.BodyHash, hashBytes(v.CanonicalBody)) || !bytes.Equal(v.CanonicalBody, announcementPublicationBody(*n, v.PublisherID, v.CommandKey, v.RequestHash, p.RecipientCount)) ||
		json.Unmarshal(result, &receipt) != nil || receipt.ID != n.AnnouncementID || receipt.Revision != n.Revision || receipt.Publication == nil ||
		receipt.Publication.EventID != p.EventID || receipt.Publication.Revision != p.Revision || receipt.Publication.Category != p.Category ||
		receipt.Publication.RecipientCount != p.RecipientCount || receipt.Publication.DeliveryStatus != p.DeliveryStatus || !receipt.Publication.CreatedAt.Equal(p.CreatedAt) {
		return announcementPublicationProof{}, identity.ErrRecoveryUnavailable
	}
	return v, nil
}
