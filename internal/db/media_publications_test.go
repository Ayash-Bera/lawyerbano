package db

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/media"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type publicationAssetFixture struct {
	asset media.StreamAsset
	calls int
}

func (f *publicationAssetFixture) ReadAsset(_ context.Context, uid string) (media.StreamAsset, error) {
	f.calls++
	if uid != f.asset.UID {
		return media.StreamAsset{}, media.ErrNotFound
	}
	out := f.asset
	out.ObservedAt = time.Now().UTC()
	return out, nil
}

func TestDisposableMediaPublication(t *testing.T) {
	for _, stage := range []string{"", "intent", "applied"} {
		t.Run("receipt_"+stage, func(t *testing.T) {
			f, delivery, work, capability, resolved, inputHash, presentationHash := mediaProbeTaskFixture(t)
			record := mediaProbeDecodeFixture(t, f, work, resolved, inputHash, presentationHash)
			if _, err := f.media.mediaRetainProbeDecode(delivery, capability, record); err != nil {
				t.Fatal("retain original decode", err)
			}
			result := mediaObserved(work, scheduleNow(t, f.liveTestFixture))
			result.Probe = &record.Evidence
			if err := f.media.RecordResult(delivery, work, result); err != nil {
				t.Fatal("confirm probe", err)
			}
			assets := &publicationAssetFixture{asset: work.Probe.Asset}
			publications := NewMediaPublications(f.media, assets)
			id, part := work.Probe.Input.Binding.RecordingID, work.Probe.Input.Binding.PartID
			if _, err := publications.PreparePlaybackPublication(f.ctx, id, part); err == nil {
				t.Fatal("probe alone released recording")
			}
			yes := true
			change := media.ChangeRequest{Action: "visibility", ExpectedRevision: 1, Reason: "Verified lesson release", Visible: &yes}
			key := uuid.NewString()
			f.journal.fail = stage
			_, err := publications.Change(f.ctx, f.session, id, key, change)
			if stage == "" && err != nil || stage != "" && !errors.Is(err, media.ErrPending) {
				t.Fatal("publication result", err)
			}
			f.journal.fail = ""
			if _, err = publications.Change(f.ctx, f.session, id, key, change); err != nil || assets.calls != 1 {
				t.Fatal("retry did not reuse original provider observation", assets.calls, err)
			}
			prepared, err := publications.PreparePlaybackPublication(f.ctx, id, part)
			if err != nil {
				t.Fatal("prepare current publication", err)
			}
			got, err := withTx(f.ctx, f.store.pool, func(ctx context.Context, tx pgx.Tx) (MediaPlaybackPublicationRead, error) {
				return prepared.ReadPublicationAt(ctx, tx)
			})
			if err != nil || !got.Publication.Confirmed || got.Publication.OperationID != key || got.Current.Revision != 2 || !got.Current.Visible {
				t.Fatal("released original receipt", err)
			}
			if err = f.media.WithVerifiedSourceRead(f.ctx, prepared.SourceReference(), func(ctx context.Context, _ pgx.Tx, reader media.SourceVerifiedReader) error {
				_, err := reader.ReadVerifiedSource(ctx, prepared.SourceReference())
				return err
			}); err != nil {
				t.Fatal("publication broke verified source read", err)
			}
			repo := NewReleasedMediaRepository(f.media, publications)
			staff, err := repo.StaffGet(f.ctx, f.session, id)
			if err != nil || !staff.Visible || len(staff.Parts) != 1 || !staff.AllowedActions.Play || staff.Parts[0].ID != part {
				t.Fatal("released metadata", err)
			}
			if _, err = publications.PreparePlaybackPublication(f.ctx, id, uuid.NewString()); err == nil {
				t.Fatal("foreign part released")
			}
			changed := change
			changed.Reason = "Changed retry body"
			if _, err = publications.Change(f.ctx, f.session, id, key, changed); !errors.Is(err, media.ErrConflict) {
				t.Fatal("operation key changed intent", err)
			}
			no := false
			if _, err = publications.Change(f.ctx, f.session, id, uuid.NewString(), media.ChangeRequest{Action: "visibility", ExpectedRevision: 2, Reason: "Hide the lesson", Visible: &no}); err != nil {
				t.Fatal("hide recording", err)
			}
			if _, err = publications.PreparePlaybackPublication(f.ctx, id, part); err == nil {
				t.Fatal("hidden recording supplied publication")
			}
			if err = withTxErr(f.ctx, f.store.pool, func(ctx context.Context, tx pgx.Tx) error { _, err := prepared.ReadPublicationAt(ctx, tx); return err }); err == nil {
				t.Fatal("revoked publication survived current read")
			}
			if assets.calls != 1 {
				t.Fatal("hide performed a provider read")
			}
			if _, err = publications.Change(f.ctx, f.session, id, uuid.NewString(), media.ChangeRequest{Action: "visibility", ExpectedRevision: 3, Reason: "Publish the retained lesson again", Visible: &yes}); err != nil || assets.calls != 2 {
				t.Fatal("republish with fresh provider observation", assets.calls, err)
			}
			if _, err = publications.PreparePlaybackPublication(f.ctx, id, part); err != nil {
				t.Fatal("republished recording unavailable", err)
			}
			remedy := "retention-review-123"
			if _, err = publications.Change(f.ctx, f.session, id, uuid.NewString(), media.ChangeRequest{Action: "remove", ExpectedRevision: 4, Reason: "Remove the lesson", RemedyReference: &remedy}); err != nil {
				t.Fatal("remove recording", err)
			}
			if _, err = publications.PreparePlaybackPublication(f.ctx, id, part); err == nil {
				t.Fatal("removed recording supplied publication")
			}
			var raw []byte
			if err = f.owner.QueryRow(f.ctx, "SELECT body FROM app.media_publications WHERE operation_id=$1", key).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			if _, err = f.store.pool.Exec(f.ctx, "UPDATE app.media_publications SET body=$2 WHERE operation_id=$1", key, raw); err == nil {
				t.Fatal("publication receipt mutable")
			}
		})
	}
}

func TestMediaPublicationRejectsMalformedTransition(t *testing.T) {
	no := false
	id, key, part, batch := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	before := MediaPlaybackResource{RecordingID: id, PartID: part, BatchID: batch, Environment: "test", RecordingChangeID: uuid.NewString(),
		PartChangeID: uuid.NewString(), SourceID: uuid.NewString(), SourceKey: "source", Revision: 1, VisibilityRevision: 1, PartRevision: 1, SourceGeneration: 1, HoldRevision: 1}
	after := before
	after.Revision, after.VisibilityRevision, after.RecordingChangeID = 2, 2, key
	body := mediaPublicationBody{Version: 1, OperationID: key, RecordingID: id, Epoch: 1, Title: "Lesson", Change: media.ChangeRequest{Action: "visibility", ExpectedRevision: 1, Reason: "Hide lesson", Visible: &no}, Parts: []mediaPublicationPart{{Sequence: 1, Before: before, After: after}}}
	if err := validateMediaPublicationBody(body); err != nil {
		t.Fatal("valid hidden transition", err)
	}
	for _, mutate := range []func(*mediaPublicationBody){
		func(v *mediaPublicationBody) { v.Epoch = 0 },
		func(v *mediaPublicationBody) { v.Parts[0].After.BatchID = uuid.NewString() },
		func(v *mediaPublicationBody) { v.Parts[0].After.SourceID = uuid.NewString() },
		func(v *mediaPublicationBody) { v.Parts[0].After.Visible = true },
		func(v *mediaPublicationBody) { v.Parts[0].After.Revision++ },
		func(v *mediaPublicationBody) { v.Parts[0].Sequence++ },
		func(v *mediaPublicationBody) { v.Parts[0].Publication.Confirmed = true },
		func(v *mediaPublicationBody) { v.Parts = append(v.Parts, v.Parts[0]) },
	} {
		changed := body
		changed.Parts = append([]mediaPublicationPart{}, body.Parts...)
		mutate(&changed)
		if reflect.DeepEqual(changed, body) || validateMediaPublicationBody(changed) == nil {
			t.Fatal("malformed transition accepted")
		}
	}
}
