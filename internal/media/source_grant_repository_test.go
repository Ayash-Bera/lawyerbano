package media

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

type currentGrantFixture struct {
	snapshot   SourceGrantSnapshot
	proof      VerifiedSourceProof
	clock      time.Time
	afterProof func()
	afterOpen  func()
	txErr      error
	body       *currentGrantBody
	opened     int
}

type currentGrantBody struct {
	io.Reader
	closes int
}

func (b *currentGrantBody) Close() error { b.closes++; return nil }
func (f *currentGrantFixture) WithSourceGrantRead(ctx context.Context, _ SourceGrantQuery, fn func(SourceGrantReadTx) error) error {
	if err := fn(f); err != nil {
		return err
	}
	return f.txErr
}
func (f *currentGrantFixture) ReadSourceGrant(context.Context) (SourceGrantSnapshot, error) {
	v := f.snapshot
	v.CheckedAt = f.clock
	return v, nil
}
func (f *currentGrantFixture) ReadVerifiedSource(_ context.Context, ref SourceVerificationReference) (VerifiedSourceProof, error) {
	if ref != f.proof.Reference {
		return VerifiedSourceProof{}, ErrNotFound
	}
	if f.afterProof != nil {
		f.afterProof()
	}
	p := f.proof
	p.CheckedAt = f.clock
	return p, nil
}
func (f *currentGrantFixture) ReadUploadRange(_ context.Context, receipt SourceWriteReceipt, offset, length int64) (io.ReadCloser, error) {
	f.opened++
	if receipt != f.proof.Write {
		return nil, ErrConflict
	}
	f.body = &currentGrantBody{Reader: strings.NewReader(strings.Repeat("x", int(length)))}
	if f.afterOpen != nil {
		f.afterOpen()
	}
	return f.body, nil
}

func currentGrantSetup(t *testing.T) (*CurrentSourceGrantRepository, *currentGrantFixture) {
	t.Helper()
	_, old, clock := sourceGatewayFixture(t)
	g := old.material.Grant
	write := SourceWriteReceipt{Intent: UploadIntent{Version: 1, Object: g.Access.Object.Receipt.Object, DispatchID: g.Source.WriteOperationID}, Receipt: g.Access.Object.Receipt}
	g.Source.WriteReceiptSHA256, _ = digest(write)
	old.material.Grant = g
	f := &currentGrantFixture{clock: *clock, snapshot: SourceGrantSnapshot{Material: old.material, Confirmed: true, CopyConfirmed: true,
		RecoveryEpoch: g.RecoveryEpoch, HoldRevision: 1, SourceGeneration: g.Access.Binding.SourceGeneration, DeliveryGeneration: g.Access.Binding.Generation},
		proof: VerifiedSourceProof{Reference: g.Source, Write: write, Object: g.Access.Object, ReadbackBytes: g.Access.Object.Receipt.Size,
			ReadbackSHA256: g.Access.Object.SHA256, ReadbackResultSHA256: g.Source.ResultSHA256, RecoveryEpoch: g.RecoveryEpoch, HoldRevision: 1, Confirmed: true}}
	r, err := NewCurrentSourceGrantRepository(CurrentSourceGrantConfig{Available: true, Environment: g.Access.Binding.Environment, StreamAccountID: g.Access.AccountID}, f, f, func() time.Time { return f.clock })
	if err != nil {
		t.Fatal(err)
	}
	return r, f
}

func TestCurrentSourceGrantOriginalReceiptAndGatewayFlow(t *testing.T) {
	r, f := currentGrantSetup(t)
	gateway, err := NewSourceGateway(SourceGatewayConfig{Available: true, Origin: "https://source.example.test"}, r, func() time.Time { return f.clock })
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		url, err := gateway.Issue(context.Background(), f.snapshot.Material.Grant.Access)
		if err != nil || url.URL != "https://source.example.test"+SourceGatewayPath+f.snapshot.Material.Token || url.ExpiresAt != f.snapshot.Material.Grant.Access.ExpiresAt {
			t.Fatalf("original source grant refused/renewed: %v", err)
		}
	}
	response, err := gateway.Fetch(context.Background(), f.snapshot.Material.Token, "bytes=10-19", false)
	if err != nil {
		t.Fatal(err)
	}
	data, readErr := io.ReadAll(response.Body)
	closeErr := response.Body.Close()
	if readErr != nil || closeErr != nil || string(data) != "xxxxxxxxxx" || f.opened != 1 || f.body.closes != 1 {
		t.Fatal("exact authorized range or close failed")
	}
	if _, err = gateway.Fetch(context.Background(), f.snapshot.Material.Token, "", true); err != nil || f.opened != 1 {
		t.Fatal("HEAD consumed bytes")
	}
}

func TestCurrentSourceGrantRejectsUnprovenAndChangedCurrentState(t *testing.T) {
	for _, kind := range []string{"pending-grant", "pending-copy", "held", "epoch", "source-generation", "delivery-generation", "partial-source", "write-id", "write-hash", "result-hash", "foreign-token", "expired", "held-after-proof", "transaction-failed", "disabled"} {
		t.Run(kind, func(t *testing.T) {
			r, f := currentGrantSetup(t)
			request := f.snapshot.Material.Grant.Access
			switch kind {
			case "pending-grant":
				f.snapshot.Confirmed = false
			case "pending-copy":
				f.snapshot.CopyConfirmed = false
			case "held":
				f.snapshot.Held = true
			case "epoch":
				f.snapshot.RecoveryEpoch++
			case "source-generation":
				f.snapshot.SourceGeneration++
			case "delivery-generation":
				f.snapshot.DeliveryGeneration++
			case "partial-source":
				f.proof.ReadbackBytes--
			case "write-id":
				f.proof.Write.Intent.DispatchID = operationID
			case "write-hash":
				f.proof.Reference.WriteReceiptSHA256 = strings.Repeat("0", 64)
			case "result-hash":
				f.proof.ReadbackResultSHA256 = strings.Repeat("f", 64)
			case "foreign-token":
				f.snapshot.Material.Token = strings.Repeat("a", 43)
			case "expired":
				f.clock = request.ExpiresAt
			case "held-after-proof":
				f.afterProof = func() { f.snapshot.Held = true }
			case "transaction-failed":
				f.txErr = ErrRecovery
			case "disabled":
				r.config.Available = false
			}
			if material, err := r.IssueSourceGrant(context.Background(), request); err == nil || material != (SourceGrantMaterial{}) {
				t.Fatal("unproven source grant escaped")
			}
		})
	}
}

func TestCurrentSourceGrantClosesReaderAfterOpenWaitRefusal(t *testing.T) {
	for _, kind := range []string{"revoked", "generation", "object", "expired", "canceled"} {
		t.Run(kind, func(t *testing.T) {
			r, f := currentGrantSetup(t)
			original := f.snapshot.Material.Grant
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f.afterOpen = func() {
				switch kind {
				case "revoked":
					f.snapshot.Held = true
				case "generation":
					f.snapshot.DeliveryGeneration++
				case "object":
					f.proof.Write.Receipt.Version = "replaced"
				case "expired":
					f.clock = original.Access.ExpiresAt
				case "canceled":
					cancel()
				}
			}
			body, err := r.ReadSourceGrantRange(ctx, original, 0, 10)
			if err == nil || body != nil || f.opened != 1 || f.body.closes != 1 {
				t.Fatal("reader escaped original post-open check")
			}
			if kind == "canceled" && !errors.Is(err, context.Canceled) {
				t.Fatal("cancellation lost")
			}
		})
	}
}

func TestCurrentBridgeRejectsNilDependencies(t *testing.T) {
	config := CurrentPlaybackConfig{Environment: "local", StreamAccountID: "account"}
	var playback *currentPlaybackFixture
	var grant *currentGrantFixture
	if _, err := NewCurrentPlaybackRepository(config, nil, time.Now); err == nil {
		t.Fatal("nil playback store")
	}
	if _, err := NewCurrentPlaybackRepository(config, playback, time.Now); err == nil {
		t.Fatal("typed nil playback store")
	}
	grantConfig := CurrentSourceGrantConfig{Environment: "local", StreamAccountID: "account"}
	if _, err := NewCurrentSourceGrantRepository(grantConfig, nil, grant, time.Now); err == nil {
		t.Fatal("nil grant store")
	}
	if _, err := NewCurrentSourceGrantRepository(grantConfig, grant, grant, time.Now); err == nil {
		t.Fatal("typed nil grant store")
	}
}
