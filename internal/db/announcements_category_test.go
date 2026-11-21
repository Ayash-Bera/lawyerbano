package db_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/Ayash-Bera/lawyerbano/internal/announcements"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/discussions"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"os"
	"sync"
	"testing"
)

func TestDisposableAnnouncementsCategoryRequired(t *testing.T) {
	f := newFinanceFixture(t)
	f.captured(t)
	super := f.actor(t, "super_admin")
	s := db.NewAnnouncementStore(f.pool, f.accounts, f.store)
	scope := announcements.Scope{Kind: "platform"}
	draft, err := s.Change(f.ctx, super, announcements.Change{Kind: "create", Key: uuid.NewString(), Scope: scope, Title: "Notice", Body: "Explicit classification"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Change(f.ctx, super, announcements.Change{Kind: "publish", Key: uuid.NewString(), ID: draft.ID, Scope: scope, ExpectedRevision: 1})
	if !errors.Is(err, announcements.ErrValidation) {
		t.Errorf("unclassified publication accepted: %v", err)
	}
	other, err := s.Change(f.ctx, super, announcements.Change{Kind: "create", Key: uuid.NewString(), Scope: scope, Title: "SQL notice", Body: "Explicit classification"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.pool.Exec(f.ctx, "INSERT INTO app.announcement_publications(event_id,announcement_id,revision,publisher_id,recipient_count) VALUES($1,$2,1,$3,0)", uuid.NewString(), other.ID, super.Account.ID)
	if err == nil {
		t.Error("SQL accepted unclassified publication")
	}
}

func TestDisposableAnnouncementsCategoryBinding(t *testing.T) {
	f := newFinanceFixture(t)
	f.captured(t)
	super := f.actor(t, "super_admin")
	s := db.NewAnnouncementStore(f.pool, f.accounts, f.store)
	scope := announcements.Scope{Kind: "batch", ID: f.request.BatchID}
	draft, err := s.Change(f.ctx, super, announcements.Change{Kind: "create", Key: uuid.NewString(), Scope: scope, Title: "Category", Body: "Original publication"})
	if err != nil {
		t.Fatal(err)
	}
	command := announcements.Change{Kind: "publish", Key: uuid.NewString(), ID: draft.ID, Scope: scope, ExpectedRevision: 1, Category: "promotional"}
	pub, err := s.Change(f.ctx, super, command)
	if err != nil {
		t.Fatal(err)
	}
	if pub.Publication.Category != "promotional" {
		t.Fatal("category missing", pub)
	}
	replay, err := s.Change(f.ctx, super, command)
	if err != nil || replay.Publication.EventID != pub.Publication.EventID {
		t.Fatal("same command replay", err)
	}
	changed := command
	changed.Category = "operational"
	if _, err = s.Change(f.ctx, super, changed); !errors.Is(err, announcements.ErrConflict) {
		t.Fatal("changed hash replay", err)
	}
	changed.Key = uuid.NewString()
	if _, err = s.Change(f.ctx, super, changed); !errors.Is(err, announcements.ErrConflict) {
		t.Fatal("reclassification", err)
	}
	var raw, hash, requestHash []byte
	var key string
	if err = f.pool.QueryRow(f.ctx, "SELECT canonical_body,body_hash,request_hash,command_key FROM app.announcement_publications WHERE event_id=$1", pub.Publication.EventID).Scan(&raw, &hash, &requestHash, &key); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(raw)
	expectedCommand, _ := json.Marshal(command)
	requestDigest := sha256.Sum256(expectedCommand)
	var body map[string]any
	if json.Unmarshal(raw, &body) != nil || !bytes.Equal(digest[:], hash) || !bytes.Equal(requestDigest[:], requestHash) || key != command.Key || body["event_id"] != pub.Publication.EventID || body["category"] != "promotional" || body["body"] != "Original publication" || body["request_hash"] != hex.EncodeToString(requestHash) {
		t.Fatal("canonical publication binding")
	}
	for _, column := range []string{"event_id", "announcement_id", "revision", "publisher_id", "created_at", "category", "command_key", "request_hash", "canonical_body", "body_hash"} {
		_, e := f.pool.Exec(f.ctx, "UPDATE app.announcement_publications SET "+column+"="+column)
		var pe *pgconn.PgError
		if !errors.As(e, &pe) || pe.Code != "42501" {
			t.Fatalf("runtime mutable %s: %v", column, e)
		}
	}
	var ownerCount int
	if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.announcement_publications").Scan(&ownerCount); err != nil || ownerCount != 0 {
		t.Fatal("owner bypass", ownerCount, err)
	}
	notice, err := s.AuthorizeDelivery(f.ctx, pub.Publication.EventID, f.session.Account.ID)
	if err != nil || notice.Category != "promotional" || notice.Body != "Original publication" {
		t.Fatal("projection lost category", notice, err)
	}
	edit, err := s.Change(f.ctx, super, announcements.Change{Kind: "edit", Key: uuid.NewString(), ID: draft.ID, Scope: scope, Title: "Revision", Body: "Operational revision", ExpectedRevision: 1})
	if err != nil {
		t.Fatal(err)
	}
	changed.ExpectedRevision = edit.Revision
	next, err := s.Change(f.ctx, super, changed)
	if err != nil || next.Publication.Category != "operational" || next.Publication.EventID == pub.Publication.EventID {
		t.Fatal("new revision category", next, err)
	}
	notice, err = s.Notice(f.ctx, f.session, pub.Publication.EventID)
	if err != nil || notice.Category != "promotional" || notice.Body != "Original publication" {
		t.Fatal("historical classification drift", notice, err)
	}
}

func TestDisposableAnnouncementsLegacyClassificationAndReversal(t *testing.T) {
	f := newFinanceFixture(t)
	f.captured(t)
	super := f.actor(t, "super_admin")
	s := db.NewAnnouncementStore(f.pool, f.accounts, f.store)
	scope := announcements.Scope{Kind: "platform"}
	draft, err := s.Change(f.ctx, super, announcements.Change{Kind: "create", Key: uuid.NewString(), Scope: scope, Title: "Legacy", Body: "Do not infer category"})
	if err != nil {
		t.Fatal(err)
	}
	down, err := os.ReadFile("migrations/000033_announcement_category.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, err := os.ReadFile("migrations/000033_announcement_category.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.owner.Exec(f.ctx, string(down)); err != nil {
		t.Fatal(err)
	}
	restored := false
	t.Cleanup(func() {
		if !restored {
			if _, e := f.owner.Exec(f.ctx, string(up)); e != nil {
				t.Error(e)
			}
		}
	})
	event := uuid.NewString()
	if _, err = f.pool.Exec(f.ctx, "INSERT INTO app.announcement_publications(event_id,announcement_id,revision,publisher_id,recipient_count) VALUES($1,$2,1,$3,1)", event, draft.ID, super.Account.ID); err != nil {
		t.Fatal("legacy positive control", err)
	}
	if _, err = f.pool.Exec(f.ctx, "INSERT INTO app.announcement_recipients(event_id,account_id) VALUES($1,$2)", event, f.session.Account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = f.owner.Exec(f.ctx, string(up)); err != nil {
		t.Fatal(err)
	}
	restored = true
	page, err := s.List(f.ctx, super, scope, discussions.Query{Limit: 20})
	if err != nil || len(page.Items) != 1 || page.Items[0].Publication.Category != announcements.HeldUnclassified || page.Items[0].Publication.DeliveryStatus != announcements.HeldUnclassified {
		t.Fatal("legacy publication not held", page, err)
	}
	n, err := s.AuthorizeDelivery(f.ctx, event, f.session.Account.ID)
	if err != nil || n.Category != announcements.HeldUnclassified {
		t.Fatal("legacy projection classified", n, err)
	}
	if _, err = s.Change(f.ctx, super, announcements.Change{Kind: "publish", Key: uuid.NewString(), ID: draft.ID, Scope: scope, ExpectedRevision: 1, Category: "operational"}); !errors.Is(err, announcements.ErrConflict) {
		t.Fatal("legacy retroactive category", err)
	}
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	for _, sql := range [][]byte{down, up} {
		if _, err = tx.Exec(f.ctx, string(sql)); err != nil {
			t.Fatal("category reversal", err)
		}
	}
	if err = tx.Rollback(f.ctx); err != nil {
		t.Fatal(err)
	}
}

func TestDisposableAnnouncementsConcurrentCategories(t *testing.T) {
	f := newFinanceFixture(t)
	f.captured(t)
	super := f.actor(t, "super_admin")
	s := db.NewAnnouncementStore(f.pool, f.accounts, f.store)
	scope := announcements.Scope{Kind: "batch", ID: f.request.BatchID}
	draft, err := s.Change(f.ctx, super, announcements.Change{Kind: "create", Key: uuid.NewString(), Scope: scope, Title: "Concurrent", Body: "One classification"})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, category := range []string{"operational", "promotional"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, e := s.Change(f.ctx, super, announcements.Change{Kind: "publish", Key: uuid.NewString(), ID: draft.ID, Scope: scope, ExpectedRevision: 1, Category: category})
			errs <- e
		}()
	}
	wg.Wait()
	close(errs)
	accepted, conflicts := 0, 0
	for e := range errs {
		if e == nil {
			accepted++
		} else if errors.Is(e, announcements.ErrConflict) {
			conflicts++
		} else {
			t.Fatal(e)
		}
	}
	if accepted != 1 || conflicts != 1 {
		t.Fatal("concurrent classification", accepted, conflicts)
	}
	var count int
	if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.announcement_outbox").Scan(&count); err != nil || count != 1 {
		t.Fatal("duplicate effects", count, err)
	}
}

func TestDisposableAnnouncementsSQLPublicationBindings(t *testing.T) {
	f := newFinanceFixture(t)
	f.captured(t)
	super := f.actor(t, "super_admin")
	s := db.NewAnnouncementStore(f.pool, f.accounts, f.store)
	scope := announcements.Scope{Kind: "batch", ID: f.request.BatchID}
	draft, err := s.Change(f.ctx, super, announcements.Change{Kind: "create", Key: uuid.NewString(), Scope: scope, Title: "SQL binding", Body: "Original evidence"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.Change(f.ctx, super, announcements.Change{Kind: "create", Key: uuid.NewString(), Scope: scope, Title: "Other", Body: "Other command resource"})
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"valid", "content", "hash", "command_hash", "command_resource", "receipt_event", "receipt_category"} {
		t.Run(scenario, func(t *testing.T) {
			event, key := uuid.NewString(), uuid.NewString()
			command := announcements.Change{Kind: "publish", Key: key, ID: draft.ID, Scope: scope, ExpectedRevision: 1, Category: "operational"}
			commandBytes, _ := json.Marshal(command)
			requestHash := sha256.Sum256(commandBytes)
			body := map[string]any{"event_id": event, "announcement_id": draft.ID, "revision": 1, "publisher_id": super.Account.ID, "command_key": key, "request_hash": hex.EncodeToString(requestHash[:]), "category": "operational", "recipient_count": 0, "scope": scope, "title": "SQL binding", "body": "Original evidence"}
			if scenario == "content" {
				body["body"] = "Changed evidence"
			}
			canonical, _ := json.Marshal(body)
			digest := sha256.Sum256(canonical)
			if scenario == "hash" {
				digest[0] ^= 1
			}
			tx, e := f.pool.Begin(f.ctx)
			if e != nil {
				t.Fatal(e)
			}
			defer tx.Rollback(f.ctx)
			receipt := announcements.Receipt{ID: draft.ID, Revision: 1, Publication: &announcements.Publication{EventID: event, Revision: 1, Category: "operational", RecipientCount: 0, DeliveryStatus: "pending_delivery"}}
			e = tx.QueryRow(f.ctx, `INSERT INTO app.announcement_publications(event_id,announcement_id,revision,publisher_id,recipient_count,category,command_key,request_hash,canonical_body,body_hash) VALUES($1,$2,1,$3,0,'operational',$4,$5,$6,$7) RETURNING created_at`, event, draft.ID, super.Account.ID, key, requestHash[:], canonical, digest[:]).Scan(&receipt.Publication.CreatedAt)
			if e == nil {
				resource := draft.ID
				if scenario == "command_hash" {
					requestHash[0] ^= 1
				}
				if scenario == "command_resource" {
					resource = other.ID
				}
				if scenario == "receipt_event" {
					receipt.Publication.EventID = uuid.NewString()
				}
				if scenario == "receipt_category" {
					receipt.Publication.Category = "promotional"
				}
				raw, _ := json.Marshal(receipt)
				_, e = tx.Exec(f.ctx, "INSERT INTO app.announcement_commands(actor_id,command_key,request_hash,announcement_id,result) VALUES($1,$2,$3,$4,$5)", super.Account.ID, key, requestHash[:], resource, raw)
			}
			if e == nil {
				_, e = tx.Exec(f.ctx, "SET CONSTRAINTS ALL IMMEDIATE")
			}
			if scenario == "valid" {
				if e != nil {
					t.Fatal("valid binding positive control", e)
				}
			} else {
				var pe *pgconn.PgError
				if !errors.As(e, &pe) || (pe.Code != "23514" && pe.Code != "23503") {
					t.Fatal("binding was not refused", scenario, e)
				}
			}
			if e = tx.Rollback(f.ctx); e != nil {
				t.Fatal(e)
			}
			var count int
			if e = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.announcement_publications WHERE event_id=$1", event).Scan(&count); e != nil || count != 0 {
				t.Fatal("rollback left publication", e)
			}
		})
	}
}
