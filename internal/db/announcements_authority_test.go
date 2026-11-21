package db_test

import (
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/announcements"
	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/discussions"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/google/uuid"
)

func announcementGrant(t *testing.T, f financeFixture, super, admin identity.Session, scope models.Scope) string {
	t.Helper()
	a, _, err := f.accounts.AccountView(f.ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	_, err = f.accounts.Change(f.ctx, super, models.SecurityChange{OperationID: id, TargetID: a.ID, Kind: "grant", Action: "announcement.publish", Scope: scope, ExpectedRevision: a.Revision, Reason: "Local publication grant"})
	if err != nil {
		t.Fatal(err)
	}
	return id
}
func TestDisposableAnnouncementsScopedGrantAndLoss(t *testing.T) {
	f := newFinanceFixture(t)
	f.captured(t)
	super := f.actor(t, "super_admin")
	admin := f.actor(t, "admin")
	s := db.NewAnnouncementStore(f.pool, f.accounts, f.store)
	grant := announcementGrant(t, f, super, admin, models.Scope{Kind: "batch", ID: f.request.BatchID})
	var course string
	if err := f.pool.QueryRow(f.ctx, "SELECT course_id FROM app.batches WHERE id=$1", f.request.BatchID).Scan(&course); err != nil {
		t.Fatal(err)
	}
	for _, scope := range []announcements.Scope{{Kind: "platform"}, {Kind: "course", ID: course}, {Kind: "batch", ID: uuid.NewString()}} {
		if _, err := s.Change(f.ctx, admin, announcements.Change{Kind: "create", Key: uuid.NewString(), Scope: scope, Title: "Scope", Body: "Scope"}); err == nil {
			t.Fatal("narrow grant expanded", scope)
		}
	}
	c := announcements.Change{Kind: "create", Key: uuid.NewString(), Scope: announcements.Scope{Kind: "batch", ID: f.request.BatchID}, Title: "Allowed", Body: "Batch only"}
	draft, err := s.Change(f.ctx, admin, c)
	if err != nil {
		t.Fatal("scoped positive", err)
	}
	publish := announcements.Change{Kind: "publish", Category: "operational", Key: uuid.NewString(), ID: draft.ID, Scope: c.Scope, ExpectedRevision: 1}
	journal := &learningBlockedJournal{EvidenceJournal: f.journal, entered: make(chan struct{}), release: make(chan struct{})}
	pending := db.NewAnnouncementStore(f.pool, f.accounts, db.NewPaymentStore(f.pool, f.accounts, journal, db.PaymentOptions{MerchantContext: "acc_test:test"}))
	done := make(chan error, 1)
	go func() { _, e := pending.Change(f.ctx, admin, publish); done <- e }()
	select {
	case <-journal.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("proof wait not reached")
	}
	_, err = f.owner.Exec(f.ctx, "UPDATE app.permission_grants SET revoked_at=clock_timestamp() WHERE id=$1", grant)
	close(journal.release)
	if err != nil {
		t.Fatal(err)
	}
	if err = <-done; !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("grant revoked during proof admitted", err)
	}
	if _, err = s.Change(f.ctx, admin, c); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("old successful command bypassed lost grant", err)
	}
	if _, err = s.History(f.ctx, admin, draft.ID, discussions.Query{Limit: 20}); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("history after grant loss", err)
	}
	var n int
	if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.announcement_publications").Scan(&n); err != nil || n != 0 {
		t.Fatal("failed publish left snapshot", n, err)
	}
}

func announcementCapture(t *testing.T, f financeFixture) {
	t.Helper()
	q, err := f.store.CreateQuote(f.ctx, f.session, uuid.NewString(), f.request)
	if err != nil {
		t.Fatal("quote", err)
	}
	o, _, err := f.store.PrepareOrder(f.ctx, f.session, uuid.NewString(), checkout.CreateRequest{QuoteID: q.ID, AcceptTerms: true})
	if err != nil {
		t.Fatal("prepare", err)
	}
	if ok, e := f.store.ClaimDispatch(f.ctx, f.session, o.Order.ID); e != nil || !ok {
		t.Fatal("claim", ok, e)
	}
	v := capturedObservation(o)
	v.Order.ID = "order_" + uuid.NewString()
	v.Payment.OrderID = v.Order.ID
	v.Payment.ID = "pay_" + uuid.NewString()
	if err = f.store.Associate(f.ctx, o.Order.ID, v.Order); err != nil {
		t.Fatal("associate", err)
	}
	if err = f.store.Observe(f.ctx, o.Order.ID, v); err != nil {
		t.Fatal("capture", err)
	}
}
func announcementBatch(t *testing.T, f financeFixture, super identity.Session, foreign bool) financeFixture {
	t.Helper()
	out := f
	batch := uuid.NewString()
	var course string
	if err := f.pool.QueryRow(f.ctx, "SELECT course_id FROM app.batches WHERE id=$1", f.request.BatchID).Scan(&course); err != nil {
		t.Fatal(err)
	}
	policy := f.request.PolicyVersionID
	if foreign {
		course = uuid.NewString()
		if _, err := f.owner.Exec(f.ctx, "INSERT INTO app.courses(id,slug,title,summary,description,published,content_approval_ref) VALUES($1,$2,'Other course','Summary','Description',true,'test-only')", course, course); err != nil {
			t.Fatal(err)
		}
		p, err := f.accounts.CatalogueChange(f.ctx, super, catalog.Change{OperationID: uuid.NewString(), Kind: "policy_create", CourseID: course, ExpectedRevision: 1, Reason: "Local policy", Policy: catalog.PolicyVersion{Terms: "Refund terms", ApprovalRef: "test-only"}})
		if err != nil {
			t.Fatal(err)
		}
		policy = p.ResourceID
	}
	if _, err := f.owner.Exec(f.ctx, `INSERT INTO app.batches(id,course_id,title,starts_at,sales_open_at,sales_close_at,published,schedule_disclosure,schedule_approval_ref,policy_version_id) SELECT $1,$3,'Another batch',starts_at,sales_open_at,sales_close_at,true,schedule_disclosure,schedule_approval_ref,$4 FROM app.batches WHERE id=$2`, batch, f.request.BatchID, course, policy); err != nil {
		t.Fatal(err)
	}
	p, err := f.accounts.CatalogueChange(f.ctx, super, catalog.Change{OperationID: uuid.NewString(), Kind: "price_create", BatchID: batch, ExpectedRevision: 1, Reason: "Local price", Price: catalog.PriceVersion{TotalPaise: 11800, Currency: "INR", TaxInclusive: true, TaxApprovalRef: "test-only"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.batches SET price_version_id=$2 WHERE id=$1", batch, p.ResourceID); err != nil {
		t.Fatal(err)
	}
	out.request = checkout.QuoteRequest{BatchID: batch, PriceVersionID: p.ResourceID, PolicyVersionID: policy}
	out.tax(t)
	discussionAssign(t, out, super, f.actor(t, "instructor"), "batch")
	return out
}
func TestDisposableAnnouncementsCourseAudienceAndDelivery(t *testing.T) {
	f := newFinanceFixture(t)
	f.captured(t)
	super := f.actor(t, "super_admin")
	second := announcementBatch(t, f, super, false)
	announcementCapture(t, second)
	foreign := announcementBatch(t, f, super, true)
	foreign.session = f.actor(t, "student")
	announcementCapture(t, foreign)
	peer := f
	peer.session = f.actor(t, "student")
	announcementCapture(t, peer)
	var course string
	if err := f.pool.QueryRow(f.ctx, "SELECT course_id FROM app.batches WHERE id=$1", f.request.BatchID).Scan(&course); err != nil {
		t.Fatal(err)
	}
	s := db.NewAnnouncementStore(f.pool, f.accounts, f.store)
	scope := announcements.Scope{Kind: "course", ID: course}
	d, err := s.Change(f.ctx, super, announcements.Change{Kind: "create", Key: uuid.NewString(), Scope: scope, Title: "Course", Body: "Private course notice"})
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.Change(f.ctx, super, announcements.Change{Kind: "publish", Category: "operational", Key: uuid.NewString(), ID: d.ID, Scope: scope, ExpectedRevision: 1})
	if err != nil {
		t.Fatal(err)
	}
	if p.Publication.RecipientCount != 2 {
		t.Fatal("course recipient dedup", p)
	}
	var batches int
	if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.announcement_recipient_batches WHERE event_id=$1", p.Publication.EventID).Scan(&batches); err != nil || batches != 3 {
		t.Fatal("exact purchased batch snapshot", batches, err)
	}
	if _, err = s.Notice(f.ctx, foreign.session, p.Publication.EventID); !errors.Is(err, announcements.ErrNotFound) {
		t.Fatal("foreign course received", err)
	}
	later := f
	later.session = f.actor(t, "student")
	announcementCapture(t, later)
	if _, err = s.Notice(f.ctx, later.session, p.Publication.EventID); !errors.Is(err, announcements.ErrNotFound) {
		t.Fatal("audience expanded after publication", err)
	}
	if _, err = s.AuthorizeDelivery(f.ctx, p.Publication.EventID, f.session.Account.ID); err != nil {
		t.Fatal("delivery positive", err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.batches SET published=false WHERE course_id=$1", course); err != nil {
		t.Fatal(err)
	}
	if n, e := s.AuthorizeDelivery(f.ctx, p.Publication.EventID, f.session.Account.ID); e == nil || n.Body != "" {
		t.Fatal("lost private access delivered", n, e)
	}
	page, err := s.Notices(f.ctx, f.session, discussions.Query{Limit: 20})
	if err != nil || len(page.Items) != 0 {
		t.Fatal("lost private access list leak", page, err)
	}
}
