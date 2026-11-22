package db_test

import (
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/announcements"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/discussions"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
)

func TestDisposableAnnouncementsAuthoringScopes(t *testing.T) {
	f := newFinanceFixture(t)
	f.captured(t)
	super, admin := f.actor(t, "super_admin"), f.actor(t, "admin")
	s := db.NewAnnouncementStore(f.pool, f.accounts, f.store)
	q := discussions.Query{Limit: 20}
	for _, kind := range []string{"platform", "course", "batch"} {
		p, e := s.Scopes(f.ctx, admin, kind, q)
		if e != nil || len(p.Items) != 0 {
			t.Fatal("ungranted admin scope leak", kind, p, e)
		}
		p, e = s.Scopes(f.ctx, super, kind, q)
		if e != nil || len(p.Items) != 1 {
			t.Fatal("super current choices", kind, p, e)
		}
	}
	grant := announcementGrant(t, f, super, admin, models.Scope{Kind: "batch", ID: f.request.BatchID})
	p, e := s.Scopes(f.ctx, admin, "batch", q)
	if e != nil || len(p.Items) != 1 || p.Items[0].Scope.ID != f.request.BatchID || p.Items[0].Label == "" {
		t.Fatal("batch grant choices", p, e)
	}
	for _, kind := range []string{"platform", "course"} {
		p, e = s.Scopes(f.ctx, admin, kind, q)
		if e != nil || len(p.Items) != 0 {
			t.Fatal("batch grant expanded", kind, p, e)
		}
	}
	for _, actor := range []identity.Session{f.session, f.actor(t, "instructor")} {
		if _, e = s.Scopes(f.ctx, actor, "batch", q); !errors.Is(e, identity.ErrForbidden) {
			t.Fatal("read role became publication permission", e)
		}
	}
	journal := &learningBlockedJournal{EvidenceJournal: f.journal, entered: make(chan struct{}), release: make(chan struct{})}
	pending := db.NewAnnouncementStore(f.pool, f.accounts, db.NewPaymentStore(f.pool, f.accounts, journal, db.PaymentOptions{MerchantContext: "acc_test:test"}))
	done := make(chan error, 1)
	go func() {
		p, e := pending.Scopes(f.ctx, admin, "batch", q)
		if e == nil && len(p.Items) != 0 {
			e = errors.New("revoked scope returned")
		}
		done <- e
	}()
	select {
	case <-journal.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("scope proof wait")
	}
	_, e = f.owner.Exec(f.ctx, "UPDATE app.permission_grants SET revoked_at=clock_timestamp() WHERE id=$1", grant)
	close(journal.release)
	if e != nil {
		t.Fatal(e)
	}
	if e = <-done; e != nil {
		t.Fatal("current revoke", e)
	}
}

func TestDisposableAnnouncementsAuthoringSessionExpiry(t *testing.T) {
	f := newFinanceFixture(t)
	f.captured(t)
	super := f.actor(t, "super_admin")
	s := db.NewAnnouncementStore(f.pool, f.accounts, f.store)
	q := discussions.Query{Limit: 20}
	if p, e := s.Scopes(f.ctx, super, "batch", q); e != nil || len(p.Items) != 1 {
		t.Fatal("current session positive control", p, e)
	}
	if _, e := f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET access_expires_at=clock_timestamp()-interval '1 second' WHERE id=$1", super.ID); e != nil {
		t.Fatal(e)
	}
	if p, e := s.Scopes(f.ctx, super, "batch", q); !errors.Is(e, identity.ErrSessionStale) || len(p.Items) != 0 {
		t.Fatal("expired session scope leak", p, e)
	}
}

func TestDisposableAnnouncementsAuthoringScopeProof(t *testing.T) {
	f := newFinanceFixture(t)
	f.captured(t)
	super, admin := f.actor(t, "super_admin"), f.actor(t, "admin")
	s := db.NewAnnouncementStore(f.pool, f.accounts, f.store)
	q := discussions.Query{Limit: 1}
	second := announcementBatch(t, f, super, false)
	foreign := announcementBatch(t, f, super, true)
	var course string
	if e := f.pool.QueryRow(f.ctx, "SELECT course_id FROM app.batches WHERE id=$1", f.request.BatchID).Scan(&course); e != nil {
		t.Fatal(e)
	}
	grant := announcementGrant(t, f, super, admin, models.Scope{Kind: "course", ID: course})
	seen := map[string]bool{}
	for {
		p, e := s.Scopes(f.ctx, admin, "batch", q)
		if e != nil || len(p.Items) != 1 {
			t.Fatal("paged course choices", p, e)
		}
		seen[p.Items[0].Scope.ID] = true
		if p.NextCursor == nil {
			break
		}
		q.After = *p.NextCursor
	}
	if len(seen) != 2 || !seen[f.request.BatchID] || !seen[second.request.BatchID] || seen[foreign.request.BatchID] {
		t.Fatal("foreign course or missing batch", seen)
	}
	var foreignCourse string
	if e := f.pool.QueryRow(f.ctx, "SELECT course_id FROM app.batches WHERE id=$1", foreign.request.BatchID).Scan(&foreignCourse); e != nil {
		t.Fatal(e)
	}
	if _, e := f.owner.Exec(f.ctx, "UPDATE app.permission_grants SET resource_id=$2 WHERE id=$1", grant, foreignCourse); e != nil {
		t.Fatal(e)
	}
	// A tampered grant must not become authority merely because its scope matches a query.
	if p, e := s.Scopes(f.ctx, admin, "course", discussions.Query{Limit: 20}); !errors.Is(e, identity.ErrRecoveryUnavailable) || len(p.Items) != 0 {
		t.Fatal("tampered grant exposed scope", p, e)
	}
	if _, e := f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", admin.Account.ID); e != nil {
		t.Fatal(e)
	}
	if _, e := s.Scopes(f.ctx, admin, "batch", discussions.Query{Limit: 20}); e == nil {
		t.Fatal("blocked author received choices")
	}
	if _, e := s.Scopes(f.ctx, super, "class", discussions.Query{Limit: 20}); !errors.Is(e, announcements.ErrValidation) {
		t.Fatal("unknown scope kind", e)
	}
}

func TestDisposableAnnouncementsAuthoringCurrentGrantorAndRole(t *testing.T) {
	f := newFinanceFixture(t)
	f.captured(t)
	super, admin, instructor := f.actor(t, "super_admin"), f.actor(t, "admin"), f.actor(t, "instructor")
	discussionAssign(t, f, super, instructor, "batch")
	s := db.NewAnnouncementStore(f.pool, f.accounts, f.store)
	q := discussions.Query{Limit: 20}
	if _, e := s.Scopes(f.ctx, instructor, "batch", q); !errors.Is(e, identity.ErrForbidden) {
		t.Fatal("assigned reader became publisher", e)
	}
	announcementGrant(t, f, super, admin, models.Scope{Kind: "platform"})
	for _, kind := range []string{"platform", "course", "batch"} {
		p, e := s.Scopes(f.ctx, admin, kind, q)
		if e != nil || len(p.Items) != 1 {
			t.Fatal("platform publication grant", kind, p, e)
		}
	}
	if _, e := f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", super.Account.ID); e != nil {
		t.Fatal(e)
	}
	for _, kind := range []string{"platform", "course", "batch"} {
		p, e := s.Scopes(f.ctx, admin, kind, q)
		if e != nil || len(p.Items) != 0 {
			t.Fatal("inactive grantor exposed choices", kind, p, e)
		}
	}
	if _, e := f.owner.Exec(f.ctx, "UPDATE app.accounts SET role='student' WHERE id=$1", admin.Account.ID); e != nil {
		t.Fatal(e)
	}
	if _, e := s.Scopes(f.ctx, admin, "batch", q); e == nil {
		t.Fatal("stale staff role listed scopes")
	}
}
