package media

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
)

type ingestTestRepo struct {
	SourceIngestRepository
	step     IngestStep
	checks   int
	revokeAt int
	accepted bool
	permit   SourcePermit
	hold     SourceHold
}

func (r *ingestTestRepo) LoadSourceStep(context.Context, string) (IngestStep, error) {
	return r.step, nil
}
func (r *ingestTestRepo) RecheckSourceStep(context.Context, IngestStep) error {
	r.checks++
	if r.checks == r.revokeAt {
		return ErrRecovery
	}
	return nil
}
func (r *ingestTestRepo) ClaimSourceEffect(_ context.Context, _ IngestStep, e SourceEffect) (SourcePermit, error) {
	r.permit.Effect = e
	return r.permit, nil
}
func (r *ingestTestRepo) RecheckSourcePermit(context.Context, IngestStep, SourcePermit) error {
	return r.RecheckSourceStep(context.Background(), r.step)
}
func (r *ingestTestRepo) RecordSourceEffect(context.Context, IngestStep, SourcePermit, SourceEffectResult) error {
	r.accepted = true
	return nil
}
func (r *ingestTestRepo) RecordSourceReadback(context.Context, IngestStep, ReadbackCheckpoint) error {
	r.accepted = true
	return nil
}
func (r *ingestTestRepo) HoldSourceStep(_ context.Context, _ IngestStep, hold SourceHold) error {
	r.hold = hold
	return nil
}

type ingestTestProvider struct {
	IngestSourceProvider
	reader live.RecordingReader
}

func (p ingestTestProvider) OpenFile(context.Context, live.RecordingFile, int64) (live.RecordingReader, error) {
	return p.reader, nil
}

type ingestTestStore struct {
	IngestSourceStore
	writes    int
	reader    io.ReadCloser
	pages     []PartPage
	pageReads int
}

func (s *ingestTestStore) UploadParts(_ context.Context, _ SourceUpload, cursor string) (PartPage, error) {
	s.pageReads++
	if s.pageReads > len(s.pages) {
		return PartPage{}, ErrConflict
	}
	page := s.pages[s.pageReads-1]
	if page.Cursor != cursor {
		return PartPage{}, ErrConflict
	}
	return page, nil
}

func TestSourceRecoveryTraversesShortPartPages(t *testing.T) {
	for _, count := range []int{4, 32} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			step := ingestStepFixture(t)
			step.Upload.Intent.Object.Size = int64(count-1)*TransferPartBytes + 4
			step.Upload.Checkpoint.Object = step.Upload.Intent.Object
			step.Intent = &step.Upload.Intent
			intent := PartReceipt{Number: count, Offset: int64(count-1) * TransferPartBytes, Size: 4, SHA256: strings.Repeat("a", 64), ETag: "pending"}
			store := &ingestTestStore{}
			cursor := ""
			for number := 1; number <= count; number++ {
				next := fmt.Sprint(number)
				if number == count {
					next = ""
				}
				size := TransferPartBytes
				if number == count {
					size = 4
				}
				part := ListedPart{Number: number, Size: size, SHA256: &intent.SHA256, ETag: fmt.Sprintf("\"part-%d\"", number)}
				store.pages = append(store.pages, PartPage{Upload: step.Upload.Checkpoint, Cursor: cursor, NextCursor: next, Terminal: next == "", Parts: []ListedPart{part}})
				if number < count {
					step.Parts = append(step.Parts, PartReceipt{Number: number, Offset: int64(number-1) * TransferPartBytes, Size: size, SHA256: intent.SHA256, ETag: part.ETag})
				}
				cursor = next
			}
			repo := &ingestTestRepo{step: step}
			service, _ := NewIngestService(repo, ingestTestProvider{}, store, IngestOptions{Transfer: true}, func() time.Time { return sourceStoreNow })
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if err := service.reconcilePart(ctx, step, SourcePermit{Effect: SourceEffect{Kind: SourcePart, Part: &intent}}, intent); err != nil || !repo.accepted || repo.hold != "" || store.pageReads != count || store.writes != 0 {
				t.Fatal("original part after short pages not reconciled", err, repo.accepted, repo.hold, store.pageReads, store.writes)
			}
		})
	}
}

type ingestBlockingReader struct {
	probe    bool
	read     bool
	entered  chan struct{}
	released chan struct{}
	release  sync.Once
	closes   atomic.Int32
}

func (r *ingestBlockingReader) Read(p []byte) (int, error) {
	if r.probe && !r.read {
		r.read = true
		return copy(p, "data"), nil
	}
	close(r.entered)
	<-r.released
	return 0, io.ErrClosedPipe
}
func (r *ingestBlockingReader) Close() error {
	r.closes.Add(1)
	r.release.Do(func() { close(r.released) })
	return nil
}

func TestSourceCancellationClosesBlockedOwnedReader(t *testing.T) {
	for _, probe := range []bool{false, true} {
		t.Run(fmt.Sprint("eof_probe_", probe), func(t *testing.T) {
			step := ingestStepFixture(t)
			reader := &ingestBlockingReader{probe: probe, entered: make(chan struct{}), released: make(chan struct{})}
			provider := ingestTestProvider{reader: live.RecordingReader{Source: step.File.Source, Body: reader, Length: 4, Total: 4, Validator: `"original"`, ObservedAt: sourceStoreNow}}
			repo := &ingestTestRepo{step: step}
			store := &ingestTestStore{}
			service, _ := NewIngestService(repo, provider, store, IngestOptions{Transfer: true}, func() time.Time { return sourceStoreNow })
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- service.RunStep(ctx, step.ID) }()
			select {
			case <-reader.entered:
			case <-time.After(time.Second):
				t.Fatal("blocked read was not reached")
			}
			cancel()
			select {
			case <-done:
			case <-time.After(500 * time.Millisecond):
				reader.release.Do(func() { close(reader.released) })
				<-done
				t.Error("cancellation left the owned reader blocked")
			}
			if reader.closes.Load() != 1 || repo.accepted || store.writes != 0 {
				t.Fatal("canceled reader cleanup/effect", reader.closes.Load(), repo.accepted, store.writes)
			}
		})
	}
}

func (s *ingestTestStore) WriteUploadPart(_ context.Context, _ SourceUpload, number int, r io.Reader, size int64, hash string) (PartReceipt, error) {
	s.writes++
	return PartReceipt{Number: number, Offset: int64(number-1) * TransferPartBytes, Size: size, SHA256: hash, ETag: `"part"`}, nil
}
func (s *ingestTestStore) ReadUploadRange(context.Context, SourceWriteReceipt, int64, int64) (io.ReadCloser, error) {
	return s.reader, nil
}

type ingestCloseError struct{ io.Reader }

func (ingestCloseError) Close() error { return errors.New("local close failure") }

func ingestStepFixture(t *testing.T) IngestStep {
	t.Helper()
	_, f := sourceFixtureStore(t, 4)
	f.object.SourceValidator = `"original"`
	start := sourceStoreNow
	intent := UploadIntent{Version: 1, Object: f.object, DispatchID: "9851e79e-9c9e-43f3-b930-50872006bfed"}
	upload := SourceUpload{Intent: intent, Checkpoint: UploadCheckpoint{Object: f.object, UploadID: "upload", Generation: f.object.Generation}}
	file := live.RecordingFile{Source: f.object.Source, Size: 4, ObservedAt: start}
	step := IngestStep{Version: 1, ID: "05c3ea6b-08e4-4d29-853f-7cf89a0bfe4e", Episode: SourceEpisode{Version: 1, AdmittedAt: start, Deadline: start.Add(24 * time.Hour)}, WorkStartedAt: start, WorkDeadline: start.Add(15 * time.Minute), Action: SourcePart, File: &file, Intent: &intent, Upload: &upload, Ordinal: 1}
	step.Work.Transfer = &TransferWork{Object: f.object, Step: TransferParts, Upload: &upload.Checkpoint, Batch: &PartBatch{FirstPart: 1, LastPart: 1}}
	return step
}

func TestSourceServiceRechecksAfterDownloadAndBeforeCommit(t *testing.T) {
	for _, revoke := range []int{2, 3, 4} {
		t.Run(string(rune('0'+revoke)), func(t *testing.T) {
			step := ingestStepFixture(t)
			repo := &ingestTestRepo{step: step, revokeAt: revoke, permit: SourcePermit{Fresh: true}}
			provider := ingestTestProvider{reader: live.RecordingReader{Source: step.File.Source, Body: io.NopCloser(strings.NewReader("data")), Offset: 0, Length: 4, Total: 4, Validator: `"original"`, ObservedAt: sourceStoreNow}}
			store := &ingestTestStore{}
			service, err := NewIngestService(repo, provider, store, IngestOptions{Inventory: true, Transfer: true}, func() time.Time { return sourceStoreNow })
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(time.Minute))
			defer cancel()
			if err := service.RunStep(ctx, step.ID); err == nil {
				t.Fatal("revocation ignored")
			}
			if repo.accepted || revoke < 4 && store.writes != 0 {
				t.Fatal("expired authority accepted effect", store.writes, repo.accepted)
			}
		})
	}
}

func TestSourceServiceRejectsCorruptShortAndCloseFailedReadback(t *testing.T) {
	for _, tc := range []struct {
		name string
		body io.ReadCloser
	}{
		{"corrupt", io.NopCloser(strings.NewReader("evil"))},
		{"short", io.NopCloser(strings.NewReader("dat"))},
		{"long", io.NopCloser(strings.NewReader("data!"))},
		{"close", ingestCloseError{strings.NewReader("data")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			step := ingestStepFixture(t)
			step.Action = SourceReadback
			hash := sha256.Sum256([]byte("data"))
			step.Parts = []PartReceipt{{Number: 1, Offset: 0, Size: 4, SHA256: hex.EncodeToString(hash[:]), ETag: `"part"`}}
			step.Receipt = &SourceWriteReceipt{Intent: *step.Intent, Receipt: ObjectReceipt{Object: step.Intent.Object, Size: 4, ETag: `"object"`, ObservedAt: sourceStoreNow}}
			manifest, err := PartManifestDigest(step.Intent.Object, step.Parts)
			if err != nil {
				t.Fatal(err)
			}
			step.Work.Verification = &VerificationWork{Object: step.Receipt.Receipt, Parts: step.Parts, ManifestSHA256: manifest}
			repo := &ingestTestRepo{step: step}
			service, err := NewIngestService(repo, ingestTestProvider{}, &ingestTestStore{reader: tc.body}, IngestOptions{Inventory: true, Transfer: true}, func() time.Time { return sourceStoreNow })
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			if err := service.RunStep(ctx, step.ID); err == nil && repo.hold == "" {
				t.Fatal("bad readback accepted")
			}
			if repo.accepted {
				t.Fatal("bad bytes became confirmed progress")
			}
		})
	}
}
