package db_test

import (
	"errors"
	"os"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/discussions"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestDisposableDiscussionsSchema(t *testing.T) {
	f := newFinanceFixture(t)
	for _, table := range []string{"discussion_questions", "discussion_replies", "discussion_history", "discussion_commands", "announcements", "announcement_revisions", "announcement_publications", "announcement_recipients", "announcement_recipient_batches", "announcement_outbox", "announcement_commands"} {
		var enabled, forced bool
		if err := f.owner.QueryRow(f.ctx, "SELECT relrowsecurity,relforcerowsecurity FROM pg_class WHERE oid=$1::regclass", "app."+table).Scan(&enabled, &forced); err != nil || !enabled || !forced {
			t.Fatal("private product table requires enabled and forced RLS", table, err)
		}
		if _, err := f.pool.Exec(f.ctx, "DELETE FROM app."+table); err == nil {
			t.Fatal("runtime may erase evidence", table)
		}
	}
	for _, table := range []string{"discussion_history", "discussion_commands", "announcement_revisions", "announcement_publications", "announcement_recipients", "announcement_recipient_batches", "announcement_outbox", "announcement_commands"} {
		if _, err := f.pool.Exec(f.ctx, "UPDATE app."+table+" SET created_at=created_at"); err == nil {
			t.Fatal("runtime may rewrite immutable evidence", table)
		}
	}
}

func TestDisposableDiscussionsCompositeConstraintsAndMigrationReversal(t *testing.T) {
	f := newFinanceFixture(t)
	f.captured(t)
	s := db.NewDiscussionStore(f.pool, f.accounts, f.store)
	q, err := s.Change(f.ctx, f.session, discussions.Change{Kind: "ask", Key: uuid.NewString(), BatchID: f.request.BatchID, Title: "Question", Body: "Body"})
	if err != nil {
		t.Fatal(err)
	}
	other := uuid.NewString()
	if _, err = f.owner.Exec(f.ctx, `INSERT INTO app.batches(id,course_id,title,starts_at,sales_open_at,sales_close_at,published,schedule_disclosure,schedule_approval_ref,policy_version_id) SELECT $1,course_id,'Other batch',starts_at,sales_open_at,sales_close_at,true,schedule_disclosure,schedule_approval_ref,policy_version_id FROM app.batches WHERE id=$2`, other, f.request.BatchID); err != nil {
		t.Fatal(err)
	}
	if _, err = f.pool.Exec(f.ctx, "INSERT INTO app.discussion_replies(id,question_id,batch_id,author_id,body) VALUES($1,$2,$3,$4,'Wrong batch')", uuid.NewString(), q.QuestionID, other, f.session.Account.ID); err == nil {
		t.Fatal("cross-batch reply composite constraint missing")
	}
	if _, err = f.pool.Exec(f.ctx, "INSERT INTO app.announcement_outbox(event_id,account_id) VALUES($1,$2)", uuid.NewString(), f.session.Account.ID); err == nil {
		t.Fatal("outbox admitted without snapshot")
	}
	for _, table := range []string{"discussion_history", "announcement_revisions"} {
		if result, e := f.owner.Exec(f.ctx, "UPDATE app."+table+" SET created_at=clock_timestamp()"); e != nil || result.RowsAffected() != 0 {
			t.Fatal("owner bypassed forced RLS", table, e)
		}
	}
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	for _, name := range []string{"000049_announcement_delivery.down.sql", "000034_notifications.down.sql", "000033_announcement_category.down.sql", "000030_announcements.down.sql", "000029_discussions.down.sql", "000029_discussions.up.sql", "000030_announcements.up.sql", "000033_announcement_category.up.sql", "000034_notifications.up.sql", "000049_announcement_delivery.up.sql"} {
		body, e := os.ReadFile("migrations/" + name)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = tx.Exec(f.ctx, string(body)); e != nil {
			t.Fatal("migration reversal", name, e)
		}
	}
	if err = tx.Rollback(f.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Question(f.ctx, f.session, f.request.BatchID, q.QuestionID); err != nil {
		t.Fatal("rollback lost original data", err)
	}
}

func TestDisposableDiscussionsImmutableIdentityPrivileges(t *testing.T) {
	f := newFinanceFixture(t)
	f.captured(t)
	super := f.actor(t, "super_admin")
	s := db.NewDiscussionStore(f.pool, f.accounts, f.store)
	q, err := s.Change(f.ctx, f.session, discussions.Change{Kind: "ask", Key: uuid.NewString(), BatchID: f.request.BatchID, Title: "Identity", Body: "Evidence"})
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.Change(f.ctx, super, discussions.Change{Kind: "reply", Key: uuid.NewString(), BatchID: f.request.BatchID, QuestionID: q.QuestionID, ExpectedRevision: 1, Body: "Reply"})
	if err != nil {
		t.Fatal(err)
	}
	for table, columns := range map[string][]string{"discussion_questions": {"id", "batch_id", "owner_id", "created_at"}, "discussion_replies": {"id", "question_id", "batch_id", "author_id", "created_at"}} {
		for _, column := range columns {
			t.Run(table+"/"+column, func(t *testing.T) {
				_, e := f.pool.Exec(f.ctx, "UPDATE app."+table+" SET "+column+"="+column)
				var pgerr *pgconn.PgError
				if !errors.As(e, &pgerr) || pgerr.Code != "42501" {
					t.Fatalf("immutable column privilege not denied: %v", e)
				}
			})
		}
		var runtimeCount, ownerCount int
		if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app."+table).Scan(&runtimeCount); err != nil || runtimeCount != 1 {
			t.Fatal("runtime positive read", table, runtimeCount, err)
		}
		if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app."+table).Scan(&ownerCount); err != nil || ownerCount != 0 {
			t.Fatal("table owner bypass", table, ownerCount, err)
		}
	}
	v, err := s.Question(f.ctx, f.session, f.request.BatchID, q.QuestionID)
	if err != nil || v.OwnerID != f.session.Account.ID || v.Revision != r.Revision {
		t.Fatal("identity drift", v, err)
	}
	h, err := s.History(f.ctx, super, f.request.BatchID, q.QuestionID, discussions.Query{Limit: 20})
	if err != nil || len(h.Items) != 2 {
		t.Fatal("history drift", h, err)
	}
}
