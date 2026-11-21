package db_test

import (
	"errors"
	"sync"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/announcements"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/discussions"
	"github.com/google/uuid"
)

func TestDisposableAnnouncementsPublicationSnapshot(t *testing.T) {
	f := newFinanceFixture(t)
	f.captured(t)
	super := f.actor(t, "super_admin")
	outsider := f.actor(t, "student")
	s := db.NewAnnouncementStore(f.pool, f.accounts, f.store)
	c := announcements.Change{Kind: "create", Key: uuid.NewString(), Scope: announcements.Scope{Kind: "batch", ID: f.request.BatchID}, Title: "Lesson update", Body: "Original announcement"}
	draft, err := s.Change(f.ctx, super, c)
	if err != nil || draft.ID == "" || draft.Revision != 1 || draft.Publication != nil {
		t.Fatal("draft", draft, err)
	}
	publish := announcements.Change{Kind: "publish", Category: "operational", Key: uuid.NewString(), ID: draft.ID, Scope: c.Scope, ExpectedRevision: 1}
	var wg sync.WaitGroup
	results := make(chan announcements.Receipt, 5)
	errs := make(chan error, 5)
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v := publish
			v.Key = uuid.NewString()
			r, e := s.Change(f.ctx, super, v)
			results <- r
			errs <- e
		}()
	}
	wg.Wait()
	close(results)
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatal(e)
		}
	}
	event := ""
	for r := range results {
		if r.Publication == nil || r.Publication.RecipientCount != 1 || r.Publication.DeliveryStatus != "pending_delivery" {
			t.Fatal("publication", r)
		}
		if event != "" && event != r.Publication.EventID {
			t.Fatal("duplicate event")
		}
		event = r.Publication.EventID
	}
	var n int
	for _, table := range []string{"announcement_publications", "announcement_recipients", "announcement_outbox"} {
		if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app."+table).Scan(&n); err != nil || n != 1 {
			t.Fatal("duplicate recipient effect", table, n, err)
		}
	}
	notice, err := s.Notice(f.ctx, f.session, event)
	if err != nil || notice.Body != "Original announcement" {
		t.Fatal("scoped notice", notice, err)
	}
	if _, err = s.Notice(f.ctx, outsider, event); !errors.Is(err, announcements.ErrNotFound) {
		t.Fatal("foreign notice leak", err)
	}
	edit := c
	edit.Kind = "edit"
	edit.ID = draft.ID
	edit.Key = uuid.NewString()
	edit.ExpectedRevision = 1
	edit.Body = "New draft"
	if _, err = s.Change(f.ctx, super, edit); err != nil {
		t.Fatal(err)
	}
	notice, err = s.Notice(f.ctx, f.session, event)
	if err != nil || notice.Body != "Original announcement" {
		t.Fatal("history rewritten", notice, err)
	}
	edit.Key = uuid.NewString()
	if _, err = s.Change(f.ctx, super, edit); !errors.Is(err, announcements.ErrConflict) {
		t.Fatal("stale draft edit", err)
	}
	history, err := s.History(f.ctx, super, draft.ID, discussions.Query{Limit: 20})
	if err != nil || len(history.Items) != 2 {
		t.Fatal("revision history", history, err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", f.session.Account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Notice(f.ctx, f.session, event); err == nil {
		t.Fatal("blocked reader received private notice")
	}
}

func TestDisposableAnnouncementsMerchantBinding(t *testing.T) {
	f := newFinanceFixture(t)
	o := f.captured(t)
	super := f.actor(t, "super_admin")
	s := db.NewAnnouncementStore(f.pool, f.accounts, f.store)
	scope := announcements.Scope{Kind: "batch", ID: f.request.BatchID}
	draft, err := s.Change(f.ctx, super, announcements.Change{Kind: "create", Key: uuid.NewString(), Scope: scope, Title: "Private", Body: "Private details"})
	if err != nil {
		t.Fatal(err)
	}
	pub, err := s.Change(f.ctx, super, announcements.Change{Kind: "publish", Category: "operational", Key: uuid.NewString(), ID: draft.ID, Scope: scope, ExpectedRevision: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.checkout_orders SET merchant_context='other:test' WHERE id=$1", o.Order.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Notice(f.ctx, f.session, pub.Publication.EventID); err == nil || n.Body != "" {
		t.Fatal("merchant drift notice", n, err)
	}
	if n, err := s.AuthorizeDelivery(f.ctx, pub.Publication.EventID, f.session.Account.ID); err == nil || n.Body != "" {
		t.Fatal("merchant drift delivery", n, err)
	}
}

func TestDisposableAnnouncementsPublicationRollback(t *testing.T) {
	f := newFinanceFixture(t)
	f.captured(t)
	super := f.actor(t, "super_admin")
	s := db.NewAnnouncementStore(f.pool, f.accounts, f.store)
	scope := announcements.Scope{Kind: "batch", ID: f.request.BatchID}
	draft, err := s.Change(f.ctx, super, announcements.Change{Kind: "create", Key: uuid.NewString(), Scope: scope, Title: "Notice", Body: "Atomic publication"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.owner.Exec(f.ctx, `CREATE FUNCTION app.t10_reject_outbox() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'controlled outbox failure'; END $$; CREATE TRIGGER t10_reject_outbox BEFORE INSERT ON app.announcement_outbox FOR EACH ROW EXECUTE FUNCTION app.t10_reject_outbox()`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, e := f.owner.Exec(f.ctx, "DROP TRIGGER t10_reject_outbox ON app.announcement_outbox; DROP FUNCTION app.t10_reject_outbox()"); e != nil {
			t.Error(e)
		}
	})
	key := uuid.NewString()
	if _, err = s.Change(f.ctx, super, announcements.Change{Kind: "publish", Category: "operational", Key: key, ID: draft.ID, Scope: scope, ExpectedRevision: 1}); err == nil {
		t.Fatal("injected failure ignored")
	}
	for _, table := range []string{"announcement_publications", "announcement_recipients", "announcement_recipient_batches", "announcement_outbox"} {
		var n int
		if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app."+table).Scan(&n); err != nil || n != 0 {
			t.Fatal("partial publication persisted", table, n, err)
		}
	}
	var n int
	if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.announcement_commands WHERE command_key=$1", key).Scan(&n); err != nil || n != 0 {
		t.Fatal("failed command recorded success", n, err)
	}
}
