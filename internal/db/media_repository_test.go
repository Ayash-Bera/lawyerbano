package db

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/media"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
)

func TestMediaRepositoryInputAndRelease(t *testing.T) {
	session := identity.Session{ID: uuid.NewString()}
	session.Account.ID = uuid.NewString()
	filter := media.Filter{BatchID: uuid.NewString(), Limit: 20}
	for _, repository := range []*MediaRepository{nil, NewMediaRepository(nil, MediaReadOptions{}), NewMediaRepository(&MediaStore{}, MediaReadOptions{Available: true})} {
		if page, err := repository.List(context.Background(), session, filter); !errors.Is(err, media.ErrUnavailable) || len(page.Recordings) != 0 || !page.ServerNow.IsZero() {
			t.Fatal("missing dependencies fabricated an empty authorized page", err)
		}
	}
	r := NewMediaRepository(nil, MediaReadOptions{Available: true})
	if _, err := r.List(nil, session, filter); !errors.Is(err, media.ErrValidation) {
		t.Fatal("nil context", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.List(ctx, session, filter); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled read", err)
	}
	for _, bad := range []media.Filter{{Limit: 20}, {BatchID: filter.BatchID}, {BatchID: filter.BatchID, Limit: 101}, {BatchID: filter.BatchID, Limit: 1, Cursor: "invalid"}} {
		if _, err := r.List(context.Background(), session, bad); !errors.Is(err, media.ErrValidation) {
			t.Fatal("invalid filter", err)
		}
	}
}

func mediaMetadataFixture(t *testing.T) (mediaTestFixture, media.Work, *MediaRepository) {
	t.Helper()
	f := newMediaTestFixture(t)
	if err := f.media.mediaPlanWork(f.ctx, f.work, f.receipt); err != nil {
		t.Fatal(err)
	}
	result := mediaDiscoveryPage(t, f, f.work, "metadata-original-file", "", nil)
	if err := f.media.RecordResult(f.ctx, f.work, result); err != nil {
		t.Fatal(err)
	}
	file := result.Discovery.Files[0]
	key, err := media.SourceKey("local", file.Source)
	if err != nil {
		t.Fatal(err)
	}
	object := media.ObjectSpec{Environment: "local", SourceKey: key, Bucket: "synthetic-media", Key: "media/sources/local/" + key + "/1", Source: file.Source, SourceValidator: "original-v1", Generation: 1, Size: file.Size}
	work, err := f.media.mediaPlanTransfer(f.ctx, f.work.TaskID, object)
	if err != nil {
		t.Fatal("confirmed source selection and original transfer plan", err)
	}
	course, err := f.store.accounts.CatalogueCourse(f.ctx, f.session, f.course, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.accounts.CatalogueChange(f.ctx, f.session, catalog.Change{OperationID: uuid.NewString(), Kind: "assignment_create", CourseID: f.course,
		ExpectedRevision: course.Revision, Reason: "Synthetic current batch library assignment", Assignment: catalog.InstructorAssignment{AccountID: f.instructor,
			Scope: models.Scope{Kind: "batch", ID: f.batch}, StartsAt: scheduleNow(t, f.liveTestFixture).Add(-time.Hour)}}); err != nil {
		t.Fatal(err)
	}
	f.media.options.StreamAccountID = ""
	return f, work, NewMediaRepository(f.media, MediaReadOptions{Available: true})
}

func TestDisposableMediaMetadataOriginalInventory(t *testing.T) {
	f, work, r := mediaMetadataFixture(t)
	id := work.Transfer.RecordingID
	actors := []identity.Session{f.session, scheduleSession(t, f.scheduleFixture, "admin"), eventSession(t, f.scheduleFixture, f.instructor)}
	for _, actor := range actors {
		v, err := r.StaffGet(f.ctx, actor, id)
		if err != nil || v.ID != id || v.ClassID != f.work.ClassID || v.BatchID != f.batch || v.Title == "" || v.State != media.Discovered || v.Visible ||
			v.SourceStatus != "original_inventory_confirmed" || v.BlockerCode == nil || *v.BlockerCode != "verified_delivery_unavailable" || v.ServerNow.IsZero() ||
			len(v.Parts) != 0 || v.DurationSeconds != nil || v.AvailableAt != nil || v.ExpiresAt != nil || v.AllowedActions != (media.Actions{}) {
			t.Fatal("original metadata or unavailable delivery boundary", v, err)
		}
		page, err := r.StaffList(f.ctx, actor, media.Filter{BatchID: f.batch, Limit: 1})
		if err != nil || len(page.Recordings) != 1 || page.Recordings[0].ID != id || page.NextCursor != nil {
			t.Fatal("scoped original metadata list", err)
		}
	}
	instructor := actors[2]
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", f.session.Account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.StaffGet(f.ctx, instructor, id); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("blocked grantor retained batch library authority", err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=false WHERE id=$1", f.session.Account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.StaffGet(f.ctx, instructor, id); err != nil {
		t.Fatal("unchanged original inventory after current grantor check", err)
	}
	foreign := scheduleSession(t, f.scheduleFixture, "instructor")
	if _, err := r.StaffGet(f.ctx, foreign, id); !errors.Is(err, media.ErrNotFound) {
		t.Fatal("unassigned instructor obtained batch library", err)
	}
	student := scheduleSession(t, f.scheduleFixture, "student")
	if _, err := r.StaffGet(f.ctx, student, id); !errors.Is(err, identity.ErrForbidden) {
		t.Fatal("learner obtained staff metadata", err)
	}
	if _, err := r.Get(f.ctx, student, id); !errors.Is(err, media.ErrNotFound) {
		t.Fatal("hidden recording disclosed to learner", err)
	}
	if _, err := r.StaffGet(f.ctx, f.session, uuid.NewString()); !errors.Is(err, media.ErrNotFound) {
		t.Fatal("unknown recording fabricated", err)
	}
	var raw []byte
	if err := f.owner.QueryRow(f.ctx, "SELECT body FROM app.media_sources WHERE recording_id=$1", id).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	mediaMetadataSourceHash(t, f, id, hashBytes([]byte("different original inventory")))
	if _, err := r.StaffGet(f.ctx, f.session, id); !errors.Is(err, media.ErrRecovery) {
		t.Fatal("unverified original source projection accepted", err)
	}
	mediaMetadataSourceHash(t, f, id, hashBytes(raw))
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.media_recordings SET visible=true WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	if _, err := r.StaffGet(f.ctx, f.session, id); !errors.Is(err, media.ErrUnavailable) {
		t.Fatal("visibility projection became publication authority", err)
	}
}

func mediaMetadataSourceHash(t *testing.T, f mediaTestFixture, id string, hash []byte) {
	t.Helper()
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	// Corrupt only disposable owner data, with trigger restoration in the same transaction.
	if _, err = tx.Exec(f.ctx, "ALTER TABLE app.media_sources DISABLE TRIGGER USER"); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(f.ctx, "UPDATE app.media_sources SET body_sha256=$2 WHERE recording_id=$1", id, hash); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(f.ctx, "ALTER TABLE app.media_sources ENABLE TRIGGER USER"); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
}

func TestDisposableMediaMetadataEmptyPurchaseAuthority(t *testing.T) {
	for _, treatment := range []payments.RefundAccessDecision{payments.RefundRetain, payments.RefundRevoke} {
		t.Run(string(treatment), func(t *testing.T) {
			f := newCapacityFixture(t)
			o := f.purchase(t, f.student)
			r := NewMediaRepository(NewMediaStore(f.store, MediaOptions{Environment: "local"}), MediaReadOptions{Available: true})
			filter := media.Filter{BatchID: f.batch, Limit: 20}
			page, err := r.List(f.ctx, f.student, filter)
			if err != nil || page.Recordings == nil || len(page.Recordings) != 0 || page.ServerNow.IsZero() {
				t.Fatal("current purchased empty library", err)
			}
			other := scheduleSession(t, f.scheduleFixture, "student")
			if _, err := r.List(f.ctx, other, filter); !errors.Is(err, media.ErrNotFound) {
				t.Fatal("empty library skipped same-batch purchase", err)
			}
			if _, err := r.List(f.ctx, f.student, media.Filter{BatchID: uuid.NewString(), Limit: 20}); !errors.Is(err, media.ErrNotFound) {
				t.Fatal("purchase crossed batch boundary", err)
			}
			id, claim, amount := uuid.NewString(), uuid.NewString(), int64(5000)
			if _, err := f.pay.RequestRefund(f.ctx, f.student, o.Order.ID, id, finance.RequestRefund{Reason: "Synthetic recording access test"}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.pay.DecideRefund(f.ctx, f.session, id, uuid.NewString(), finance.DecideRefund{ExpectedRevision: 1, Decision: "approve", Reason: "Explicit access treatment", AmountPaise: &amount, AccessTreatment: &treatment}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.pay.ClaimRefundDispatch(f.ctx, f.session, id, claim, finance.RevisionRequest{ExpectedRevision: 2}); err != nil {
				t.Fatal(err)
			}
			d, err := f.pay.AuthorizeRefundDispatch(f.ctx, f.session, id, claim)
			if err != nil {
				t.Fatal(err)
			}
			refund := payments.RefundDetails{Refund: payments.ProviderRefund{ID: "rfnd_media_metadata", PaymentID: d.Request.PaymentID, Status: "processed", Total: d.Request.Total}, Receipt: id, MerchantContext: d.MerchantContext}
			if err := f.pay.RecordRefundSubmission(f.ctx, id, claim, refund); err != nil {
				t.Fatal(err)
			}
			observation := capacityObservation(o)
			observation.Refunds = []payments.ProviderRefund{refund.Refund}
			observation.Payment.AmountRefundedPaise, observation.ProcessedRefundPaise = amount, amount
			if err := f.pay.Observe(f.ctx, o.Order.ID, observation); err != nil {
				t.Fatal(err)
			}
			page, err = r.List(f.ctx, f.student, filter)
			if treatment == payments.RefundRetain && (err != nil || page.ServerNow.IsZero()) || treatment == payments.RefundRevoke && !errors.Is(err, identity.ErrForbidden) {
				t.Fatal("recording access ignored confirmed refund treatment", err)
			}
		})
	}
}

func TestDisposableMediaMetadataSessionAfterRowWait(t *testing.T) {
	for _, change := range []struct{ name, sql string }{
		{"expiry", "UPDATE app.identity_sessions SET access_expires_at=clock_timestamp()-interval '1 second' WHERE id=$1"},
		{"generation", "UPDATE app.identity_sessions SET generation=generation+1 WHERE id=$1"},
	} {
		t.Run(change.name, func(t *testing.T) { mediaMetadataSessionWait(t, change.sql) })
	}
}

func mediaMetadataSessionWait(t *testing.T, change string) {
	t.Helper()
	f, work, r := mediaMetadataFixture(t)
	id := work.Transfer.RecordingID
	lock, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(context.Background())
	if _, err := lock.Exec(f.ctx, "SELECT id FROM app.media_recordings WHERE id=$1 FOR UPDATE", id); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(f.ctx, 4*time.Second)
	defer cancel()
	type outcome struct {
		value media.StaffRecording
		err   error
	}
	done := make(chan outcome, 1)
	go func() { v, err := r.StaffGet(ctx, f.session, id); done <- outcome{v, err} }()
	deadline := time.Now().Add(2 * time.Second)
	for {
		var waiting bool
		if err := lock.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE pg_backend_pid()=ANY(pg_blocking_pids(pid)))").Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("metadata did not reach the controlled row wait")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := lock.Exec(ctx, change, f.session.ID); err != nil {
		t.Fatal(err)
	}
	if err := lock.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-done:
		if !errors.Is(got.err, identity.ErrSessionStale) || !reflect.DeepEqual(got.value, media.StaffRecording{}) {
			t.Fatal("stale session passed metadata row wait", got.err)
		}
	case <-ctx.Done():
		t.Fatal("metadata reader did not finish after releasing row")
	}
}
