package db

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/media"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type mediaPlaybackSourceFixture struct {
	run func(context.Context, media.SourceVerificationReference, func(context.Context, pgx.Tx, media.SourceVerifiedReader) error) error
}

func (f *mediaPlaybackSourceFixture) WithVerifiedSourceRead(ctx context.Context, ref media.SourceVerificationReference, read func(context.Context, pgx.Tx, media.SourceVerifiedReader) error) error {
	return f.run(ctx, ref, read)
}

type mediaPlaybackSourceReaderFixture struct {
	proof media.VerifiedSourceProof
	calls int
	ctx   context.Context
}

func (f *mediaPlaybackSourceReaderFixture) ReadVerifiedSource(ctx context.Context, ref media.SourceVerificationReference) (media.VerifiedSourceProof, error) {
	f.calls++
	f.ctx = ctx
	return f.proof, nil
}

type mediaPlaybackBorrowedTx struct{ pgx.Tx }

func TestMediaPlaybackBorrowedSourceTransaction(t *testing.T) {
	ref := media.SourceVerificationReference{TaskID: uuid.NewString()}
	for _, kind := range []string{"valid", "post-refusal", "swallowed-refusal", "duplicate", "missing", "unbounded", "extended", "nil-tx", "nil-reader", "typed-nil-reader", "canceled-after"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			actors := []string{uuid.NewString(), uuid.NewString()}
			original := withLiveAuthorityAnchors(ctx, actors[0])
			ctx = mediaPlaybackActorContext(original, actors[1])
			sort.Strings(actors)
			if !reflect.DeepEqual(ctx.Value(liveAuthorityAnchorKey{}).(liveAuthorityAnchorPlan).ids, actors) ||
				len(original.Value(liveAuthorityAnchorKey{}).(liveAuthorityAnchorPlan).ids) != 1 {
				t.Fatal("caller anchor union was replaced or mutated")
			}
			tx := &mediaPlaybackBorrowedTx{}
			reader := &mediaPlaybackSourceReaderFixture{}
			refusal := errors.New("original transaction refused")
			calls := 0
			var borrowed context.Context
			f := &mediaPlaybackSourceFixture{run: func(received context.Context, got media.SourceVerificationReference, read func(context.Context, pgx.Tx, media.SourceVerifiedReader) error) error {
				if received != ctx || got != ref {
					t.Fatal("source selector or original context changed")
				}
				if kind == "missing" {
					return nil
				}
				bound := received
				if kind == "unbounded" {
					bound = context.Background()
				}
				if kind == "extended" {
					var release context.CancelFunc
					bound, release = context.WithTimeout(context.Background(), time.Hour)
					defer release()
				}
				var transaction pgx.Tx = tx
				var proofReader media.SourceVerifiedReader = reader
				switch kind {
				case "nil-tx":
					transaction = nil
				case "nil-reader":
					proofReader = nil
				case "typed-nil-reader":
					var missing *mediaPlaybackSourceReaderFixture
					proofReader = missing
				}
				err := read(bound, transaction, proofReader)
				if borrowed != nil && !errors.Is(borrowed.Err(), context.Canceled) {
					t.Fatal("borrowed context escaped callback lifetime")
				}
				if kind == "duplicate" {
					_ = read(bound, tx, reader)
				}
				if kind == "post-refusal" {
					return refusal
				}
				if kind == "canceled-after" {
					cancel()
				}
				if kind == "swallowed-refusal" || kind == "duplicate" {
					return nil
				}
				return err
			}}
			err := mediaPlaybackSourceTransaction(ctx, f, ref, func(bound context.Context, received pgx.Tx, receivedReader media.SourceVerifiedReader) error {
				calls++
				borrowed = bound
				if received != tx || receivedReader != reader || !reflect.DeepEqual(bound.Value(liveAuthorityAnchorKey{}), ctx.Value(liveAuthorityAnchorKey{})) {
					t.Fatal("callback replaced the transaction, reader or actor anchors")
				}
				if kind == "swallowed-refusal" {
					return refusal
				}
				return nil
			})
			if kind == "valid" {
				if err != nil || calls != 1 {
					t.Fatal("same-transaction callback refused", err, calls)
				}
			} else if err == nil || calls > 1 {
				t.Fatal("invalid transaction produced success", kind, calls)
			}
			if (kind == "post-refusal" || kind == "swallowed-refusal") && !errors.Is(err, refusal) {
				t.Fatal("original refusal lost", err)
			}
			if kind == "canceled-after" && !errors.Is(err, context.Canceled) {
				t.Fatal("post-callback cancellation lost", err)
			}
		})
	}
}

func TestMediaPlaybackBorrowedReaderLifetime(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	ref := media.SourceVerificationReference{TaskID: uuid.NewString()}
	reader := &mediaPlaybackSourceReaderFixture{proof: media.VerifiedSourceProof{Reference: ref}}
	r := &mediaPlaybackTransaction{ctx: ctx, source: reader, reference: ref}
	if _, err := r.ReadVerifiedSource(context.Background(), ref); err != nil || reader.ctx != ctx || reader.calls != 1 {
		t.Fatal("original bounded source reader lost", err)
	}
	foreign := ref
	foreign.TaskID = uuid.NewString()
	if _, err := r.ReadVerifiedSource(ctx, foreign); !errors.Is(err, media.ErrRecovery) || reader.calls != 1 {
		t.Fatal("foreign source selector reached original reader", err)
	}
	r.close()
	if _, err := r.ReadVerifiedSource(context.Background(), ref); !errors.Is(err, media.ErrUnavailable) || reader.calls != 1 {
		t.Fatal("source reader escaped transaction", err)
	}
	if _, err := r.ReadPlayback(context.Background()); !errors.Is(err, media.ErrUnavailable) {
		t.Fatal("playback reader escaped transaction", err)
	}
}

func TestMediaPlaybackReadStoreDefaultUnavailable(t *testing.T) {
	session := identity.Session{ID: uuid.NewString(), Account: identity.Account{ID: uuid.NewString()}}
	for _, store := range []*MediaPlaybackReadStore{nil, NewMediaPlaybackReadStore(nil, nil, MediaReadOptions{}),
		NewMediaPlaybackReadStore(&MediaStore{}, nil, MediaReadOptions{Available: true})} {
		err := store.WithPlaybackRead(context.Background(), session, uuid.NewString(), uuid.NewString(), func(media.PlaybackReadTx) error {
			t.Fatal("unavailable original proof invoked callback")
			return nil
		})
		if !errors.Is(err, media.ErrUnavailable) {
			t.Fatal("missing publication/source dependencies became authority", err)
		}
	}
}

func TestMediaPlaybackSourceCurrentBinding(t *testing.T) {
	ref := media.SourceVerificationReference{TaskID: uuid.NewString(), ResultOperationID: uuid.NewString()}
	resource := MediaPlaybackResource{RecordingID: uuid.NewString(), PartID: uuid.NewString(), Environment: "local", VerificationID: ref.ResultOperationID,
		SourceKey: strings.Repeat("a", 64), SourceGeneration: 1, StreamGeneration: 2, HoldRevision: 3}
	source := media.VerifiedSourceProof{Reference: ref, Confirmed: true, RecoveryEpoch: 4, HoldRevision: 3,
		Object: media.SourceObject{SHA256: strings.Repeat("b", 64), Receipt: media.ObjectReceipt{Object: media.ObjectSpec{Environment: "local",
			SourceKey: resource.SourceKey, Generation: 1}}}}
	publication := MediaPlaybackPublicationRead{Epoch: 4, Publication: media.PlaybackPublication{Input: media.PublicationInput{ExpectedBinding: media.Binding{
		RecordingID: resource.RecordingID, PartID: resource.PartID, Environment: "local", SourceKey: resource.SourceKey,
		SourceSHA256: source.Object.SHA256, Generation: 2, SourceGeneration: 1}}}}
	proof := learningProof{Security: securityHistory{Epoch: 4}, Finance: financialHistory{Epoch: 4, Revision: 5}}
	for _, kind := range []string{"valid", "unconfirmed", "held", "result", "generation", "delivery", "hold", "epoch", "finance", "hash", "recording", "environment"} {
		t.Run(kind, func(t *testing.T) {
			v, s, p, h := resource, source, publication, proof
			switch kind {
			case "unconfirmed":
				s.Confirmed = false
			case "held":
				s.Held = true
			case "result":
				v.VerificationID = uuid.NewString()
			case "generation":
				v.SourceGeneration++
			case "delivery":
				v.StreamGeneration++
			case "hold":
				v.HoldRevision++
			case "epoch":
				p.Epoch++
			case "finance":
				h.Finance.Epoch++
			case "hash":
				s.Object.SHA256 = strings.Repeat("c", 64)
			case "recording":
				v.RecordingID = uuid.NewString()
			case "environment":
				v.Environment = "foreign"
			}
			err := mediaPlaybackSourceBinding(v, p, s, ref, h)
			if kind == "valid" && err != nil || kind != "valid" && !errors.Is(err, media.ErrRecovery) {
				t.Fatal("source/current authority join", kind, err)
			}
		})
	}
}

func TestMediaPlaybackSnapshotHashRetainsAuthority(t *testing.T) {
	original := media.PlaybackSnapshot{Role: "student", Revision: 1, RecoveryEpoch: 1, HoldRevision: 1}
	want := mediaPlaybackSnapshotHash(original)
	read := original
	read.CheckedAt, read.Access.CheckedAt = time.Now(), time.Now()
	read.Session.RefreshCiphertext, read.Session.CSRFToken = []byte("fixture-secret"), "fixture-csrf"
	if mediaPlaybackSnapshotHash(read) != want {
		t.Fatal("read clocks or transport secrets changed authority identity")
	}
	for _, change := range []func(*media.PlaybackSnapshot){func(v *media.PlaybackSnapshot) { v.HoldRevision++ },
		func(v *media.PlaybackSnapshot) { v.Session.Generation++ }, func(v *media.PlaybackSnapshot) { v.Role = "admin" },
		func(v *media.PlaybackSnapshot) { v.FinanceRevision++ }, func(v *media.PlaybackSnapshot) { v.Publication.ResultSHA256 = strings.Repeat("d", 64) }} {
		current := original
		change(&current)
		if mediaPlaybackSnapshotHash(current) == want {
			t.Fatal("changed current authority retained old digest")
		}
	}
}

func TestDisposableMediaPlaybackCurrentResourceJoin(t *testing.T) {
	f, work, _ := mediaMetadataFixture(t)
	tx, err := f.media.live.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	resource, err := mediaPlaybackResourceAt(f.ctx, tx, work.Transfer.RecordingID, work.Transfer.PartID)
	if err != nil || resource.RecordingID != work.Transfer.RecordingID || resource.PartID != work.Transfer.PartID || resource.BatchID != f.batch ||
		resource.SourceKey != work.Transfer.Object.SourceKey || resource.SourceGeneration != 1 || resource.StreamGeneration != 0 ||
		resource.VerificationID != "" || resource.Visible || resource.Removed || resource.HoldRevision != 1 {
		t.Fatal("original inventory was not preserved as unpublished", resource, err)
	}
	if _, err = mediaPlaybackResourceAt(f.ctx, tx, resource.RecordingID, uuid.NewString()); !errors.Is(err, media.ErrNotFound) {
		t.Fatal("foreign part acquired resource projection", err)
	}
}
