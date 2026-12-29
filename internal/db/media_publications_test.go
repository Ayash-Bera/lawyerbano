package db

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/media"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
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
			if err = withTxErr(f.ctx, f.store.pool, func(ctx context.Context, tx pgx.Tx) error {
				rows, err := tx.Query(ctx, "SELECT "+liveColumns+" FROM app.live_operations WHERE kind IN ('media_visibility','media_remove') ORDER BY id")
				if err != nil {
					return err
				}
				var originals []liveOperation
				for rows.Next() {
					o, e := scanLive(rows)
					if e != nil {
						rows.Close()
						return e
					}
					originals = append(originals, o)
				}
				err = rows.Err()
				rows.Close()
				if err != nil {
					return err
				}
				if len(originals) != 4 {
					t.Fatal("incomplete publication history", len(originals))
				}
				for _, o := range originals {
					if err = mediaPublicationOriginalAt(ctx, tx, o); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal("publication recovery original", err)
			}
			if stage == "" {
				for _, damage := range []string{"missing", "digest", "substituted_body"} {
					t.Run("recovery_"+damage, func(t *testing.T) {
						tx, err := f.owner.Begin(f.ctx)
						if err != nil {
							t.Fatal(err)
						}
						defer tx.Rollback(f.ctx)
						body, original, err := mediaPublicationAt(f.ctx, tx, key)
						if err != nil {
							t.Fatal(err)
						}
						if _, err = tx.Exec(f.ctx, "ALTER TABLE app.media_publications DISABLE TRIGGER USER"); err != nil {
							t.Fatal(err)
						}
						switch damage {
						case "missing":
							_, err = tx.Exec(f.ctx, "DELETE FROM app.media_publications WHERE operation_id=$1", key)
						case "digest":
							_, err = tx.Exec(f.ctx, "UPDATE app.media_publications SET body_sha256=$2 WHERE operation_id=$1", key, bytes.Repeat([]byte{1}, 32))
						case "substituted_body":
							body.Title = "Different retained title"
							raw := scheduleJSON(body)
							_, err = tx.Exec(f.ctx, "UPDATE app.media_publications SET body=$2,body_sha256=$3 WHERE operation_id=$1", key, raw, hashBytes(raw))
						}
						if err != nil {
							t.Fatal(err)
						}
						if mediaPublicationOriginalAt(f.ctx, tx, original) == nil {
							t.Fatal("damaged publication inventory accepted")
						}
					})
				}
				t.Run("authenticated_snapshot_restore", func(t *testing.T) {
					ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
					defer cancel()
					owner, err := certificateRestoreOwnerPool(ctx, os.Getenv("TEST_MIGRATION_DATABASE_URL"))
					if err != nil {
						t.Fatal(err)
					}
					defer owner.Close()
					if _, err = owner.Exec(ctx, "UPDATE app.recovery_barrier SET held=true"); err != nil {
						t.Fatal(err)
					}
					ports, journals := certificateRestoreJournals(t, [4]*liveTestJournal{f.store.accounts.journal.(*liveTestJournal), nil, f.journal, nil})
					cipher, err := identity.NewTokenCipher(bytes.Repeat([]byte{7}, 32))
					if err != nil {
						t.Fatal(err)
					}
					a, request, _, _ := certificateRestoreDrill(t, ctx, owner, journals, CertificateRecoveryAssets{AttendanceCipher: cipher})
					if err = a.QuarantineCertificateRestore(ctx, request); err != nil {
						t.Fatal("quarantine restored publications", err)
					}
					if _, err = owner.Exec(ctx, "UPDATE app.recovery_barrier SET held=false"); err != nil {
						t.Fatal(err)
					}
					if _, err = CheckCertificateRecoveryReady(ctx, f.store.pool, a, request); err != nil {
						t.Fatal("authenticated publication restore", err)
					}
					var count int
					var removed, visible, held bool
					if err = a.target.QueryRow(ctx, "SELECT (SELECT count(*) FROM app.media_publications),r.removed,r.visible,(SELECT held FROM app.recovery_barrier WHERE singleton) FROM app.media_recordings r WHERE id=$1", id).Scan(&count, &removed, &visible, &held); err != nil || count != 4 || !removed || visible || !held {
						t.Fatal("restored publication cut", count, removed, visible, held, err)
					}
					found := false
					for i, receipt := range ports[2].records {
						if receipt.OperationID != key || receipt.Stage != "applied" {
							continue
						}
						found = true
						ports[2].records[i].Body = []byte(`{"different_original":true}`)
						if recovery.CheckRestoreContract(ctx, a.control, a, a, request) == nil {
							t.Fatal("mismatched publication original accepted")
						}
						ports[2].records[i] = receipt
					}
					if !found {
						t.Fatal("publication receipt absent from authenticated inventory")
					}
					if _, err = CheckCertificateRecoveryReady(ctx, f.store.pool, a, request); err != nil {
						t.Fatal("restored original publication inventory", err)
					}
				})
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
	o := liveOperation{ID: key, Kind: "media_visibility", ActorID: uuid.NewString(), ResourceKind: "recording", ResourceID: id, State: "confirmed", Epoch: 1}
	request := scheduleJSON(body)
	o.Hash = hashBytes(append([]byte(o.Kind+"|"+o.ActorID+"|recording|"+id+"|"), request...))
	intent := liveIntent{Epoch: 1, OperationID: key, Kind: o.Kind, ActorID: o.ActorID, ResourceKind: "recording", ResourceID: id,
		RequestHash: hex.EncodeToString(o.Hash), Authority: live.Authority{AccountID: o.ActorID, Issuer: "fixture", Subject: "fixture"}, Request: request}
	o.Intent, o.Result = scheduleJSON(intent), scheduleJSON(liveResult{Data: request})
	if _, success, err := mediaPublicationOriginal(o); err != nil || !success {
		t.Fatal("valid original refused", err)
	}
	for name, mutate := range map[string]func(*liveOperation){
		"epoch":     func(v *liveOperation) { v.Epoch++ },
		"recording": func(v *liveOperation) { v.ResourceID = uuid.NewString() },
		"kind":      func(v *liveOperation) { v.Kind = "media_remove" },
		"actor":     func(v *liveOperation) { v.ActorID = uuid.NewString() },
		"result":    func(v *liveOperation) { v.Result = scheduleJSON(liveResult{Data: []byte(`{}`)}) },
		"canonical": func(v *liveOperation) { v.Intent = append(bytes.Clone(v.Intent), '\n') },
	} {
		t.Run("original_"+name, func(t *testing.T) {
			changed := o
			mutate(&changed)
			if _, _, err := mediaPublicationOriginal(changed); err == nil {
				t.Fatal("substituted original accepted")
			}
		})
	}
	rejected := o
	rejected.Result = scheduleJSON(liveResult{Error: "operation_aborted"})
	if _, success, err := mediaPublicationOriginal(rejected); err != nil || success {
		t.Fatal("refusal lost from history", err)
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
