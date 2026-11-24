package db

import (
	"context"
	"crypto/sha256"
	"encoding"
	"encoding/hex"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/media"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// These fixtures exercise associations and callback lifetime, without SQL or journal authority.
type verifiedSourceFixture struct {
	terminal, begin, complete mediaState
	ref                       media.SourceVerificationReference
	now                       time.Time
}

func newVerifiedSourceFixture(t *testing.T) verifiedSourceFixture {
	t.Helper()
	at := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	file := live.RecordingFile{Source: live.RecordingIdentity{AccountID: "synthetic-account", OwnerID: "synthetic-owner", MeetingID: "123456789", OccurrenceID: "synthetic-occurrence", FileID: "synthetic-file"}, Layout: media.DefaultLayout, Type: "MP4", Status: "completed", StartsAt: at.Add(-time.Hour), EndsAt: at.Add(-time.Minute), Size: 1024, ObservedAt: at}
	key, err := media.SourceKey("local", file.Source)
	if err != nil {
		t.Fatal(err)
	}
	object := media.ObjectSpec{Environment: "local", SourceKey: key, Bucket: "synthetic-media", Key: "media/sources/local/" + key + "/1", Source: file.Source, SourceValidator: "synthetic-version", Generation: 1, Size: file.Size}
	upload := media.UploadCheckpoint{Object: object, UploadID: "synthetic-upload", Generation: 1}
	w := media.Work{TaskID: uuid.NewString(), OperationID: uuid.NewString(), MutationOperationID: uuid.NewString(), ClassID: uuid.NewString(), BatchID: uuid.NewString(), ClassRevision: 1, Revision: 1, Authority: live.Authority{AccountID: uuid.NewString(), Issuer: "https://identity.invalid", Subject: "synthetic-subject"}, CheckedAt: at, Stage: media.StageTransfer,
		Transfer: &media.TransferWork{RecordingID: uuid.NewString(), PartID: uuid.NewString(), File: file, Object: object, Step: media.TransferBegin}}
	w.RequestSHA256, err = media.WorkRequestDigest(w)
	if err != nil {
		t.Fatal(err)
	}
	r, err := mediaMakeRequest(w, uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	f := verifiedSourceFixture{}
	for i := 0; i < 3; i++ {
		claim := &mediaClaim{Version: 2, TaskID: r.Work.TaskID, MutationID: r.Work.MutationOperationID, RequestSHA256: r.Work.RequestSHA256, PlanSHA256: mediaDigest(r.Plan), ClaimedAt: r.Work.CheckedAt.Add(time.Second)}
		observed := claim.ClaimedAt.Add(time.Second)
		result := mediaObserved(r.Work, observed)
		cp := media.TransferCheckpoint{TaskID: r.Work.TaskID, OperationID: r.Work.OperationID, Object: object, Upload: upload, Step: r.Work.Transfer.Step, ObservedAt: observed}
		switch cp.Step {
		case media.TransferBegin:
		case media.TransferParts:
			cp.Parts = []media.PartReceipt{{Number: 1, Offset: 0, Size: 1024, SHA256: hex.EncodeToString(hashBytes(make([]byte, 1024))), ETag: "synthetic-part"}}
			cp.PrefixSHA256, err = media.PartPrefixDigest(object, cp.Parts)
		case media.TransferComplete:
			cp.Completed = &media.ObjectReceipt{Object: object, Version: "synthetic-version", ETag: "synthetic-object", Size: 1024, ObservedAt: observed}
			cp.ManifestSHA256, err = media.PartManifestDigest(object, r.Work.Transfer.RetainedParts)
		default:
			t.Fatal("unexpected transfer stage", cp.Step)
		}
		if err != nil {
			t.Fatal(err)
		}
		result.Transfer = &cp
		if err = mediaValidateResult(r, claim, result, observed); err != nil {
			t.Fatal("fixture transfer result", err)
		}
		r.ResultBody, err = mediaResultBody(result)
		if err != nil {
			t.Fatal(err)
		}
		state := mediaState{Request: r, Work: r.Work, Claim: claim, Result: &result}
		if i == 0 {
			f.begin = state
		}
		if i == 2 {
			f.complete = state
		}
		r, err = mediaSuccessorRequest(r, result, observed.Add(time.Second))
		if err != nil {
			t.Fatal("fixture successor", err)
		}
	}
	if r.Work.Verification == nil {
		t.Fatal("fixture did not reach verification")
	}
	h := sha256.New()
	_, _ = h.Write(make([]byte, 1024))
	state, err := h.(encoding.BinaryMarshaler).MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	f.now = r.Work.CheckedAt.Add(2 * time.Second)
	cp := media.ReadbackCheckpoint{Object: r.Work.Verification.Object, ManifestSHA256: r.Work.Verification.ManifestSHA256, VerifiedOffset: 1024, StateFormat: media.ReadbackStateFormat, SHA256State: state, StateSHA256: hex.EncodeToString(hashBytes(state)), PrefixSHA256: hex.EncodeToString(h.Sum(nil)), ObservedAt: f.now}
	result := mediaObserved(r.Work, f.now)
	result.Verification = &media.VerificationResult{Source: media.SourceObject{Receipt: cp.Object, SHA256: cp.PrefixSHA256, VerifiedAt: cp.ObservedAt}, Checkpoint: cp}
	r.ResultBody, err = mediaResultBody(result)
	if err != nil {
		t.Fatal(err)
	}
	f.terminal = mediaState{Request: r, Work: r.Work, Result: &result, Readback: &mediaReadback{Checkpoint: cp, Confirmed: true}}
	write := media.SourceWriteReceipt{Intent: media.UploadIntent{Version: 1, Object: object, DispatchID: f.begin.Claim.MutationID}, Receipt: cp.Object}
	f.ref = media.SourceVerificationReference{TaskID: r.Work.TaskID, ResultOperationID: r.Plan.ResultID, ResultSHA256: hex.EncodeToString(hashBytes(r.ResultBody)), WriteOperationID: f.begin.Claim.MutationID, WriteReceiptSHA256: mediaDigest(write)}
	return f
}

func (f verifiedSourceFixture) proof() (media.VerifiedSourceProof, error) {
	return mediaVerifiedSourceAssociation(f.terminal, f.begin, f.complete, f.ref, 3, 4, f.now)
}

func TestMediaVerifiedSourceOriginalAssociations(t *testing.T) {
	f := newVerifiedSourceFixture(t)
	proof, err := f.proof()
	if err != nil || !proof.Confirmed || proof.Held || proof.Reference != f.ref || proof.RecoveryEpoch != 3 || proof.HoldRevision != 4 || proof.Write.Intent.DispatchID != f.begin.Claim.MutationID || proof.Object != f.terminal.Result.Verification.Source || proof.ReadbackBytes != 1024 {
		t.Fatal("complete fixture association", proof, err)
	}
	if f.ref.ResultSHA256 == f.ref.WriteReceiptSHA256 || f.ref.WriteOperationID == f.complete.Claim.MutationID {
		t.Fatal("fixture must distinguish raw result, receipt and original Begin")
	}
	cases := map[string]func(*verifiedSourceFixture){
		"task":                  func(f *verifiedSourceFixture) { f.ref.TaskID = uuid.NewString() },
		"result original":       func(f *verifiedSourceFixture) { f.ref.ResultOperationID = uuid.NewString() },
		"raw result hash":       func(f *verifiedSourceFixture) { f.ref.ResultSHA256 = f.ref.WriteReceiptSHA256 },
		"receipt hash":          func(f *verifiedSourceFixture) { f.ref.WriteReceiptSHA256 = f.ref.ResultSHA256 },
		"complete is not Begin": func(f *verifiedSourceFixture) { f.ref.WriteOperationID = f.complete.Claim.MutationID },
		"raw result changed": func(f *verifiedSourceFixture) {
			f.terminal.Request.ResultBody = append(f.terminal.Request.ResultBody, ' ')
		},
		"unconfirmed readback": func(f *verifiedSourceFixture) { f.terminal.Readback.Confirmed = false },
		"partial readback":     func(f *verifiedSourceFixture) { f.terminal.Readback.Checkpoint.VerifiedOffset-- },
		"readback digest":      func(f *verifiedSourceFixture) { f.terminal.Readback.Checkpoint.PrefixSHA256 = strings.Repeat("a", 64) },
		"missing result":       func(f *verifiedSourceFixture) { f.terminal.Result = nil },
		"missing Begin claim":  func(f *verifiedSourceFixture) { f.begin.Claim = nil },
		"replaced upload":      func(f *verifiedSourceFixture) { f.begin.Result.Transfer.Upload.UploadID = "replacement-upload" },
		"predecessor":          func(f *verifiedSourceFixture) { f.terminal.Request.Plan.PredecessorResultID = uuid.NewString() },
		"root":                 func(f *verifiedSourceFixture) { f.begin.Request.Plan.RootID = uuid.NewString() },
		"actor":                func(f *verifiedSourceFixture) { f.begin.Request.Work.Authority.AccountID = uuid.NewString() },
		"manifest":             func(f *verifiedSourceFixture) { f.complete.Result.Transfer.ManifestSHA256 = strings.Repeat("b", 64) },
		"future result":        func(f *verifiedSourceFixture) { f.now = f.now.Add(-time.Second) },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			changed := newVerifiedSourceFixture(t)
			change(&changed)
			got, err := changed.proof()
			if err == nil || got != (media.VerifiedSourceProof{}) {
				t.Fatal("substitution accepted", got, err)
			}
			restored := newVerifiedSourceFixture(t)
			if _, err := restored.proof(); err != nil {
				t.Fatal("restored fixture refused", err)
			}
		})
	}
}

type sourceCallbackFixtureTx struct{ pgx.Tx }

func TestMediaVerifiedSourceCallbackLifetime(t *testing.T) {
	f := newVerifiedSourceFixture(t)
	original, err := f.proof()
	if err != nil {
		t.Fatal(err)
	}
	ctx := withLiveAuthorityAnchors(context.Background(), uuid.NewString())
	tx := &sourceCallbackFixtureTx{}
	loads, callbacks := 0, 0
	var escaped media.SourceVerifiedReader
	load := func(got context.Context) (media.VerifiedSourceProof, error) {
		loads++
		if got != ctx {
			t.Fatal("original context changed")
		}
		return original, nil
	}
	err = mediaVerifiedSourceRead(ctx, tx, f.ref, load, func(got context.Context, gotTx pgx.Tx, reader media.SourceVerifiedReader) error {
		callbacks++
		escaped = reader
		if got != ctx || gotTx != tx || !reflect.DeepEqual(got.Value(liveAuthorityAnchorKey{}), ctx.Value(liveAuthorityAnchorKey{})) {
			t.Fatal("callback lost original context, anchors or transaction")
		}
		proof, err := reader.ReadVerifiedSource(got, f.ref)
		if err != nil || proof != original {
			t.Fatal("transaction-bound fixture read", proof, err)
		}
		wrong := f.ref
		wrong.WriteOperationID = uuid.NewString()
		before := loads
		if p, err := reader.ReadVerifiedSource(got, wrong); err == nil || p != (media.VerifiedSourceProof{}) || loads != before {
			t.Fatal("foreign reference reached loader")
		}
		return nil
	})
	if err != nil || callbacks != 1 || loads != 3 {
		t.Fatal("callback or final recheck missing", callbacks, loads, err)
	}
	if p, err := escaped.ReadVerifiedSource(ctx, f.ref); err == nil || p != (media.VerifiedSourceProof{}) || loads != 3 {
		t.Fatal("escaped reader remained usable", p, err)
	}
}

func TestMediaVerifiedSourceFinalCurrentness(t *testing.T) {
	f := newVerifiedSourceFixture(t)
	original, err := f.proof()
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(*media.VerifiedSourceProof){
		"epoch":            func(p *media.VerifiedSourceProof) { p.RecoveryEpoch++ },
		"hold revision":    func(p *media.VerifiedSourceProof) { p.HoldRevision++ },
		"hold":             func(p *media.VerifiedSourceProof) { p.Held = true },
		"confirmation":     func(p *media.VerifiedSourceProof) { p.Confirmed = false },
		"source bytes":     func(p *media.VerifiedSourceProof) { p.Object.SHA256 = strings.Repeat("a", 64) },
		"original receipt": func(p *media.VerifiedSourceProof) { p.Write.Intent.DispatchID = uuid.NewString() },
		"clock regression": func(p *media.VerifiedSourceProof) { p.CheckedAt = p.CheckedAt.Add(-time.Second) },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			current := original
			calls := 0
			load := func(context.Context) (media.VerifiedSourceProof, error) { return current, nil }
			callback := func(context.Context, pgx.Tx, media.SourceVerifiedReader) error { calls++; mutate(&current); return nil }
			if err := mediaVerifiedSourceRead(context.Background(), nil, f.ref, load, callback); err == nil || calls != 1 {
				t.Fatal("post-callback change accepted", err, calls)
			}
			current = original
			if err := mediaVerifiedSourceRead(context.Background(), nil, f.ref, load, func(context.Context, pgx.Tx, media.SourceVerifiedReader) error { return nil }); err != nil {
				t.Fatal("restored currentness refused", err)
			}
		})
	}
}

func TestMediaVerifiedSourceRefusalAndCancellation(t *testing.T) {
	f := newVerifiedSourceFixture(t)
	original, err := f.proof()
	if err != nil {
		t.Fatal(err)
	}
	load := func(context.Context) (media.VerifiedSourceProof, error) { return original, nil }
	refused := errors.New("current playback authority revoked")
	var escaped media.SourceVerifiedReader
	err = mediaVerifiedSourceRead(context.Background(), nil, f.ref, load, func(_ context.Context, _ pgx.Tx, r media.SourceVerifiedReader) error { escaped = r; return refused })
	if !errors.Is(err, refused) {
		t.Fatal("callback refusal lost", err)
	}
	if _, err = escaped.ReadVerifiedSource(context.Background(), f.ref); err == nil {
		t.Fatal("refused callback reader still active")
	}
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	err = mediaVerifiedSourceRead(ctx, nil, f.ref, func(context.Context) (media.VerifiedSourceProof, error) {
		calls++
		if calls == 2 {
			cancel()
		}
		return original, nil
	}, func(ctx context.Context, _ pgx.Tx, r media.SourceVerifiedReader) error {
		p, err := r.ReadVerifiedSource(ctx, f.ref)
		if !errors.Is(err, context.Canceled) || p != (media.VerifiedSourceProof{}) {
			t.Fatal("successful-read cancellation leaked proof", p, err)
		}
		return err
	})
	if !errors.Is(err, context.Canceled) || calls != 2 {
		t.Fatal("cancellation lost", calls, err)
	}
	var store *MediaStore
	called := false
	err = store.WithVerifiedSourceRead(context.Background(), f.ref, func(context.Context, pgx.Tx, media.SourceVerifiedReader) error { called = true; return nil })
	if err == nil || called {
		t.Fatal("absent real store reached callback", err)
	}
}
