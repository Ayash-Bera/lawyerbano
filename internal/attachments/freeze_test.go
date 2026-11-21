package attachments

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
)

type freezeMemory struct {
	staging                           string
	frozen                            string
	metadata                          FreezePlan
	changeStaging, corrupt, uncertain bool
	lease                             *bool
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
