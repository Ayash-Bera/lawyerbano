package db

import (
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/announcements"
	"github.com/Ayash-Bera/lawyerbano/internal/discussions"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
)

func TestDisposableDiscussionsExpiredPurchaseProof(t *testing.T) {
	f := newCapacityFixture(t)
	o := f.purchase(t, f.student)
	s := NewDiscussionStore(f.store.pool, f.store.accounts, f.pay)
	a := NewAnnouncementStore(f.store.pool, f.store.accounts, f.pay)
	c := discussions.Change{Kind: "ask", Key: uuid.NewString(), BatchID: f.batch, Title: "Current purchase", Body: "Private question"}
	q, err := s.Change(f.ctx, f.student, c)
	if err != nil {
		t.Fatal("current positive", err)
	}
	scope := announcements.Scope{Kind: "batch", ID: f.batch}
	d, err := a.Change(f.ctx, f.session, announcements.Change{Kind: "create", Key: uuid.NewString(), Scope: scope, Title: "Notice", Body: "Private notice"})
	if err != nil {
		t.Fatal(err)
	}
	p, err := a.Change(f.ctx, f.session, announcements.Change{Kind: "publish", Category: "operational", Key: uuid.NewString(), ID: d.ID, Scope: scope, ExpectedRevision: 1})
	if err != nil {
		t.Fatal(err)
	}
	expired := f.historicalPurchase(t, o.Order.ID, time.Now().UTC().AddDate(-6, 0, 0).Truncate(time.Microsecond))
	if !expired.Before(time.Now()) {
		t.Fatal("historical term fixture")
	}
	if _, err = s.Change(f.ctx, f.student, c); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("expired replay", err)
	}
	if v, e := s.Question(f.ctx, f.student, f.batch, q.QuestionID); !errors.Is(e, identity.ErrForbidden) || v.Body != "" {
		t.Fatal("expired direct question", v, e)
	}
	if v, e := a.AuthorizeDelivery(f.ctx, p.Publication.EventID, f.student.Account.ID); e == nil || v.Body != "" {
		t.Fatal("expired delivery", v, e)
	}
}

func TestDisposableDiscussionsClassSubstituteIsNotBatchInstructor(t *testing.T) {
	f := newCapacityFixture(t)
	f.purchase(t, f.student)
	substitute := scheduleSession(t, f.scheduleFixture, "instructor")
	scheduleReadyHost(t, f.liveTestFixture, substitute.Account.ID, "t10-substitute")
	f.assign(t, substitute.Account.ID, f.start.Add(-3*time.Hour), f.start.Add(24*time.Hour))
	c := f.change(f.start.Add(2 * time.Hour))
	c.Proposal.SubstituteID = &substitute.Account.ID
	scheduleConfirm(t, f.scheduleFixture, c)
	class, err := f.store.StaffClass(f.ctx, f.session, c.OperationID)
	if err != nil || class.SubstituteID == nil || *class.SubstituteID != substitute.Account.ID {
		t.Fatal("class substitute positive", class, err)
	}
	s := NewDiscussionStore(f.store.pool, f.store.accounts, f.pay)
	q, err := s.Change(f.ctx, f.student, discussions.Change{Kind: "ask", Key: uuid.NewString(), BatchID: f.batch, Title: "Question", Body: "Batch question"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Question(f.ctx, substitute, f.batch, q.QuestionID); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("class-only substitute read batch question", err)
	}
	if _, err = s.Change(f.ctx, substitute, discussions.Change{Kind: "reply", Key: uuid.NewString(), BatchID: f.batch, QuestionID: q.QuestionID, ExpectedRevision: 1, Body: "Class-only reply"}); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("class-only substitute replied", err)
	}
}
