package attachments

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
)

type ObjectRef struct {
	Key, ETag, Version string
	Bytes              int64
}

type FreezePlan struct {
	UploadID, OperationID string
	Generation            int64
	Source                ObjectRef
	TargetKey             string
	SHA256                string
}

type FreezeStore interface {
	Read(context.Context, ObjectRef) (io.ReadCloser, error)
	Create(context.Context, FreezePlan, io.ReadSeeker) (ObjectRef, error)
	Inspect(context.Context, string) (ObjectRef, FreezePlan, error)
}

type Freezer struct {
	Store   FreezeStore
	TempDir string
}

func (f Freezer) Freeze(ctx context.Context, plan FreezePlan, current func(context.Context) error, prepare func(context.Context, FreezePlan) error) (result FrozenObject, err error) {
	if f.Store == nil || f.TempDir == "" || current == nil || prepare == nil {
		return result, ErrUnavailable
	}
	if !validFreeze(plan) || plan.SHA256 != "" {
		return result, ErrValidation
	}
	if err = ctx.Err(); err != nil {
		return result, err
	}
	if err = current(ctx); err != nil {
		return result, err
	}
	file, err := os.CreateTemp(f.TempDir, "attachment-*")
	if err != nil {
		return result, fmt.Errorf("create attachment spool: %w", err)
	}
	defer func() {
		closeErr := file.Close()
		removeErr := os.Remove(file.Name())
		if closeErr != nil || removeErr != nil {
			result = FrozenObject{}
			err = errors.Join(err, fmt.Errorf("remove attachment spool: %w", errors.Join(closeErr, removeErr)))
		}
	}()
	source, err := f.Store.Read(ctx, plan.Source)
	if err != nil {
		return result, fmt.Errorf("read selected staging object: %w", err)
	}
	digest := sha256.New()
	if err = copyOwned(ctx, io.MultiWriter(file, digest), source, plan.Source.Bytes); err != nil {
		return result, fmt.Errorf("spool selected staging object: %w", err)
	}
	plan.SHA256 = hex.EncodeToString(digest.Sum(nil))
	if err = current(ctx); err != nil {
		return result, err
	}
	if err = prepare(ctx, plan); err != nil {
		return result, err
	}
	if err = ctx.Err(); err != nil {
		return result, err
	}
	if _, err = file.Seek(0, io.SeekStart); err != nil {
		return result, fmt.Errorf("rewind attachment spool: %w", err)
	}
	ref, err := f.Store.Create(ctx, plan, file)
	if err != nil {
		return result, fmt.Errorf("freeze prepared object: %w", err)
	}
	return f.verify(ctx, plan, ref, current)
}

func (f Freezer) Reconcile(ctx context.Context, plan FreezePlan, current func(context.Context) error) (FrozenObject, error) {
	if f.Store == nil || current == nil {
		return FrozenObject{}, ErrUnavailable
	}
	if !validFreeze(plan) || !validHash(plan.SHA256) {
		return FrozenObject{}, ErrValidation
	}
	if err := current(ctx); err != nil {
		return FrozenObject{}, err
	}
	ref, stored, err := f.Store.Inspect(ctx, plan.TargetKey)
	if err != nil {
		return FrozenObject{}, fmt.Errorf("inspect original frozen operation: %w", err)
	}
	if stored != plan {
		return FrozenObject{}, ErrIntegrity
	}
	return f.verify(ctx, plan, ref, current)
}

func (f Freezer) verify(ctx context.Context, plan FreezePlan, ref ObjectRef, current func(context.Context) error) (FrozenObject, error) {
	if err := current(ctx); err != nil {
		return FrozenObject{}, err
	}
	if ref.Key != plan.TargetKey || ref.Bytes != plan.Source.Bytes || ref.ETag == "" {
		return FrozenObject{}, ErrIntegrity
	}
	body, err := f.Store.Read(ctx, ref)
	if err != nil {
		return FrozenObject{}, fmt.Errorf("read frozen object: %w", err)
	}
	digest := sha256.New()
	if err = copyOwned(ctx, digest, body, plan.Source.Bytes); err != nil {
		return FrozenObject{}, fmt.Errorf("verify frozen object: %w", err)
	}
	if hex.EncodeToString(digest.Sum(nil)) != plan.SHA256 {
		return FrozenObject{}, ErrIntegrity
	}
	if err = current(ctx); err != nil {
		return FrozenObject{}, err
	}
	if err = ctx.Err(); err != nil {
		return FrozenObject{}, err
	}
	return FrozenObject{Key: ref.Key, Version: ref.Version, ETag: ref.ETag, Bytes: ref.Bytes, SHA256: plan.SHA256}, nil
}

// Store readers must allow Close to interrupt Read, as HTTP response bodies do.
func copyOwned(ctx context.Context, destination io.Writer, source io.ReadCloser, size int64) (err error) {
	var once sync.Once
	var closeErr error
	closeSource := func() { once.Do(func() { closeErr = source.Close() }) }
	closed := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { closeSource(); close(closed) })
	defer func() {
		if !stop() {
			<-closed
		}
		closeSource()
		err = errors.Join(err, ctx.Err(), closeErr)
	}()
	return copyExact(ctx, destination, source, size)
}

func validFreeze(p FreezePlan) bool {
	return validID(p.UploadID) && validID(p.OperationID) && p.Generation > 0 && p.Source.ETag != "" &&
		p.Source.Key == "staging/"+p.UploadID && p.TargetKey == "frozen/"+p.UploadID+"/"+p.OperationID &&
		p.Source.Bytes > 0 && p.Source.Bytes <= 250<<20
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}
func copyExact(ctx context.Context, destination io.Writer, source io.Reader, size int64) error {
	if size <= 0 || size > 250<<20 {
		return ErrValidation
	}
	n, err := io.CopyBuffer(destination, io.LimitReader(contextReader{ctx, source}, size+1), make([]byte, 64<<10))
	if err != nil {
		return err
	}
	if n != size {
		return ErrIntegrity
	}
	return ctx.Err()
}
