package attachments

import (
	"context"
	"errors"
	"fmt"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"time"
)

type Repository interface {
	CreateUpload(context.Context, identity.Session, string, string, UploadInput, UploadLimits) (Upload, error)
	Upload(context.Context, identity.Session, string) (Upload, error)
	AuthorizePart(context.Context, identity.Session, string, string, PartInput) (Upload, Part, error)
	CompleteUpload(context.Context, identity.Session, string, string, CompleteInput, time.Duration) (Upload, error)
	ClaimWork(context.Context, jobs.Message) (Work, error)
	CheckWork(context.Context, Work) error
	MarkCall(context.Context, Work) error
	FinishInitiation(context.Context, Work, string) error
	BindSource(context.Context, Work, ObjectRef) (Work, error)
	PrepareFreeze(context.Context, Work, FreezePlan) error
	CommitReceipt(context.Context, Work, FrozenObject) error
	CommitScan(context.Context, Work, ScanEvidence, ScanPolicy) error
	FinishWork(context.Context, Work) error
}
type Options struct {
	DownloadsEnabled                                                      bool
	ProcessingDisabled                                                    bool
	GrantKey                                                              []byte
	TempDir, FilesOrigin                                                  string
	UploadTTL, GrantTTL, TransferTimeout, WorkTimeout, LeaseRenewInterval time.Duration
	MaxConcurrentJobs                                                     int
	MaxReservedBytesPerAccount, MaxReservedBytesPerBatch                  int64
	ScanPolicy                                                            ScanPolicy
}
type Service struct {
	repository Repository
	objects    ObjectStore
	scanner    Scanner
	options    Options
	slots      chan struct{}
}

func NewService(repository Repository, objects ObjectStore, scanner Scanner, options Options) (*Service, error) {
	if absent(repository) || absent(objects) || absent(scanner) {
		return nil, ErrUnavailable
	}
	if !filepath.IsAbs(options.TempDir) || options.WorkTimeout < time.Millisecond || options.WorkTimeout > 20*time.Second || options.UploadTTL < time.Second || options.UploadTTL > time.Hour || options.MaxConcurrentJobs < 1 || options.MaxConcurrentJobs > 16 || options.MaxReservedBytesPerAccount <= 0 || options.MaxReservedBytesPerBatch <= 0 || options.ScanPolicy.ConfigVersion == "" || options.ScanPolicy.ParserPolicyVersion == "" || options.ScanPolicy.MaxSignatureAge <= 0 || len(options.ScanPolicy.Formats) == 0 {
		return nil, ErrValidation
	}
	info, err := os.Stat(options.TempDir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, fmt.Errorf("private attachment spool directory required: %w", ErrValidation)
	}
	if c, ok := scanner.(*ClamdScanner); ok && c.options.Timeout > options.WorkTimeout {
		return nil, ErrValidation
	}
	if err := validateDownloadOptions(options); err != nil {
		return nil, err
	}
	options.GrantKey = slices.Clone(options.GrantKey)
	options.ScanPolicy.Formats = slices.Clone(options.ScanPolicy.Formats)
	return &Service{repository: repository, objects: objects, scanner: scanner, options: options, slots: make(chan struct{}, options.MaxConcurrentJobs)}, nil
}
func absent(value any) bool {
	if value == nil {
		return true
	}
	v := reflect.ValueOf(value)
	return v.Kind() == reflect.Pointer && v.IsNil()
}
func (s *Service) Available() bool {
	return s.ready() && !s.options.ProcessingDisabled
}

func (s *Service) Close() error {
	if s != nil {
		if closer, ok := s.scanner.(io.Closer); ok {
			return closer.Close()
		}
	}
	return nil
}
func (s *Service) ready() bool {
	return s != nil && !absent(s.repository) && !absent(s.objects) && !absent(s.scanner) && s.slots != nil
}
func (s *Service) ReleaseReady() bool {
	if !s.Available() {
		return false
	}
	ready, ok := s.scanner.(interface{ ReleaseReady() bool })
	return ok && ready.ReleaseReady()
}
func (s *Service) CreateUpload(ctx context.Context, session identity.Session, id, key string, input UploadInput) (Upload, error) {
	if !s.Available() {
		return Upload{}, ErrUnavailable
	}
	return s.repository.CreateUpload(ctx, session, id, key, input, UploadLimits{TTL: s.options.UploadTTL, WorkTimeout: s.options.WorkTimeout, AccountBytes: s.options.MaxReservedBytesPerAccount, BatchBytes: s.options.MaxReservedBytesPerBatch})
}
func (s *Service) Upload(ctx context.Context, session identity.Session, id string) (Upload, error) {
	if !s.Available() {
		return Upload{}, ErrUnavailable
	}
	return s.repository.Upload(ctx, session, id)
}
func (s *Service) Part(ctx context.Context, session identity.Session, id, key string, input PartInput) (SignedPart, error) {
	if !s.Available() {
		return SignedPart{}, ErrUnavailable
	}
	u, p, err := s.repository.AuthorizePart(ctx, session, id, key, input)
	if err != nil {
		return SignedPart{}, err
	}
	return s.objects.PresignPart(ctx, u, p)
}
func (s *Service) CompleteUpload(ctx context.Context, session identity.Session, id, key string, input CompleteInput) (Upload, error) {
	if !s.Available() {
		return Upload{}, ErrUnavailable
	}
	return s.repository.CompleteUpload(ctx, session, id, key, input, s.options.WorkTimeout)
}
func (s *Service) HandleWork(ctx context.Context, message jobs.Message) error {
	if !s.Available() {
		return ErrUnavailable
	}
	if message.ID <= 0 || message.ReadCount < 1 || (message.ReadCount > jobs.MaxDeliveries && message.Kind != "attachment_scan") || !validID(message.OperationKey) {
		return jobs.ErrInvalidContract
	}
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		return ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, s.options.WorkTimeout)
	defer cancel()
	w, err := s.repository.ClaimWork(ctx, message)
	if err != nil {
		return err
	}
	if w.Message == message && w.State == "held" && w.Completed {
		return s.repository.FinishWork(ctx, w)
	}
	if message.ReadCount > jobs.MaxDeliveries || w.Message != message || w.LeaseGeneration <= 0 || !time.Now().Before(w.LeaseUntil) || w.Budget <= 0 || w.Budget > s.options.WorkTimeout {
		return ErrLeaseLost
	}
	ctx, stop := context.WithDeadline(ctx, w.LeaseUntil)
	defer stop()
	if err = s.repository.CheckWork(ctx, w); err != nil {
		return err
	}
	if w.State == "complete" {
		return s.repository.FinishWork(ctx, w)
	}
	switch {
	case message.Kind == "attachment_finalize" && w.Phase == "initiate":
		if w.State == "uncertain" {
			return ErrUncertain
		}
		if err = s.repository.MarkCall(ctx, w); err != nil {
			return err
		}
		multipart, err := s.objects.Begin(ctx, w.Upload)
		if err != nil {
			return err
		}
		return s.repository.FinishInitiation(ctx, w, multipart)
	case message.Kind == "attachment_finalize" && (w.Phase == "complete" || w.Phase == "freeze"):
		return s.finalize(ctx, w)
	case message.Kind == "attachment_scan" && w.Phase == "scan":
		return s.scan(ctx, w)
	default:
		return jobs.ErrInvalidContract
	}
}
func (s *Service) finalize(ctx context.Context, w Work) error {
	if w.Phase == "complete" {
		var ref ObjectRef
		var err error
		switch w.State {
		case "running":
			if err = s.repository.MarkCall(ctx, w); err != nil {
				return err
			}
			ref, err = s.objects.Complete(ctx, w.Upload, w.Parts)
		case "uncertain":
			ref, err = s.objects.Staging(ctx, w.Upload)
		default:
			return ErrConflict
		}
		if err != nil {
			return err
		}
		w, err = s.repository.BindSource(ctx, w, ref)
		if err != nil {
			return err
		}
	}
	freezer := Freezer{Store: s.objects, TempDir: s.options.TempDir}
	current := func(ctx context.Context) error { return s.repository.CheckWork(ctx, w) }
	var object FrozenObject
	var err error
	if w.PreparedHash != "" {
		object, err = freezer.Reconcile(ctx, w.FreezePlan(), current)
	} else {
		object, err = freezer.Freeze(ctx, w.FreezePlan(), current, func(ctx context.Context, p FreezePlan) error { return s.repository.PrepareFreeze(ctx, w, p) })
	}
	if err != nil {
		return err
	}
	return s.repository.CommitReceipt(ctx, w, object)
}
func (s *Service) scan(ctx context.Context, w Work) error {
	if w.Upload.Receipt == nil || w.Upload.Receipt.ValidateFor(w.Upload.Binding) != nil {
		return ErrIntegrity
	}
	object := w.Upload.Receipt.Object
	evidence := ScanEvidence{SHA256: object.SHA256, Bytes: object.Bytes, Reason: "scanner_failed"}
	body, err := s.objects.Read(ctx, ObjectRef{Key: object.Key, Version: object.Version, ETag: object.ETag, Bytes: object.Bytes})
	if err == nil {
		owned := &scanSource{ReadCloser: body}
		evidence, err = s.scanner.Scan(ctx, object, owned)
		err = errors.Join(err, owned.Close())
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		evidence = ScanEvidence{SHA256: object.SHA256, Bytes: object.Bytes, Reason: "scanner_failed"}
	}
	if !s.ReleaseReady() {
		evidence.ConfigVersion = ""
	}
	return s.repository.CommitScan(ctx, w, evidence, s.options.ScanPolicy)
}

type scanSource struct {
	io.ReadCloser
	once sync.Once
	err  error
}

func (s *scanSource) Close() error { s.once.Do(func() { s.err = s.ReadCloser.Close() }); return s.err }
