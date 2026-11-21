package attachments

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

type freezeMemory struct {
	staging                           string
	frozen                            string
	metadata                          FreezePlan
	changeStaging, corrupt, uncertain bool
	lease                             *bool
}

type blockedFreezeStore struct {
	*freezeMemory
	blockPrefix string
	source      *blockedFreezeReader
}
type blockedFreezeReader struct {
	stalledScanSource
	entered chan struct{}
}

func (s *blockedFreezeReader) Read(b []byte) (int, error) {
	close(s.entered)
	return s.stalledScanSource.Read(b)
}

func (s *blockedFreezeStore) Read(ctx context.Context, ref ObjectRef) (io.ReadCloser, error) {
	if strings.HasPrefix(ref.Key, s.blockPrefix) {
		return s.source, nil
	}
	return s.freezeMemory.Read(ctx, ref)
}
func waitForBlockedFreeze(ctx context.Context, entered, finished <-chan struct{}, budget time.Duration) error {
	timer := time.NewTimer(budget)
	defer timer.Stop()
	select {
	case <-entered:
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("context ended before blocked entry was observed: %w", err)
		}
		return nil
	case <-finished:
		return errors.New("freeze returned before blocked entry was observed")
	case <-ctx.Done():
		return fmt.Errorf("context ended before blocked entry: %w", ctx.Err())
	case <-timer.C:
		return errors.New("blocked entry exceeded test wait budget")
	}
}

func TestFreezeEntryWaitIsBounded(t *testing.T) {
	for _, kind := range []string{"deadline before entry", "return before entry", "no entry"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			entered, finished := make(chan struct{}), make(chan struct{})
			if kind == "deadline before entry" {
				cancel()
				ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
				defer cancel()
			}
			if kind == "return before entry" {
				close(finished)
			}
			done := make(chan error, 1)
			go func() { done <- waitForBlockedFreeze(ctx, entered, finished, 10*time.Millisecond) }()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("unreached blocked read counted as evidence")
				}
			case <-time.After(100 * time.Millisecond):
				close(entered)
				select {
				case <-done:
				case <-time.After(100 * time.Millisecond):
					t.Error("entry waiter did not exit after cleanup")
				}
				t.Fatal("entry waiter exceeded bounded failure window")
			}
		})
	}
}
func TestFreezeCancellationClosesOwnedReaders(t *testing.T) {
	for _, stage := range []string{"staging/", "frozen/"} {
		for _, deadline := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/deadline=%t", stage, deadline), func(t *testing.T) {
				store := &blockedFreezeStore{freezeMemory: &freezeMemory{staging: "abc"}, blockPrefix: stage, source: &blockedFreezeReader{stalledScanSource: stalledScanSource{closed: make(chan struct{})}, entered: make(chan struct{})}}
				dir := t.TempDir()
				ctx, cancel := context.WithCancel(context.Background())
				if deadline {
					cancel()
					ctx, cancel = context.WithTimeout(context.Background(), 250*time.Millisecond)
				}
				defer cancel()
				type outcome struct {
					object FrozenObject
					err    error
				}
				done := make(chan outcome, 1)
				finished := make(chan struct{})
				go func() {
					defer close(finished)
					object, err := (Freezer{Store: store, TempDir: dir}).Freeze(ctx, freezePlan(), func(context.Context) error { return nil }, func(context.Context, FreezePlan) error { return nil })
					done <- outcome{object, err}
				}()
				defer func() {
					cancel()
					_ = store.source.Close()
					select {
					case <-finished:
					case <-time.After(200 * time.Millisecond):
						t.Error("owned freeze did not exit during bounded cleanup")
					}
				}()
				if err := waitForBlockedFreeze(ctx, store.source.entered, finished, 100*time.Millisecond); err != nil {
					t.Fatal("cancellation target was not established:", err)
				}
				if !deadline {
					cancel()
				}
				select {
				case result := <-done:
					if result.object != (FrozenObject{}) || !errors.Is(result.err, ctx.Err()) {
						t.Fatal("canceled freeze emitted object", result)
					}
				case <-time.After(500 * time.Millisecond):
					t.Fatal("cancellation did not close owned read")
				}
				if stage == "staging/" && store.frozen != "" {
					t.Fatal("created frozen object after canceled staging read")
				}
				select {
				case <-store.source.closed:
				default:
					t.Fatal("owned stream not closed")
				}
				entries, err := os.ReadDir(dir)
				if err != nil || len(entries) != 0 {
					t.Fatal("spool retained", entries, err)
				}
			})
		}
	}
}

func TestFreezeCanceledBeforeCreate(t *testing.T) {
	for _, preCanceled := range []bool{true, false} {
		store := &freezeMemory{staging: "abc"}
		ctx, cancel := context.WithCancel(context.Background())
		if preCanceled {
			cancel()
		}
		dir := t.TempDir()
		object, err := (Freezer{Store: store, TempDir: dir}).Freeze(ctx, freezePlan(), func(context.Context) error { return nil }, func(context.Context, FreezePlan) error { cancel(); return nil })
		cancel()
		if !errors.Is(err, context.Canceled) || object != (FrozenObject{}) || store.frozen != "" {
			t.Fatal("created after cancellation", object, err)
		}
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 0 {
			t.Fatal("spool retained", entries, err)
		}
	}
}

func (s *freezeMemory) Read(_ context.Context, ref ObjectRef) (io.ReadCloser, error) {
	if strings.HasPrefix(ref.Key, "staging/") {
		if ref.ETag != "original" || s.staging != "abc" {
			return nil, ErrConflict
		}
		reader := io.NopCloser(strings.NewReader(s.staging))
		if s.changeStaging {
			s.staging = "replacement"
		}
		return reader, nil
	}
	if ref.ETag != "frozen-etag" {
		return nil, ErrConflict
	}
	content := s.frozen
	if s.corrupt {
		content = "xyz"
	}
	if s.lease != nil {
		*s.lease = false
	}
	return io.NopCloser(strings.NewReader(content)), nil
}
func (s *freezeMemory) Create(_ context.Context, p FreezePlan, r io.ReadSeeker) (ObjectRef, error) {
	if s.frozen != "" {
		return ObjectRef{}, ErrConflict
	}
	if p.SHA256 != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		return ObjectRef{}, ErrIntegrity
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return ObjectRef{}, err
	}
	s.frozen = string(b)
	s.metadata = p
	if s.uncertain {
		return ObjectRef{}, errors.New("write response lost")
	}
	return ObjectRef{Key: p.TargetKey, ETag: "frozen-etag", Bytes: int64(len(b))}, nil
}
func (s *freezeMemory) Inspect(_ context.Context, key string) (ObjectRef, FreezePlan, error) {
	if s.frozen == "" {
		return ObjectRef{}, FreezePlan{}, ErrNotFound
	}
	return ObjectRef{Key: key, ETag: "frozen-etag", Bytes: int64(len(s.frozen))}, s.metadata, nil
}
func freezePlan() FreezePlan {
	return FreezePlan{UploadID: "10000000-0000-4000-8000-000000000001", OperationID: "10000000-0000-4000-8000-000000000002", Generation: 1, Source: ObjectRef{Key: "staging/10000000-0000-4000-8000-000000000001", ETag: "original", Bytes: 3}, TargetKey: "frozen/10000000-0000-4000-8000-000000000001/10000000-0000-4000-8000-000000000002"}
}
func TestFreezePreservesOriginalBytesAfterStagingOverwrite(t *testing.T) {
	store := &freezeMemory{staging: "abc", changeStaging: true}
	dir := t.TempDir()
	var prepared FreezePlan
	object, err := (Freezer{Store: store, TempDir: dir}).Freeze(context.Background(), freezePlan(), func(context.Context) error { return nil }, func(_ context.Context, p FreezePlan) error { prepared = p; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if object.SHA256 != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" || object.Bytes != 3 || object.Key != freezePlan().TargetKey || prepared.SHA256 != object.SHA256 {
		t.Fatalf("wrong frozen object: %+v", object)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("temporary content retained: %v %v", entries, err)
	}
}
func TestFreezeNeverEmitsObjectAfterReadbackOrLeaseFailure(t *testing.T) {
	for _, name := range []string{"corruption", "lease", "prepare", "oversize", "source version"} {
		t.Run(name, func(t *testing.T) {
			lease := true
			store := &freezeMemory{staging: "abc"}
			plan := freezePlan()
			if name == "corruption" {
				store.corrupt = true
			}
			if name == "lease" {
				store.lease = &lease
			}
			if name == "oversize" {
				plan.Source.Bytes = 2
			}
			if name == "source version" {
				plan.Source.ETag = "replacement"
			}
			object, err := (Freezer{Store: store, TempDir: t.TempDir()}).Freeze(context.Background(), plan, func(context.Context) error {
				if !lease {
					return ErrLeaseLost
				}
				return nil
			}, func(context.Context, FreezePlan) error {
				if name == "prepare" {
					return ErrLeaseLost
				}
				return nil
			})
			if err == nil || object != (FrozenObject{}) {
				t.Fatalf("accepted failed freeze: %+v %v", object, err)
			}
		})
	}
}
func TestUncertainFreezeReconcilesOnlyOriginalPreparedGeneration(t *testing.T) {
	store := &freezeMemory{staging: "abc", uncertain: true}
	freezer := Freezer{Store: store, TempDir: t.TempDir()}
	var prepared FreezePlan
	current := func(context.Context) error { return nil }
	object, err := freezer.Freeze(context.Background(), freezePlan(), current, func(_ context.Context, p FreezePlan) error { prepared = p; return nil })
	if err == nil || object != (FrozenObject{}) {
		t.Fatal("uncertain write returned a receipt")
	}
	store.staging = "new bytes"
	object, err = freezer.Reconcile(context.Background(), prepared, current)
	if err != nil || object.Bytes != 3 || object.SHA256 != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("original reconciliation: %+v %v", object, err)
	}
	prepared.Generation++
	if object, err = freezer.Reconcile(context.Background(), prepared, current); err == nil || object != (FrozenObject{}) {
		t.Fatal("adopted another generation")
	}
}
