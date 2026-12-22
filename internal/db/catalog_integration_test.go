package db_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestDisposableCatalogue(t *testing.T) {
	ownerURL, runtimeURL := os.Getenv("TEST_MIGRATION_DATABASE_URL"), os.Getenv("TEST_DATABASE_URL")
	if ownerURL == "" || runtimeURL == "" {
		t.Skip("disposable database variables are not set")
	}
	if !strings.Contains(ownerURL, "127.0.0.1:") || !strings.Contains(ownerURL, "/lawyerbano_test?") {
		t.Fatal("requires disposable database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if err := db.Migrate(ctx, ownerURL); err != nil {
		t.Fatal(err)
	}
	pool, err := db.Open(ctx, runtimeURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	owner, err := pgx.Connect(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(ctx)
	var fixtureHeld bool
	if err := owner.QueryRow(ctx, "SELECT held FROM app.recovery_barrier WHERE singleton").Scan(&fixtureHeld); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := owner.Exec(cleanup, "TRUNCATE app.courses,app.accounts,app.identity_security,app.security_operations CASCADE"); err != nil {
			t.Error("isolate catalogue fixture", err)
		}
		if _, err := owner.Exec(cleanup, "UPDATE app.recovery_barrier SET held=$1 WHERE singleton", fixtureHeld); err != nil {
			t.Error("restore catalogue recovery hold", err)
		}
	}()
	if _, err := owner.Exec(ctx, "UPDATE app.recovery_barrier SET held=false WHERE singleton"); err != nil {
		t.Fatal(err)
	}
	j := &testEvidence{records: map[string]string{}}
	repo := db.NewIdentityStore(pool, j)
	makeActor := func(role string) identity.Session {
		t.Helper()
		now := time.Now().UTC()
		key := identity.Key{Issuer: "https://catalogue.auth0.com/", Subject: "auth0|" + uuid.NewString()}
		sec, err := repo.EnsureSecurity(ctx, key, now, identity.SecurityFreshness, func(context.Context) (identity.SecurityState, error) {
			return identity.SecurityState{Exists: true}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		v, err := repo.CreateSession(ctx, identity.LoginSession{AccessIssuedAt: now, Profile: identity.Profile{Key: key, Email: uuid.NewString() + "@example.test", EmailVerified: true, Name: "Catalogue test"}, SecurityRevision: sec.Revision, Session: identity.Session{ID: uuid.NewString(), Key: key, Generation: 1, AccessHash: sha256.Sum256([]byte(uuid.NewString())), RefreshCiphertext: []byte("test-only"), CSRFToken: "test", AccessExpiresAt: now.Add(15 * time.Minute), AbsoluteExpiresAt: now.Add(time.Hour), IdleExpiresAt: now.Add(30 * time.Minute)}})
		if err != nil {
			t.Fatal(err)
		}
		_, err = owner.Exec(ctx, "UPDATE app.accounts SET role=$2,name='Catalogue test',phone='+919876543210' WHERE id=$1", v.Account.ID, role)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	sa, admin, instructor, otherSA := makeActor("super_admin"), makeActor("admin"), makeActor("instructor"), makeActor("super_admin")
	if _, err := repo.Operation(ctx, sa, uuid.NewString()); !errors.Is(err, db.ErrNotFound) {
		t.Fatal("missing operation lookup classification", err)
	}
	if err := repo.CheckHistory(ctx); err != nil {
		t.Fatal("lookup changed recovery history", err)
	}
	change := catalog.Change{OperationID: uuid.NewString(), Kind: "course_create", Reason: "Local catalogue test", Course: catalog.StaffCourse{Slug: "catalogue-" + uuid.NewString(), Title: "Local draft", Summary: "Summary", Description: "Description", ContentApprovalRef: "local-test-approval"}}
	if _, err := repo.CatalogueChange(ctx, admin, change); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("admin wrote catalogue", err)
	}
	out, err := repo.CatalogueChange(ctx, sa, change)
	if err != nil {
		t.Fatal(err)
	}
	if out.ResourceID == "" || out.Status != "confirmed" {
		t.Fatal("missing creation receipt", out)
	}
	c, err := repo.CatalogueCourse(ctx, admin, out.ResourceID, false)
	if err != nil || c.Published || c.Revision != 1 {
		t.Fatal("draft read", c, err)
	}
	if _, err := repo.CatalogueCourse(ctx, instructor, c.ID, true); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("unassigned read", err)
	}
	if _, err := pool.Exec(ctx, "UPDATE app.catalog_policy_versions SET terms='changed'"); err == nil {
		t.Fatal("runtime can update immutable policy")
	}
	if _, err := pool.Exec(ctx, "DELETE FROM app.catalog_price_versions"); err == nil {
		t.Fatal("runtime can delete immutable price")
	}
	bad := catalog.Change{OperationID: uuid.NewString(), Kind: "course_publication", CourseID: c.ID, ExpectedRevision: 99, Published: true, Reason: "stale revision test"}
	if _, err := repo.CatalogueChange(ctx, sa, bad); !errors.Is(err, db.ErrRevision) {
		t.Fatal("stale publication", err)
	}
	course := func() catalog.StaffCourse {
		t.Helper()
		v, e := repo.CatalogueCourse(ctx, sa, c.ID, false)
		if e != nil {
			t.Fatal(e)
		}
		return v
	}
	apply := func(v catalog.Change) models.OperationStatus {
		t.Helper()
		v.OperationID = uuid.NewString()
		v.Reason = "Local catalogue fixture"
		v.CourseID = c.ID
		if v.BatchID == "" {
			v.ExpectedRevision = course().Revision
		} else {
			b, e := repo.CatalogueBatch(ctx, sa, v.BatchID)
			if e != nil {
				t.Fatal(e)
			}
			v.ExpectedRevision = b.Revision
		}
		out, e := repo.CatalogueChange(ctx, sa, v)
		if e != nil {
			t.Fatal(v.Kind, e)
		}
		return out
	}
	edit := catalog.Change{OperationID: uuid.NewString(), Kind: "course_edit", CourseID: c.ID, Course: course(), ExpectedRevision: course().Revision, Reason: "Pause before independent confirmation"}
	edit.Course.Title = "Confirmed content required"
	competing := catalog.Change{OperationID: uuid.NewString(), Kind: "course_publication", CourseID: c.ID, ExpectedRevision: edit.ExpectedRevision + 1, Published: true, Reason: "Consume pending course content"}
	entered, release := make(chan struct{}), make(chan struct{})
	preflighted, attempt := make(chan struct{}), make(chan struct{})
	var releaseOnce, attemptOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	runAttempt := func() { attemptOnce.Do(func() { close(attempt) }) }
	defer unblock()
	defer runAttempt()
	j.mu.Lock()
	j.hook = func(e recovery.Evidence) {
		if e.OperationID == competing.OperationID && e.Stage == "intent" {
			close(preflighted)
			select {
			case <-attempt:
			case <-ctx.Done():
			}
		}
		if e.OperationID == edit.OperationID && e.Stage == "applied" {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
	}
	j.mu.Unlock()
	competed := make(chan error, 1)
	go func() { _, e := repo.CatalogueChange(ctx, sa, competing); competed <- e }()
	select {
	case <-preflighted:
	case <-ctx.Done():
		t.Fatal("competing request did not finish preflight")
	}
	edited := make(chan error, 1)
	go func() { _, e := repo.CatalogueChange(ctx, sa, edit); edited <- e }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("edit did not reach receipt boundary")
	}
	runAttempt()
	if e := <-competed; !errors.Is(e, db.ErrOperation) {
		t.Fatal("publication consumed an unconfirmed edit", e)
	}
	if _, e := db.NewStore(pool, []byte(strings.Repeat("k", 32))).Find(ctx, c.Slug); !errors.Is(e, catalog.ErrNotFound) {
		t.Fatal("pending content became public", e)
	}
	unblock()
	if e := <-edited; e != nil {
		t.Fatal(e)
	}
	j.mu.Lock()
	j.hook = nil
	j.mu.Unlock()
	apply(catalog.Change{Kind: "course_publication", Published: true})
	apply(catalog.Change{Kind: "course_publication", Published: false})
	now := time.Now().UTC().Truncate(time.Microsecond)
	batch := catalog.StaffBatch{Title: "Local batch", StartsAt: now.Add(48 * time.Hour), SalesOpenAt: now.Add(-time.Hour), SalesCloseAt: now.Add(24 * time.Hour), ScheduleDisclosure: "Local test, 10:00 Asia/Kolkata", ScheduleApprovalRef: "local-schedule-evidence"}
	batchID := apply(catalog.Change{Kind: "batch_create", Batch: batch}).ResourceID
	for _, field := range []string{"price_version_id", "policy_version_id", "account_id", "scope"} {
		v := catalog.Change{OperationID: uuid.NewString(), Kind: "batch_edit", CourseID: c.ID, BatchID: batchID, Batch: batch, ExpectedRevision: 1, Reason: "Reject invalid UUID before intent"}
		invalid := "urn:uuid:" + uuid.NewString()
		switch field {
		case "price_version_id":
			v.Batch.PriceVersionID = &invalid
		case "policy_version_id":
			v.Batch.PolicyVersionID = &invalid
		default:
			v.Kind, v.BatchID = "assignment_create", ""
			v.Assignment = catalog.InstructorAssignment{AccountID: instructor.Account.ID, Scope: models.Scope{Kind: "course", ID: c.ID}, StartsAt: now}
			if field == "account_id" {
				v.Assignment.AccountID = invalid
			} else {
				v.Assignment.Scope.ID = invalid
			}
		}
		var validation *catalog.ValidationError
		if _, e := repo.CatalogueChange(ctx, sa, v); !errors.As(e, &validation) {
			t.Fatal("invalid UUID reached intent", field, e)
		}
		var count int
		if e := owner.QueryRow(ctx, "SELECT count(*) FROM app.security_operations WHERE id=$1", v.OperationID).Scan(&count); e != nil || count != 0 {
			t.Fatal("invalid input left operation", field, count, e)
		}
		if e := repo.CheckHistory(ctx); e != nil {
			t.Fatal("invalid input held history", field, e)
		}
	}
	policyID := apply(catalog.Change{Kind: "policy_create", Policy: catalog.PolicyVersion{Terms: "Local manual review terms", ApprovalRef: "local-policy-evidence"}}).ResourceID
	priceID := apply(catalog.Change{Kind: "price_create", BatchID: batchID, Price: catalog.PriceVersion{TotalPaise: 12345, Currency: "INR", TaxInclusive: true, TaxApprovalRef: "local-tax-evidence"}}).ResourceID
	assignmentID := apply(catalog.Change{Kind: "assignment_create", Assignment: catalog.InstructorAssignment{AccountID: instructor.Account.ID, Scope: models.Scope{Kind: "batch", ID: batchID}, StartsAt: now.Add(-time.Hour)}}).ResourceID
	batch.PriceVersionID, batch.PolicyVersionID = &priceID, &policyID
	apply(catalog.Change{Kind: "batch_edit", BatchID: batchID, Batch: batch})
	apply(catalog.Change{Kind: "course_publication", Published: true})
	page, e := repo.CatalogueList(ctx, instructor, catalog.StaffQuery{Limit: 20, Status: "all"}, true)
	if e != nil || len(page.Courses) != 1 || len(page.Courses[0].Batches) != 1 {
		t.Fatal("assigned inventory", page, e)
	}
	store := db.NewStore(pool, []byte(strings.Repeat("k", 32)))
	b, e := repo.CatalogueBatch(ctx, sa, batchID)
	if e != nil {
		t.Fatal(e)
	}
	j.failStage = "applied"
	publish := catalog.Change{OperationID: uuid.NewString(), Kind: "batch_publication", BatchID: batchID, ExpectedRevision: b.Revision, Published: true, Reason: "Local publication receipt test"}
	pending, e := repo.CatalogueChange(ctx, sa, publish)
	if !errors.Is(e, identity.ErrRecoveryUnavailable) || pending.Status != "pending" {
		t.Fatal("receipt failure", pending, e)
	}
	public, e := store.Find(ctx, c.Slug)
	if e != nil || len(public.Batches) != 0 {
		t.Fatal("pending offer leaked", public, e)
	}
	j.failStage = ""
	staged, stageErr := repo.CatalogueBatch(ctx, sa, batchID)
	if stageErr != nil {
		t.Fatal(stageErr)
	}
	overtake := catalog.Change{OperationID: uuid.NewString(), Kind: "batch_publication", BatchID: batchID, ExpectedRevision: staged.Revision, Published: true, Reason: "Attempt to overtake pending receipt"}
	if _, err := repo.CatalogueChange(ctx, sa, overtake); !errors.Is(err, db.ErrOperation) {
		t.Fatal("unconfirmed resource was overwritten", err)
	}
	public, e = store.Find(ctx, c.Slug)
	if e != nil || len(public.Batches) != 0 {
		t.Fatal("later receipt released earlier unconfirmed change", public, e)
	}
	if e := repo.ReconcileApplied(ctx); e != nil {
		t.Fatal(e)
	}
	public, e = store.Find(ctx, c.Slug)
	if e != nil || len(public.Batches) != 1 || public.Batches[0].PricePaise != 12345 || public.Batches[0].PolicyVersionID != policyID || public.Batches[0].PriceVersionID != priceID || public.Batches[0].RefundTerms != "Local manual review terms" {
		t.Fatal("approved offer facts", public, e)
	}
	if e := repo.CheckHistory(ctx); e != nil {
		t.Fatal("catalogue receipts not independently matched", e)
	}
	revoke := catalog.Change{OperationID: uuid.NewString(), Kind: "assignment_revoke", CourseID: c.ID, AssignmentID: assignmentID, ExpectedRevision: course().Revision, Reason: "Different admin revokes assignment"}
	if _, e := repo.CatalogueChange(ctx, otherSA, revoke); e != nil {
		t.Fatal(e)
	}
	j.mu.Lock()
	evidence := j.records[revoke.OperationID+"applied"]
	j.mu.Unlock()
	var receipt struct {
		Result struct {
			Catalogue struct {
				Resource struct {
					GrantorID string `json:"grantor_id"`
				} `json:"resource"`
			} `json:"catalogue"`
		} `json:"result"`
	}
	if e := json.Unmarshal([]byte(evidence), &receipt); e != nil || receipt.Result.Catalogue.Resource.GrantorID != sa.Account.ID {
		t.Fatal("revocation changed original receipt grantor", e)
	}
	var storedGrantor, revoker string
	if e := owner.QueryRow(ctx, "SELECT i.grantor_id,o.actor_id FROM app.instructor_assignments i JOIN app.security_operations o ON o.id=i.operation_id WHERE i.id=$1", assignmentID).Scan(&storedGrantor, &revoker); e != nil || storedGrantor != sa.Account.ID || revoker != otherSA.Account.ID {
		t.Fatal("grantor and revoker identity mismatch", e)
	}
	page, e = repo.CatalogueList(ctx, instructor, catalog.StaffQuery{Limit: 20, Status: "all"}, true)
	if e != nil || len(page.Courses) != 0 {
		t.Fatal("revoked instructor inventory", page, e)
	}
	public, e = store.Find(ctx, c.Slug)
	if e != nil || len(public.Batches) != 0 {
		t.Fatal("ineligible instructor offer", public, e)
	}
	apply(catalog.Change{Kind: "course_publication", Published: false})
	if _, e = store.Find(ctx, c.Slug); !errors.Is(e, catalog.ErrNotFound) {
		t.Fatal("withdrawn public course", e)
	}
	b, e = repo.CatalogueBatch(ctx, sa, batchID)
	if e != nil || !b.Published {
		t.Fatal("course withdrawal altered batch state", e)
	}
}
