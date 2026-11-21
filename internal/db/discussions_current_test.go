package db_test

import (
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/discussions"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
)

func TestDisposableDiscussionsHiddenReplyAndAssignmentRace(t *testing.T) {
	f := newFinanceFixture(t)
	f.captured(t)
	super := f.actor(t, "super_admin")
	instructor := f.actor(t, "instructor")
	assignment := discussionAssign(t, f, super, instructor, "batch")
	s := db.NewDiscussionStore(f.pool, f.accounts, f.store)
	ask := discussions.Change{Kind: "ask", Key: uuid.NewString(), BatchID: f.request.BatchID, Title: "Question", Body: "Question body"}
	q, err := s.Change(f.ctx, f.session, ask)
	if err != nil {
		t.Fatal(err)
	}
	reply := discussions.Change{Kind: "reply", Key: uuid.NewString(), BatchID: f.request.BatchID, QuestionID: q.QuestionID, Body: "Original reply", ExpectedRevision: 1}
	r, err := s.Change(f.ctx, instructor, reply)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Change(f.ctx, super, discussions.Change{Kind: "moderate", Key: uuid.NewString(), BatchID: f.request.BatchID, QuestionID: q.QuestionID, ReplyID: *r.ReplyID, ExpectedRevision: 2, Hidden: true, Reason: "Restricted evidence"})
	if err != nil {
		t.Fatal(err)
	}
	for _, session := range []identity.Session{f.session, instructor} {
		page, e := s.Replies(f.ctx, session, f.request.BatchID, q.QuestionID, discussions.Query{Limit: 20})
		if e != nil || len(page.Items) != 0 {
			t.Fatal("hidden reply list leak", page, e)
		}
	}
	if _, err = s.Change(f.ctx, instructor, reply); !errors.Is(err, discussions.ErrNotFound) {
		t.Fatal("hidden reply replay", err)
	}
	history, err := s.History(f.ctx, super, f.request.BatchID, q.QuestionID, discussions.Query{Limit: 1})
	if err != nil || len(history.Items) != 1 || history.NextCursor == nil {
		t.Fatal("history pagination", history, err)
	}
	journal := &learningBlockedJournal{EvidenceJournal: f.journal, entered: make(chan struct{}), release: make(chan struct{})}
	pending := db.NewDiscussionStore(f.pool, f.accounts, db.NewPaymentStore(f.pool, f.accounts, journal, db.PaymentOptions{MerchantContext: "acc_test:test"}))
	reply.Key = uuid.NewString()
	reply.ExpectedRevision = 3
	done := make(chan error, 1)
	go func() { _, e := pending.Change(f.ctx, instructor, reply); done <- e }()
	select {
	case <-journal.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("proof wait not reached")
	}
	_, err = f.owner.Exec(f.ctx, "UPDATE app.instructor_assignments SET revoked_at=clock_timestamp() WHERE id=$1", assignment)
	close(journal.release)
	if err != nil {
		t.Fatal(err)
	}
	if err = <-done; !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("assignment removed during proof admitted", err)
	}
	var n int
	if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.discussion_replies").Scan(&n); err != nil || n != 1 {
		t.Fatal("failed reply persisted", n, err)
	}
}

func TestDisposableDiscussionsSessionExpiryRollsBack(t *testing.T) {
	for _, expire := range []bool{false, true} {
		t.Run(map[bool]string{false: "current", true: "expired"}[expire], func(t *testing.T) {
			f := newFinanceFixture(t)
			f.captured(t)
			s := db.NewDiscussionStore(f.pool, f.accounts, f.store)
			if expire {
				if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET access_expires_at=clock_timestamp()+interval '1 second' WHERE id=$1", f.session.ID); err != nil {
					t.Fatal(err)
				}
			}
			blocker, err := f.owner.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer blocker.Rollback(f.ctx)
			var pid int
			if err = blocker.QueryRow(f.ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
				t.Fatal(err)
			}
			if _, err = blocker.Exec(f.ctx, "SELECT id FROM app.batches WHERE id=$1 FOR UPDATE", f.request.BatchID); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				_, e := s.Change(f.ctx, f.session, discussions.Change{Kind: "ask", Key: uuid.NewString(), BatchID: f.request.BatchID, Title: "Timed", Body: "Current authority"})
				done <- e
			}()
			waiting := false
			until := time.Now().Add(3 * time.Second)
			for !waiting && time.Now().Before(until) {
				if err = f.owner.QueryRow(f.ctx, "SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)))", pid).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if !waiting {
					time.Sleep(10 * time.Millisecond)
				}
			}
			if !waiting {
				t.Fatal("resource wait not reached")
			}
			if expire {
				time.Sleep(1100 * time.Millisecond)
			}
			if err = blocker.Rollback(f.ctx); err != nil {
				t.Fatal(err)
			}
			err = <-done
			if expire && !errors.Is(err, identity.ErrSessionStale) || !expire && err != nil {
				t.Fatal("final session check", err)
			}
			want := 1
			if expire {
				want = 0
			}
			for _, table := range []string{"discussion_questions", "discussion_history", "discussion_commands"} {
				var n int
				if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app."+table).Scan(&n); err != nil || n != want {
					t.Fatal("atomic rollback", table, n, err)
				}
			}
		})
	}
}
