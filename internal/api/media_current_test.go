package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/entitlements"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/media"
)

// Original receipt authority is fixture-only; service, repository and route are real.
type mediaCurrentHTTPStore struct {
	snapshot     media.PlaybackSnapshot
	proof        media.VerifiedSourceProof
	transactions int
}

func (s *mediaCurrentHTTPStore) WithPlaybackRead(ctx context.Context, session identity.Session, recording, part string, read func(media.PlaybackReadTx) error) error {
	s.transactions++
	if session.ID != s.snapshot.Session.ID || recording != financeTestID || part != mediaTestPart {
		return media.ErrNotFound
	}
	return read(s)
}
func (s *mediaCurrentHTTPStore) ReadPlayback(context.Context) (media.PlaybackSnapshot, error) {
	return s.snapshot, nil
}
func (s *mediaCurrentHTTPStore) ReadVerifiedSource(_ context.Context, ref media.SourceVerificationReference) (media.VerifiedSourceProof, error) {
	if ref != s.proof.Reference {
		return media.VerifiedSourceProof{}, media.ErrRecovery
	}
	return s.proof, nil
}

type mediaCurrentHTTPSigner struct {
	calls int
	after func()
}

func (s *mediaCurrentHTTPSigner) Sign(_ context.Context, uid string, expires time.Time) (media.SignedPlayback, error) {
	s.calls++
	if s.after != nil {
		s.after()
	}
	return media.SignedPlayback{UID: uid, Value: "e30.e30.YQ", ExpiresAt: expires.Truncate(time.Second)}, nil
}

func mediaCurrentHTTPPointer[T any](v T) *T { return &v }
func mediaCurrentHTTPHash(t *testing.T, v any) string {
	t.Helper()
	body, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(body)
	return hex.EncodeToString(hash[:])
}

func mediaCurrentHTTPSetup(t *testing.T) (*mediaHTTPFixture, *mediaCurrentHTTPStore, *mediaCurrentHTTPSigner) {
	t.Helper()
	f := newMediaHTTPFixture()
	observed := f.repo.page.ServerNow
	now := observed.Add(4 * time.Second)
	session := f.auth.session
	session.Account = identity.Account{ID: financeTestID, EmailVerified: true, ProfileComplete: true}
	session.Key = identity.Key{Issuer: "https://identity.example", Subject: "fixture-subject"}
	session.AccessExpiresAt, session.IdleExpiresAt, session.AbsoluteExpiresAt = now.Add(time.Hour), now.Add(time.Hour), now.Add(time.Hour)
	f.auth.session = session
	source := live.RecordingIdentity{AccountID: "source-account", OwnerID: "owner", MeetingID: "meeting", OccurrenceID: "occurrence", FileID: "file"}
	key, err := media.SourceKey("local", source)
	if err != nil {
		t.Fatal(err)
	}
	object := media.SourceObject{Receipt: media.ObjectReceipt{Object: media.ObjectSpec{Environment: "local", SourceKey: key, Source: source,
		Bucket: "private-originals", Key: "fixture-original", SourceValidator: "validator", Generation: 1, Size: 1024},
		Version: "version", ETag: "etag", Size: 1024, ObservedAt: observed}, SHA256: strings.Repeat("b", 64), VerifiedAt: observed}
	write := media.SourceWriteReceipt{Intent: media.UploadIntent{Version: 1, Object: object.Receipt.Object, DispatchID: financeTestKey}, Receipt: object.Receipt}
	ref := media.SourceVerificationReference{TaskID: mediaTestPart, ResultOperationID: financeTestID, ResultSHA256: strings.Repeat("a", 64),
		WriteOperationID: financeTestKey, WriteReceiptSHA256: mediaCurrentHTTPHash(t, write)}
	binding := media.Binding{Environment: "local", RecordingID: financeTestID, PartID: mediaTestPart, SourceKey: key, SourceSHA256: object.SHA256, Generation: 3, SourceGeneration: 1}
	asset := media.StreamAsset{AccountID: "stream-account", UID: strings.Repeat("c", 32), Marker: "fixture-marker", Binding: binding,
		State: "ready", PctComplete: "100", ReadyToStream: mediaCurrentHTTPPointer(true), SignedOnly: mediaCurrentHTTPPointer(true),
		DurationSeconds: mediaCurrentHTTPPointer(60.0), ObservedAt: observed}
	assetHash, err := media.AssetDigest(asset)
	if err != nil {
		t.Fatal(err)
	}
	evidence := media.MediaEvidence{Input: media.ProbeInput{Binding: binding, AccountID: asset.AccountID, UID: asset.UID, AssetSHA256: assetHash,
		ManifestSHA256: strings.Repeat("d", 64), SourceDurationMillis: 60000, DeliveryDurationMillis: 60000, PolicyVersion: media.ProbePolicyVersion},
		Coverage: "sampled", VerifierVersion: "fixture-verifier-v1", ImageSHA256: strings.Repeat("e", 64)}
	for _, target := range []media.ProbeTarget{media.SourceTarget, media.DeliveryTarget} {
		for _, window := range []media.SampleWindow{{Position: media.Beginning, StartMillis: 0, EndMillis: 2000}, {Position: media.Interior, StartMillis: 29000, EndMillis: 31000}, {Position: media.End, StartMillis: 58000, EndMillis: 60000}} {
			evidence.Samples = append(evidence.Samples, media.DecodedSample{Target: target, Window: window, BytesSHA256: strings.Repeat("f", 64), ObservedAt: observed,
				Video: media.TrackEvidence{State: media.TrackDecoded, Codec: "h264", InputSHA256: strings.Repeat("f", 64), Frames: 2,
					FirstFrameMillis: window.StartMillis, LastFrameMillis: window.EndMillis - 1, Width: 320, Height: 240},
				Audio: media.TrackEvidence{State: media.TrackDecoded, Index: 1, Codec: "aac", InputSHA256: strings.Repeat("f", 64), Frames: 2,
					FirstFrameMillis: window.StartMillis, LastFrameMillis: window.EndMillis - 1, Channels: 2, SampleRate: 48000}})
		}
	}
	post := asset
	post.ObservedAt = observed.Add(3 * time.Second)
	purchase := observed.Add(-time.Hour)
	expires, _ := entitlements.AccessExpiresAt(purchase)
	store := &mediaCurrentHTTPStore{snapshot: media.PlaybackSnapshot{Session: session, Role: "student", BatchID: mediaTestBatch,
		Revision: 2, VisibilityRevision: 1, RecoveryEpoch: 1, HoldRevision: 1, SecurityRevision: 1, FinanceRevision: 1,
		Visible: true, PurchaseConfirmed: true, Enrollment: entitlements.Active, Source: object, CheckedAt: now,
		Access: live.LearningAccess{AccountID: financeTestID, BatchID: mediaTestBatch, CourseID: mediaTestPart, OrderID: financeTestKey,
			OperationID: financeTestKey, PaymentID: "pay_fixture", PurchaseConfirmedAt: purchase, ExpiresAt: expires, CheckedAt: now,
			Authority: live.Authority{AccountID: financeTestID, Issuer: session.Key.Issuer, Subject: session.Key.Subject}},
		Publication: media.PlaybackPublication{OperationID: financeTestKey, ResultSHA256: strings.Repeat("9", 64), PreparationOperationID: financeTestID,
			DecodeOperationID: mediaTestPart, Source: ref, Confirmed: true, ProbeConfirmedAt: observed.Add(time.Second), ReadStartedAt: observed.Add(2 * time.Second), PublishedAt: post.ObservedAt, PostProbe: post,
			Input: media.PublicationInput{Asset: asset, ExpectedBinding: binding, ExpectedAccountID: asset.AccountID, ExpectedUID: asset.UID, ExpectedMarker: asset.Marker,
				SourceDurationMillis: 60000, Evidence: evidence, Visible: true}}},
		proof: media.VerifiedSourceProof{Reference: ref, Write: write, Object: object, ReadbackBytes: object.Receipt.Size, ReadbackSHA256: object.SHA256,
			ReadbackResultSHA256: ref.ResultSHA256, RecoveryEpoch: 1, HoldRevision: 1, Confirmed: true, CheckedAt: now}}
	repository, err := media.NewCurrentPlaybackRepository(media.CurrentPlaybackConfig{Available: true, Environment: "local", StreamAccountID: "stream-account"}, store, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	signer := &mediaCurrentHTTPSigner{}
	f.options.Playback, err = media.NewPlaybackService(media.PlaybackConfig{Available: true, CustomerOrigin: mediaTestPlayerOrigin}, repository, signer, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	return f, store, signer
}

func TestMediaCurrentPlaybackRouteRechecksPurchaseAndOriginalSource(t *testing.T) {
	for _, kind := range []string{"student", "instructor", "admin", "super_admin", "no-purchase", "wrong-role", "wrong-batch", "revoked", "partial-readback", "unconfirmed-publication", "sign-revocation", "sign-hide", "sign-source-replacement"} {
		t.Run(kind, func(t *testing.T) {
			f, store, signer := mediaCurrentHTTPSetup(t)
			want, signs := 403, 0
			switch kind {
			case "student", "instructor", "admin", "super_admin":
				f.accounts.account.Role, store.snapshot.Role = kind, kind
				want, signs = 200, 1
			case "no-purchase":
				store.snapshot.PurchaseConfirmed = false
			case "wrong-role":
				store.snapshot.Role = "guest"
			case "wrong-batch":
				store.snapshot.Access.BatchID = mediaTestPart
			case "revoked":
				store.snapshot.Enrollment = entitlements.Revoked
			case "partial-readback":
				store.proof.ReadbackBytes--
				want = 503
			case "unconfirmed-publication":
				store.snapshot.Publication.Confirmed = false
				want = 409
			case "sign-revocation":
				signer.after = func() { store.snapshot.Enrollment = entitlements.Revoked }
				signs = 1
			case "sign-hide":
				signer.after = func() { store.snapshot.Visible = false }
				signs = 1
			case "sign-source-replacement":
				signer.after = func() { store.snapshot.Source.Receipt.Version = "replacement" }
				want, signs = 503, 1
			}
			response := f.request("POST", "/v1/recordings/"+financeTestID+"/playback-tokens", mediaPlaybackBody)
			if response.Code != want || signer.calls != signs || response.Header().Get("Cache-Control") != "private, no-store" {
				t.Fatalf("current playback route: status=%d want=%d signs=%d want=%d", response.Code, want, signer.calls, signs)
			}
			if want == 200 {
				grant := mediaResponse[media.PlaybackGrant](t, response)
				if grant.PlayerURL != mediaTestPlayerOrigin+"/e30.e30.YQ/iframe" || grant.Generation != 3 || store.transactions != 2 {
					t.Fatal("original grant or confirm transaction missing")
				}
			} else if strings.Contains(response.Body.String(), "e30.e30.YQ") || strings.Contains(response.Body.String(), "fixture-original") {
				t.Fatal("refused capability escaped")
			}
		})
	}
}
