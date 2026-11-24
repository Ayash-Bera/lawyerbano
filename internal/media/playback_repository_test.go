package media

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/entitlements"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
)

// This fixture exercises the consumer contract; it is not a source or SQL receipt.
type currentPlaybackFixture struct {
	mu                          sync.Mutex
	clock                       time.Time
	snapshot                    PlaybackSnapshot
	proof                       VerifiedSourceProof
	afterProof                  func()
	afterTx                     func()
	txErr                       error
	reads, proofs, transactions int
}

func (f *currentPlaybackFixture) now() time.Time { f.mu.Lock(); defer f.mu.Unlock(); return f.clock }
func (f *currentPlaybackFixture) change(fn func(*PlaybackSnapshot)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(&f.snapshot)
}
func (f *currentPlaybackFixture) WithPlaybackRead(ctx context.Context, _ identity.Session, _, _ string, fn func(PlaybackReadTx) error) error {
	f.transactions++
	if err := fn(f); err != nil {
		return err
	}
	if f.afterTx != nil {
		f.afterTx()
	}
	return f.txErr
}
func (f *currentPlaybackFixture) ReadPlayback(context.Context) (PlaybackSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	v := f.snapshot
	v.CheckedAt, v.Access.CheckedAt = f.clock, f.clock
	return v, nil
}
func (f *currentPlaybackFixture) ReadVerifiedSource(_ context.Context, reference SourceVerificationReference) (VerifiedSourceProof, error) {
	f.proofs++
	if reference != f.proof.Reference {
		return VerifiedSourceProof{}, ErrNotFound
	}
	if f.afterProof != nil {
		f.afterProof()
	}
	p := f.proof
	p.CheckedAt = f.now()
	return p, nil
}

func currentPlaybackSetup(t *testing.T) (*CurrentPlaybackRepository, *currentPlaybackFixture, identity.Session, PlaybackRequest) {
	t.Helper()
	s, request, legacy := playbackFixture()
	input := publication()
	object := SourceObject{Receipt: ObjectReceipt{Object: objectSpec(1024), Version: "source-version", ETag: "source-etag", Size: 1024, ObservedAt: observed},
		SHA256: input.ExpectedBinding.SourceSHA256, VerifiedAt: observed}
	write := SourceWriteReceipt{Intent: UploadIntent{Version: 1, Object: object.Receipt.Object, DispatchID: operationID}, Receipt: object.Receipt}
	writeHash, _ := digest(write)
	ref := SourceVerificationReference{TaskID: partID, ResultOperationID: recordingID, ResultSHA256: strings.Repeat("a", 64),
		WriteOperationID: operationID, WriteReceiptSHA256: writeHash}
	post := input.Asset
	post.ObservedAt = observed.Add(3 * time.Second)
	purchase := observed.Add(-24 * time.Hour)
	expires, _ := entitlements.AccessExpiresAt(purchase)
	f := &currentPlaybackFixture{clock: observed.Add(4 * time.Second), snapshot: PlaybackSnapshot{
		Session: s, Role: "student", BatchID: operationID, Revision: request.ExpectedRevision, VisibilityRevision: 4,
		RecoveryEpoch: 1, HoldRevision: 1, SecurityRevision: 1, FinanceRevision: 1, Visible: true, PurchaseConfirmed: true, Enrollment: entitlements.Active,
		Access: live.LearningAccess{AccountID: s.Account.ID, BatchID: operationID, CourseID: partID, OrderID: recordingID,
			PaymentID: "pay_fixture", OperationID: operationID, PurchaseConfirmedAt: purchase, ExpiresAt: expires, Authority: legacy.work.Authority}, Source: object,
		Publication: PlaybackPublication{OperationID: operationID, ResultSHA256: strings.Repeat("b", 64), PreparationOperationID: partID,
			DecodeOperationID: recordingID, Source: ref, Input: input, PostProbe: post, ProbeConfirmedAt: observed.Add(time.Second),
			ReadStartedAt: observed.Add(2 * time.Second), PublishedAt: observed.Add(3 * time.Second), Confirmed: true}},
		proof: VerifiedSourceProof{Reference: ref, Write: write, Object: object, ReadbackBytes: 1024, ReadbackSHA256: object.SHA256,
			ReadbackResultSHA256: ref.ResultSHA256, RecoveryEpoch: 1, HoldRevision: 1, Confirmed: true}}
	request.ExpectedGeneration = input.ExpectedBinding.Generation
	r, err := NewCurrentPlaybackRepository(CurrentPlaybackConfig{Available: true, Environment: "local", StreamAccountID: "stream-account"}, f, f.now)
	if err != nil {
		t.Fatal(err)
	}
	return r, f, s, request
}

func TestCurrentPlaybackPurchasedRolesRemainSeparateFromStaffActions(t *testing.T) {
	for _, role := range []string{"student", "admin", "super_admin", "instructor"} {
		t.Run(role, func(t *testing.T) {
			r, f, s, req := currentPlaybackSetup(t)
			f.snapshot.Role = role
			work, err := r.AuthorizePlayback(context.Background(), s, recordingID, req)
			if err != nil || !hexString(work.AuthorizationSHA256, 64) || f.reads != 2 || f.proofs != 1 {
				t.Fatalf("purchased role refused: %v", err)
			}
			confirmed, err := r.ConfirmPlayback(context.Background(), s, work)
			if err != nil || confirmed != work || f.transactions != 2 {
				t.Fatalf("fresh proof refused: %v", err)
			}
			f.snapshot.PurchaseConfirmed = false
			if got, err := r.AuthorizePlayback(context.Background(), s, recordingID, req); !errors.Is(err, identity.ErrForbidden) || got != (PlaybackWork{}) {
				t.Fatal("staff role bypassed purchase")
			}
		})
	}
}

func TestCurrentPlaybackDeniesInvalidCurrentAuthority(t *testing.T) {
	cases := map[string]func(*PlaybackSnapshot){
		"wrong-role":          func(v *PlaybackSnapshot) { v.Role = "guest" },
		"foreign-purchase":    func(v *PlaybackSnapshot) { v.Access.AccountID = partID },
		"foreign-batch":       func(v *PlaybackSnapshot) { v.Access.BatchID = partID },
		"full-refund-revoked": func(v *PlaybackSnapshot) { v.Enrollment = entitlements.Revoked },
		"suspended":           func(v *PlaybackSnapshot) { v.Enrollment = entitlements.Suspended },
		"expired-purchase": func(v *PlaybackSnapshot) {
			v.Access.PurchaseConfirmedAt = observed.AddDate(-6, 0, 0)
			v.Access.ExpiresAt, _ = entitlements.AccessExpiresAt(v.Access.PurchaseConfirmedAt)
		},
		"session-generation":  func(v *PlaybackSnapshot) { v.Session.Generation++ },
		"session-revoked":     func(v *PlaybackSnapshot) { v.Session.Revoked = true },
		"session-expired":     func(v *PlaybackSnapshot) { v.Session.IdleExpiresAt = observed },
		"blocked-account":     func(v *PlaybackSnapshot) { v.Session.Account.Disabled = true },
		"hidden":              func(v *PlaybackSnapshot) { v.Visible = false },
		"removed":             func(v *PlaybackSnapshot) { v.Removed = true },
		"held":                func(v *PlaybackSnapshot) { v.Held = true },
		"wrong-revision":      func(v *PlaybackSnapshot) { v.Revision++ },
		"pending-publication": func(v *PlaybackSnapshot) { v.Publication.Confirmed = false },
		"unready-postprobe":   func(v *PlaybackSnapshot) { v.Publication.PostProbe.PctComplete = "39" },
		"public-postprobe":    func(v *PlaybackSnapshot) { v.Publication.PostProbe.SignedOnly = pointer(false) },
		"wrong-source":        func(v *PlaybackSnapshot) { v.Source.Receipt.Version = "replaced" },
		"source-generation":   func(v *PlaybackSnapshot) { v.Source.Receipt.Object.Generation++ },
		"wrong-epoch":         func(v *PlaybackSnapshot) { v.RecoveryEpoch++ },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			r, f, s, req := currentPlaybackSetup(t)
			mutate(&f.snapshot)
			if work, err := r.AuthorizePlayback(context.Background(), s, recordingID, req); err == nil || work != (PlaybackWork{}) {
				t.Fatal("invalid current authority accepted")
			}
		})
	}
}

func TestCurrentPlaybackReloadsAfterProofWaitAndTransactionCompletion(t *testing.T) {
	for _, kind := range []string{"revoked-after-proof", "revision-after-proof", "expires-at-completion", "transaction-failed", "canceled"} {
		t.Run(kind, func(t *testing.T) {
			r, f, s, req := currentPlaybackSetup(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch kind {
			case "revoked-after-proof":
				f.afterProof = func() { f.snapshot.Enrollment = entitlements.Revoked }
			case "revision-after-proof":
				f.afterProof = func() { f.snapshot.FinanceRevision++ }
			case "expires-at-completion":
				f.afterTx = func() { f.clock = s.IdleExpiresAt }
			case "transaction-failed":
				f.txErr = ErrRecovery
			case "canceled":
				f.afterProof = cancel
			}
			if work, err := r.AuthorizePlayback(ctx, s, recordingID, req); err == nil || work != (PlaybackWork{}) {
				t.Fatal("wait or transaction failure escaped")
			}
		})
	}
}

func TestCurrentPlaybackDiscardsSignedTokenAfterAuthorityChange(t *testing.T) {
	for _, kind := range []string{"revoked", "source-replaced", "publication-result", "visibility", "session-generation", "recovery-epoch", "unchanged-retained-access"} {
		t.Run(kind, func(t *testing.T) {
			r, f, s, req := currentPlaybackSetup(t)
			entered, release := make(chan struct{}), make(chan struct{})
			signer := playbackSignerFunc(func(ctx context.Context, uid string, expiry time.Time) (SignedPlayback, error) {
				close(entered)
				select {
				case <-release:
					return SignedPlayback{UID: uid, Value: "e30.e30.YQ", ExpiresAt: expiry.Truncate(time.Second)}, nil
				case <-ctx.Done():
					return SignedPlayback{}, ctx.Err()
				}
			})
			service, err := NewPlaybackService(PlaybackConfig{Available: true, CustomerOrigin: "https://customer-example.cloudflarestream.com"}, r, signer, f.now)
			if err != nil {
				t.Fatal(err)
			}
			type result struct {
				grant PlaybackGrant
				err   error
			}
			done := make(chan result, 1)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			go func() { g, e := service.Grant(ctx, s, recordingID, req); done <- result{g, e} }()
			select {
			case <-entered:
			case v := <-done:
				t.Fatalf("signer not reached: %v", v.err)
			case <-ctx.Done():
				t.Fatal("signer entry timeout")
			}
			f.change(func(v *PlaybackSnapshot) {
				switch kind {
				case "revoked":
					v.Enrollment = entitlements.Revoked
				case "source-replaced":
					v.Source.Receipt.Version = "other"
				case "publication-result":
					v.Publication.ResultSHA256 = strings.Repeat("f", 64)
				case "visibility":
					v.VisibilityRevision++
				case "session-generation":
					v.Session.Generation++
				case "recovery-epoch":
					v.RecoveryEpoch++
				}
			})
			close(release)
			v := <-done
			if kind == "unchanged-retained-access" {
				if v.err != nil || v.grant.PlayerURL == "" {
					t.Fatalf("current retained access denied: %v", v.err)
				}
			} else if v.err == nil || v.grant != (PlaybackGrant{}) {
				t.Fatal("stale signature released")
			}
		})
	}
}

func TestCurrentPlaybackProofAndConfiguredAccountRefusals(t *testing.T) {
	for _, kind := range []string{"unconfirmed", "partial", "write-id", "write-hash", "result-hash", "hash", "hold", "account", "environment", "disabled"} {
		t.Run(kind, func(t *testing.T) {
			r, f, s, req := currentPlaybackSetup(t)
			switch kind {
			case "unconfirmed":
				f.proof.Confirmed = false
			case "partial":
				f.proof.ReadbackBytes--
			case "write-id":
				f.proof.Write.Intent.DispatchID = partID
			case "write-hash":
				f.proof.Reference.WriteReceiptSHA256 = strings.Repeat("d", 64)
			case "result-hash":
				f.proof.ReadbackResultSHA256 = strings.Repeat("d", 64)
			case "hash":
				f.proof.ReadbackSHA256 = strings.Repeat("d", 64)
			case "hold":
				f.proof.Held = true
			case "account":
				r.config.StreamAccountID = "other"
			case "environment":
				r.config.Environment = "other"
			case "disabled":
				r.config.Available = false
			}
			if work, err := r.AuthorizePlayback(context.Background(), s, recordingID, req); err == nil || work != (PlaybackWork{}) {
				t.Fatal("unproven source or configured fence accepted")
			}
		})
	}
}
