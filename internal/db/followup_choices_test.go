package db_test

import (
	"errors"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/discussions"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"testing"
)

func TestDisposableFollowupCurrentScopeChoices(t *testing.T) {
	f := newFinanceFixture(t)
	f.captured(t)
	super, admin, instructor := f.actor(t, "super_admin"), f.actor(t, "admin"), f.actor(t, "instructor")
	s := db.NewFollowupStore(f.pool, f.accounts, f.store)
	q := discussions.Query{Limit: 1}
	for _, action := range []string{"read", "export", "events"} {
		p, e := s.Choices(f.ctx, super, action, "batch", q)
		if e != nil || len(p.Items) != 1 || p.Items[0].Scope.ID != f.request.BatchID || p.Items[0].Label == "" {
			t.Fatal("super scoped choice", action, p, e)
		}
	}
	if p, e := s.Choices(f.ctx, admin, "export", "batch", q); e != nil || len(p.Items) != 0 {
		t.Fatal("read became export", p, e)
	}
	if _, e := s.Choices(f.ctx, admin, "events", "batch", q); !errors.Is(e, identity.ErrForbidden) {
		t.Fatal("admin event rights", e)
	}
	grant := followupGrant(t, f, super, instructor, models.Scope{Kind: "batch", ID: f.request.BatchID})
	if p, e := s.Choices(f.ctx, instructor, "export", "batch", q); e != nil || len(p.Items) != 1 {
		t.Fatal("scoped export choice", p, e)
	}
	if p, e := s.Choices(f.ctx, instructor, "export", "course", q); e != nil || len(p.Items) != 0 {
		t.Fatal("narrow grant expanded", p, e)
	}
	if _, e := s.Choices(f.ctx, instructor, "read", "batch", q); !errors.Is(e, identity.ErrForbidden) {
		t.Fatal("export became read", e)
	}
	second := announcementBatch(t, f, super, false)
	p, e := s.Choices(f.ctx, admin, "read", "batch", q)
	if e != nil || len(p.Items) != 1 || p.NextCursor == nil {
		t.Fatal("scope paging", p, e)
	}
	q.After = *p.NextCursor
	next, e := s.Choices(f.ctx, admin, "read", "batch", q)
	if e != nil || len(next.Items) != 1 || next.Items[0].Scope.ID == p.Items[0].Scope.ID {
		t.Fatal("scope next page", next, e)
	}
	if _, e = f.owner.Exec(f.ctx, "UPDATE app.permission_grants SET resource_id=$2 WHERE id=$1", grant, second.request.BatchID); e != nil {
		t.Fatal(e)
	}
	if p, e = s.Choices(f.ctx, instructor, "export", "batch", discussions.Query{Limit: 20}); !errors.Is(e, identity.ErrRecoveryUnavailable) || len(p.Items) != 0 {
		t.Fatal("tampered export choices", p, e)
	}
}
