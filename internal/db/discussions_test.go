package db_test

import (
	"errors"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/discussions"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
)

func TestDisposableDiscussionsOwnershipModerationAndReplay(t *testing.T) {
	f := newFinanceFixture(t)
	f.captured(t)
	admin := f.actor(t, "admin")
	super := f.actor(t, "super_admin")
	other := f.actor(t, "student")
	s := db.NewDiscussionStore(f.pool, f.accounts, f.store)
	c := discussions.Change{Kind: "ask", Key: uuid.NewString(), BatchID: f.request.BatchID, Title: "Interpretation", Body: "Original private question"}
	r, err := s.Change(f.ctx, f.session, c)
	if err != nil || r.QuestionID == "" || r.Revision != 1 {
		t.Fatal("purchased learner cannot ask", r, err)
	}
	if replay, err := s.Change(f.ctx, f.session, c); err != nil || replay != r {
		t.Fatal("command replay", replay, err)
	}
	different := c
	different.Body = "Different question"
	if _, err := s.Change(f.ctx, f.session, different); !errors.Is(err, discussions.ErrConflict) {
		t.Fatal("key reuse changed body", err)
	}
	c.QuestionID = r.QuestionID
	c.Key = uuid.NewString()
	c.Kind = "edit"
	c.ExpectedRevision = 1
	c.Body = "Revised private question"
	if _, err = s.Change(f.ctx, other, c); err == nil {
		t.Fatal("foreign owner edited question")
	}
	if _, err = s.Change(f.ctx, f.session, c); err != nil {
		t.Fatal("owned edit", err)
	}
	c.Key = uuid.NewString()
	if _, err = s.Change(f.ctx, f.session, c); !errors.Is(err, discussions.ErrConflict) {
		t.Fatal("stale edit", err)
	}
	c.Kind = "reply"
	c.Title = ""
	c.Body = "Peer reply"
	c.ExpectedRevision = 2
	if _, err = s.Change(f.ctx, f.session, c); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("peer reply admitted", err)
	}
	c.Kind = "moderate"
	c.Body = ""
	c.Reason = "Contains personal information"
	c.Hidden = true
	if _, err = s.Change(f.ctx, admin, c); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("delegated moderation", err)
	}
	if _, err = s.Change(f.ctx, super, c); err != nil {
		t.Fatal("super-admin moderation", err)
	}
	if _, err = s.Question(f.ctx, f.session, c.BatchID, c.QuestionID); !errors.Is(err, discussions.ErrNotFound) {
		t.Fatal("hidden text direct ID leak", err)
	}
	page, err := s.Questions(f.ctx, f.session, c.BatchID, discussions.Query{Limit: 20})
	if err != nil || len(page.Items) != 0 {
		t.Fatal("hidden list leak", page, err)
	}
	history, err := s.History(f.ctx, super, c.BatchID, c.QuestionID, discussions.Query{Limit: 20})
	if err != nil || len(history.Items) != 3 {
		t.Fatal("evidence lost", history, err)
	}
	found := false
	for _, h := range history.Items {
		found = found || h.Body == "Original private question"
	}
	if !found {
		t.Fatal("original evidence erased")
	}
	if _, err = s.History(f.ctx, admin, c.BatchID, c.QuestionID, discussions.Query{Limit: 20}); err == nil {
		t.Fatal("moderation evidence leaked")
	}
	var n int
	if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.discussion_commands").Scan(&n); err != nil || n != 3 {
		t.Fatal("rejected mutation left commands", n, err)
	}
}

func TestDisposableDiscussionsCurrentSessionOnReplay(t *testing.T) {
	f := newFinanceFixture(t)
	f.captured(t)
	s := db.NewDiscussionStore(f.pool, f.accounts, f.store)
	c := discussions.Change{Kind: "ask", Key: uuid.NewString(), BatchID: f.request.BatchID, Title: "Question", Body: "Private text"}
	if _, err := s.Change(f.ctx, f.session, c); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET revoked=true WHERE id=$1", f.session.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Change(f.ctx, f.session, c); err == nil {
		t.Fatal("old success overrode revoked session")
	}
}
