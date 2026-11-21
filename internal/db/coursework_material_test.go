package db_test

import (
	"errors"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
)

func TestDisposableCourseworkMaterialAuthorityAndReplay(t *testing.T) {
	f := newFinanceFixture(t)
	sa := f.actor(t, "super_admin")
	admin := f.actor(t, "admin")
	instructor := f.actor(t, "instructor")
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=false"); err != nil {
		t.Fatal(err)
	}
	store := db.NewCourseworkStore(f.pool, f.accounts, f.store)
	key := uuid.NewString()
	input := coursework.MaterialInput{Title: "Local reading", Description: "Read before class"}
	first, err := store.CreateMaterial(f.ctx, sa, f.request.BatchID, key, input)
	if err != nil || first.Status != "confirmed" || first.MaterialID == "" || first.Revision != 1 {
		t.Fatal("authorized material draft", first, err)
	}
	again, err := store.CreateMaterial(f.ctx, sa, f.request.BatchID, key, input)
	if err != nil || again != first {
		t.Fatal("durable retry changed result", again, err)
	}
	input.Title = "Different request"
	if _, err = store.CreateMaterial(f.ctx, sa, f.request.BatchID, key, input); !errors.Is(err, coursework.ErrConflict) {
		t.Fatal("idempotency reused for different body", err)
	}
	view, err := store.Material(f.ctx, sa, first.MaterialID)
	if err != nil || view.Title != "Local reading" || view.Published {
		t.Fatal("draft roundtrip", view, err)
	}
	listed, err := store.Materials(f.ctx, sa, f.request.BatchID, "", 20)
	if err != nil || len(listed.Materials) != 1 || listed.Materials[0].ID != first.MaterialID {
		t.Fatal("batch material list", listed, err)
	}
	editKey := uuid.NewString()
	edited, err := store.EditMaterial(f.ctx, sa, first.MaterialID, editKey, coursework.MaterialInput{ExpectedRevision: 1, Title: "Revised reading", Description: "Read chapter two"})
	if err != nil || edited.Revision != 2 {
		t.Fatal("revision edit", edited, err)
	}
	if _, err = store.EditMaterial(f.ctx, sa, first.MaterialID, uuid.NewString(), coursework.MaterialInput{ExpectedRevision: 1, Title: "Stale edit"}); !errors.Is(err, coursework.ErrConflict) {
		t.Fatal("stale revision accepted", err)
	}
	if _, err = store.PublishMaterial(f.ctx, sa, first.MaterialID, uuid.NewString(), coursework.PublishInput{ExpectedRevision: 2, ReceiptIDs: []string{uuid.NewString()}}); !errors.Is(err, coursework.ErrHeld) {
		t.Fatal("missing receipt published", err)
	}
	op, err := store.Operation(f.ctx, sa, editKey)
	if err != nil || op != edited {
		t.Fatal("operation roundtrip", op, err)
	}
	for _, actor := range []identity.Session{admin, instructor, f.session} {
		if _, err := store.CreateMaterial(f.ctx, actor, f.request.BatchID, uuid.NewString(), input); !errors.Is(err, identity.ErrForbidden) {
			t.Fatal("ungranted actor created material", err)
		}
	}
	if _, err := store.Material(f.ctx, f.session, first.MaterialID); err == nil {
		t.Fatal("learner read unpublished material")
	}
	if _, err := store.CreateMaterial(f.ctx, sa, uuid.NewString(), uuid.NewString(), input); !errors.Is(err, coursework.ErrNotFound) {
		t.Fatal("foreign batch creation", err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", sa.Account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateMaterial(f.ctx, sa, f.request.BatchID, key, coursework.MaterialInput{Title: "Local reading", Description: "Read before class"}); err == nil {
		t.Fatal("replay bypassed current account denial")
	}
}
