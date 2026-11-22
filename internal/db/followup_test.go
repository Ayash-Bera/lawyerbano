package db_test

import (
	"errors"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/followup"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/google/uuid"
	"testing"
	"time"
)

func followupQuery() followup.Query {
	return followup.Query{Scope: followup.Scope{Kind: "platform"}, Limit: 100}
}
func TestDisposableFollowupCaptureChangesClassification(t *testing.T) {
	f := newFinanceFixture(t)
	staff := f.actor(t, "admin")
	s := db.NewFollowupStore(f.pool, f.accounts, f.store)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=false"); err != nil {
		t.Fatal(err)
	}
	p, err := s.Leads(f.ctx, staff, followupQuery())
	if err != nil || len(p.Leads) != 1 || p.Leads[0].State != "no_captured_purchase" {
		t.Fatalf("initial leads %+v %v", p, err)
	}
	o := f.order(t)
	p, err = s.Leads(f.ctx, staff, followupQuery())
	if err != nil || len(p.Leads) != 1 || p.Leads[0].State != "pending" {
		t.Fatalf("pending %+v %v", p, err)
	}
	f.associate(t, o)
	if err = f.store.Observe(f.ctx, o.Order.ID, capturedObservation(o)); err != nil {
		t.Fatal(err)
	}
	p, err = s.Leads(f.ctx, staff, followupQuery())
	if err != nil || len(p.Leads) != 0 {
		t.Fatalf("captured still lead %+v %v", p, err)
	}
	purchases, err := s.Purchases(f.ctx, staff, followupQuery())
	if err != nil || len(purchases.Purchases) != 1 || purchases.Purchases[0].State != "captured" || purchases.Purchases[0].CapturedPaise == nil {
		t.Fatalf("purchase %+v %v", purchases, err)
	}
	if _, err = s.Leads(f.ctx, f.session, followupQuery()); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("student list", err)
	}
	if _, err = s.CreateExport(f.ctx, staff, uuid.NewString(), followup.ExportRequest{Query: followupQuery()}); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("read permission exported", err)
	}
}

func followupGrant(t *testing.T, f financeFixture, super, staff identity.Session, scope models.Scope) string {
	t.Helper()
	a, _, err := f.accounts.AccountView(f.ctx, staff)
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	_, err = f.accounts.Change(f.ctx, super, models.SecurityChange{OperationID: id, TargetID: a.ID, Kind: "grant", Action: "contacts.export", Scope: scope, ExpectedRevision: a.Revision, Reason: "Scoped contact export"})
	if err != nil {
		t.Fatal(err)
	}
	return id
}
func TestDisposableFollowupExportScopeReplayAndRevocation(t *testing.T) {
	f := newFinanceFixture(t)
	super := f.actor(t, "super_admin")
	staff := f.actor(t, "admin")
	f.order(t)
	s := db.NewFollowupStore(f.pool, f.accounts, f.store)
	grant := followupGrant(t, f, super, staff, models.Scope{Kind: "batch", ID: f.request.BatchID})
	q := followupQuery()
	q.Scope = followup.Scope{Kind: "batch", ID: f.request.BatchID}
	in := followup.ExportRequest{Query: q}
	key := uuid.NewString()
	e, err := s.CreateExport(f.ctx, staff, key, in)
	if err != nil || e.RowCount != 1 || e.Revision != 1 {
		t.Fatal("scoped export", e, err)
	}
	replay, err := s.CreateExport(f.ctx, staff, key, in)
	if err != nil || replay.ID != e.ID || replay.SHA256 != e.SHA256 {
		t.Fatal("export replay", replay, err)
	}
	d, err := s.Download(f.ctx, staff, e.ID)
	if err != nil || d.Content == "" || d.Filename != "contacts-"+e.ID+".csv" {
		t.Fatal("download", d.Filename, err)
	}
	if _, err = s.Download(f.ctx, super, e.ID); !errors.Is(err, followup.ErrNotFound) {
		t.Fatal("foreign export", err)
	}
	in.Query.Q = "changed"
	if _, err = s.CreateExport(f.ctx, staff, key, in); !errors.Is(err, followup.ErrConflict) {
		t.Fatal("key mismatch", err)
	}
	in.Query = followupQuery()
	if _, err = s.CreateExport(f.ctx, staff, uuid.NewString(), in); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("scope expanded", err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.permission_grants SET revoked_at=clock_timestamp() WHERE id=$1", grant); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Download(f.ctx, staff, e.ID); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("revoked download", err)
	}
	if _, err = s.CreateExport(f.ctx, staff, key, followup.ExportRequest{Query: q}); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("replay after revoke", err)
	}
}
func TestDisposableFollowupConcurrentExportGrantLoss(t *testing.T) {
	f := newFinanceFixture(t)
	super := f.actor(t, "super_admin")
	staff := f.actor(t, "admin")
	f.order(t)
	grant := followupGrant(t, f, super, staff, models.Scope{Kind: "platform"})
	journal := &learningBlockedJournal{EvidenceJournal: f.journal, entered: make(chan struct{}), release: make(chan struct{})}
	s := db.NewFollowupStore(f.pool, f.accounts, db.NewPaymentStore(f.pool, f.accounts, journal, db.PaymentOptions{MerchantContext: "acc_test:test"}))
	done := make(chan error, 1)
	go func() {
		_, err := s.CreateExport(f.ctx, staff, uuid.NewString(), followup.ExportRequest{Query: followupQuery()})
		done <- err
	}()
	select {
	case <-journal.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("proof wait not reached")
	}
	_, err := f.owner.Exec(f.ctx, "UPDATE app.permission_grants SET revoked_at=clock_timestamp() WHERE id=$1", grant)
	close(journal.release)
	if err != nil {
		t.Fatal(err)
	}
	if err = <-done; !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("concurrent grant loss", err)
	}
}
func TestDisposableFollowupEventRedactionAndOwnReadRevision(t *testing.T) {
	f := newFinanceFixture(t)
	super := f.actor(t, "super_admin")
	other := f.actor(t, "super_admin")
	admin := f.actor(t, "admin")
	f.captured(t)
	s := db.NewFollowupStore(f.pool, f.accounts, f.store)
	q := followupQuery()
	q.Type = "outbox_intent"
	p, err := s.Events(f.ctx, super, q)
	if err != nil || len(p.Events) != 2 || p.Unread != 2 {
		t.Fatal("outbox intent", p, err)
	}
	e := p.Events[0]
	if e.State != "pending_delivery" || e.Summary == "" {
		t.Fatal("unobserved delivery claimed", e)
	}
	in := followup.ReadRequest{Query: q, EventID: e.ID, Version: e.Version, ExpectedRevision: 0, Read: true}
	key := uuid.NewString()
	read, err := s.MarkRead(f.ctx, super, key, in)
	if err != nil || !read.Read || read.Revision != 1 {
		t.Fatal("read marker", read, err)
	}
	again, err := s.MarkRead(f.ctx, super, key, in)
	if err != nil || again != read {
		t.Fatal("read replay", again, err)
	}
	if _, err = s.MarkRead(f.ctx, super, uuid.NewString(), in); !errors.Is(err, followup.ErrConflict) {
		t.Fatal("stale read revision", err)
	}
	p, err = s.Events(f.ctx, other, q)
	if err != nil || p.Unread != 2 {
		t.Fatal("foreign read state", p, err)
	}
	q.Unread = true
	p, err = s.Events(f.ctx, super, q)
	if err != nil || len(p.Events) != 1 || p.Unread != 1 {
		t.Fatal("unread filter", p, err)
	}
	if _, err = s.Events(f.ctx, admin, q); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("admin event expansion", err)
	}
}

func TestDisposableFollowupCallbackDoesNotLinkAccount(t *testing.T) {
	f := newFinanceFixture(t)
	staff := f.actor(t, "super_admin")
	s := db.NewFollowupStore(f.pool, f.accounts, f.store)
	f.captured(t)
	id := uuid.NewString()
	if _, err := f.owner.Exec(f.ctx, "INSERT INTO app.callback_requests(id,name,phone,email) SELECT $1,name,phone,email FROM app.accounts WHERE id=$2", id, f.session.Account.ID); err != nil {
		t.Fatal(err)
	}
	p, err := s.Leads(f.ctx, staff, followupQuery())
	if err != nil || len(p.Leads) != 1 || p.Leads[0].State != "callback_interest" || p.Leads[0].SourceID != "callback:"+id {
		t.Fatalf("callback %+v %v", p, err)
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.accounts SET phone='' WHERE id=$1", f.session.Account.ID); err != nil {
		t.Fatal(err)
	}
	p, err = s.Leads(f.ctx, staff, followupQuery())
	if err != nil || len(p.Leads) != 1 {
		t.Fatal("incomplete account included", p, err)
	}
}

func TestDisposableFollowupUnknownProofIsNotUnpaid(t *testing.T) {
	f := newFinanceFixture(t)
	staff := f.actor(t, "admin")
	s := db.NewFollowupStore(f.pool, f.accounts, f.store)
	f.captured(t)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.financial_operations SET state='applied' WHERE kind='payment_observe'"); err != nil {
		t.Fatal(err)
	}
	p, err := s.Leads(f.ctx, staff, followupQuery())
	if err != nil || len(p.Leads) != 1 || p.Leads[0].State != "unknown" || p.FinanceProof != "unverified" {
		t.Fatalf("unverified %+v %v", p, err)
	}
}

func TestDisposableFollowupOutboxReceiptBinding(t *testing.T) {
	f := newFinanceFixture(t)
	super := f.actor(t, "super_admin")
	f.captured(t)
	s := db.NewFollowupStore(f.pool, f.accounts, f.store)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.purchase_outbox SET id=$1 WHERE kind='purchase_notification'", uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	q := followupQuery()
	q.Type = "outbox_intent"
	if _, err := s.Events(f.ctx, super, q); !errors.Is(err, followup.ErrUnavailable) {
		t.Fatal("outbox identity detached from receipt was accepted", err)
	}
}

func TestDisposableFollowupExportBoundRollsBack(t *testing.T) {
	f := newFinanceFixture(t)
	super := f.actor(t, "super_admin")
	f.captured(t)
	if _, e := f.owner.Exec(f.ctx, `INSERT INTO app.callback_requests(id,name,phone,email) SELECT gen_random_uuid(),'Local contact','+919999999999','' FROM generate_series(1,501)`); e != nil {
		t.Fatal(e)
	}
	s := db.NewFollowupStore(f.pool, f.accounts, f.store)
	key := uuid.NewString()
	if _, e := s.CreateExport(f.ctx, super, key, followup.ExportRequest{Query: followupQuery()}); !errors.Is(e, followup.ErrLimit) {
		t.Fatal("oversized export accepted", e)
	}
	if _, e := s.Export(f.ctx, super, key); !errors.Is(e, followup.ErrNotFound) {
		t.Fatal("failed export persisted", e)
	}
}

func TestDisposableFollowupEventsScopeAndConcurrentBlock(t *testing.T) {
	f := newFinanceFixture(t)
	super := f.actor(t, "super_admin")
	f.captured(t)
	foreign := announcementBatch(t, f, super, true)
	s := db.NewFollowupStore(f.pool, f.accounts, f.store)
	q := followupQuery()
	q.Type = "outbox_intent"
	q.Scope = followup.Scope{Kind: "batch", ID: foreign.request.BatchID}
	if p, e := s.Events(f.ctx, super, q); e != nil || len(p.Events) != 0 || p.Unread != 0 {
		t.Fatal("foreign filter count leak", p, e)
	}
	q.Scope.ID = f.request.BatchID
	if p, e := s.Events(f.ctx, super, q); e != nil || len(p.Events) != 2 || p.Unread != 2 {
		t.Fatal("positive event scope", p, e)
	}
	journal := &learningBlockedJournal{EvidenceJournal: f.journal, entered: make(chan struct{}), release: make(chan struct{})}
	pending := db.NewFollowupStore(f.pool, f.accounts, db.NewPaymentStore(f.pool, f.accounts, journal, db.PaymentOptions{MerchantContext: "acc_test:test"}))
	done := make(chan error, 1)
	go func() { _, e := pending.Events(f.ctx, super, q); done <- e }()
	select {
	case <-journal.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("event proof wait")
	}
	_, e := f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", super.Account.ID)
	close(journal.release)
	if e != nil {
		t.Fatal(e)
	}
	if e = <-done; e == nil {
		t.Fatal("blocked account read events")
	}
}
