package attachments

import (
	"context"
	"errors"
	"fmt"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"io"
	"os"
	"testing"
	"time"
)

type serviceRepository struct {
	Repository
	w        Work
	claimed  jobs.Message
	finished int
	prepared FreezePlan
	object   FrozenObject
	evidence ScanEvidence
}

func (r *serviceRepository) ClaimWork(_ context.Context, m jobs.Message) (Work, error) {
	r.claimed = m
	return r.w, nil
}
func (r *serviceRepository) CheckWork(ctx context.Context, w Work) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if w.Message != r.w.Message || w.LeaseGeneration != r.w.LeaseGeneration || !time.Now().Before(w.LeaseUntil) {
		return ErrLeaseLost
	}
	return nil
}
func (r *serviceRepository) MarkCall(ctx context.Context, w Work) error {
	if err := r.CheckWork(ctx, w); err != nil {
		return err
	}
	if r.w.State != "running" {
		return ErrConflict
	}
	r.w.State = "uncertain"
	return nil
}
func (r *serviceRepository) FinishInitiation(ctx context.Context, w Work, id string) error {
	if err := r.CheckWork(ctx, w); err != nil {
		return err
	}
	r.finished++
	return nil
}
func (r *serviceRepository) BindSource(_ context.Context, w Work, ref ObjectRef) (Work, error) {
	r.w.Source = ref
	r.w.Phase = "freeze"
	r.w.State = "running"
	return r.w, nil
}
func (r *serviceRepository) PrepareFreeze(_ context.Context, w Work, p FreezePlan) error {
	r.prepared = p
	r.w.PreparedHash = p.SHA256
	r.w.State = "uncertain"
	return nil
}
func (r *serviceRepository) CommitReceipt(ctx context.Context, w Work, o FrozenObject) error {
	if err := r.CheckWork(ctx, w); err != nil {
		return err
	}
	r.object = o
	r.finished++
	return nil
}
func (r *serviceRepository) CommitScan(_ context.Context, w Work, e ScanEvidence, _ ScanPolicy) error {
	r.evidence = e
	r.finished++
	return nil
}

type serviceObjects struct {
	ObjectStore
	*freezeMemory
	begins, creates int
	beginErr        error
	stall           bool
}

func (o *serviceObjects) Read(ctx context.Context, r ObjectRef) (io.ReadCloser, error) {
	return o.freezeMemory.Read(ctx, r)
}
func (o *serviceObjects) Create(ctx context.Context, p FreezePlan, r io.ReadSeeker) (ObjectRef, error) {
	o.creates++
	return o.freezeMemory.Create(ctx, p, r)
}
func (o *serviceObjects) Inspect(ctx context.Context, key string) (ObjectRef, FreezePlan, error) {
	return o.freezeMemory.Inspect(ctx, key)
}
func (o *serviceObjects) Begin(ctx context.Context, u Upload) (string, error) {
	o.begins++
	if o.stall {
		<-ctx.Done()
		return "", ctx.Err()
	}
	return "multipart", o.beginErr
}
func (o *serviceObjects) Complete(context.Context, Upload, []Part) (ObjectRef, error) {
	return freezePlan().Source, nil
}

type unavailableScanner struct{}

func (unavailableScanner) Scan(context.Context, FrozenObject, io.ReadCloser) (ScanEvidence, error) {
	return ScanEvidence{}, ErrUnavailable
}

type unattestedScanner struct{ fail bool }

func (s unattestedScanner) Scan(_ context.Context, o FrozenObject, source io.ReadCloser) (ScanEvidence, error) {
	defer source.Close()
	if s.fail {
		return ScanEvidence{}, ErrUnavailable
	}
	now := time.Now().UTC()
	return ScanEvidence{SHA256: o.SHA256, Bytes: o.Bytes, Malware: "clean", Coverage: "complete", Format: "text/plain", EngineVersion: "protocol-only", SignatureVersion: "local", SignatureUpdatedAt: now.Add(-time.Hour), ConfigVersion: "desired", ParserPolicyVersion: "text-prose-v3", FinishedAt: now}, nil
}
func TestAttachmentServiceNeverReleasesUnattestedScanner(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			r := &serviceRepository{w: serviceWork()}
			r.w.Phase = "scan"
			r.w.Message.Kind = "attachment_scan"
			binding := Binding{Purpose: Material, OwnerID: freezePlan().UploadID, BatchID: freezePlan().OperationID, MaterialID: freezePlan().OperationID}
			r.w.Upload.Binding = binding
			r.w.Upload.Receipt = &Receipt{ID: freezePlan().OperationID, UploadID: freezePlan().UploadID, Binding: binding, ReceivedAt: time.Now().Add(-time.Minute), Object: FrozenObject{Key: freezePlan().TargetKey, ETag: "frozen-etag", SHA256: "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad", Bytes: 3}}
			o := &serviceObjects{freezeMemory: &freezeMemory{frozen: "abc"}}
			s := testAttachmentService(t, r, o)
			s.scanner = unattestedScanner{fail: fail}
			if err := s.HandleWork(context.Background(), r.w.Message); err != nil {
				t.Fatal(err)
			}
			want := InspectionRequired
			if fail {
				want = ScanError
			}
			if state := EvaluateScan(r.w.Upload.Receipt.Object, r.evidence, s.options.ScanPolicy, time.Now().UTC()); state != want || r.finished != 1 || r.evidence.ConfigVersion != "" {
				t.Fatal("unproved scanner released", state, r.evidence)
			}
		})
	}
}
func testAttachmentService(t *testing.T, r *serviceRepository, o *serviceObjects) *Service {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	s, err := NewService(r, o, unavailableScanner{}, Options{TempDir: dir, UploadTTL: time.Hour, WorkTimeout: 20 * time.Second, MaxConcurrentJobs: 1, MaxReservedBytesPerAccount: 1 << 30, MaxReservedBytesPerBatch: 1 << 30, ScanPolicy: ScanPolicy{ConfigVersion: "desired", ParserPolicyVersion: "text-prose-v3", MaxSignatureAge: 48 * time.Hour, Formats: []string{"text/plain"}}})
	if err != nil {
		t.Fatal(err)
	}
	return s
}
func serviceWork() Work {
	p := freezePlan()
	return Work{Message: jobs.Message{ID: 42, ReadCount: 2, Kind: "attachment_finalize", OperationKey: p.OperationID}, LeaseGeneration: 2, LeaseUntil: time.Now().Add(time.Second), OperationGeneration: 1, ExpectedRevision: 1, Budget: time.Second, Phase: "initiate", State: "running", Upload: Upload{ID: p.UploadID, OperationID: p.UploadID, ExpectedBytes: 3}}
}
func TestAttachmentServicePreservesDeliveryAndUncertainCall(t *testing.T) {
	r := &serviceRepository{w: serviceWork()}
	o := &serviceObjects{beginErr: ErrUncertain}
	s := testAttachmentService(t, r, o)
	if err := s.HandleWork(context.Background(), r.w.Message); !errors.Is(err, ErrUncertain) {
		t.Fatal("uncertain begin", err)
	}
	if r.claimed != r.w.Message || o.begins != 1 || r.finished != 0 || r.w.State != "uncertain" {
		t.Fatal("delivery or uncertain effect lost", r, o)
	}
	if err := s.HandleWork(context.Background(), r.w.Message); !errors.Is(err, ErrUncertain) || o.begins != 1 {
		t.Fatal("uncertain initiation blindly retried", err, o.begins)
	}
}
func TestAttachmentServiceUsesClaimedDeadline(t *testing.T) {
	r := &serviceRepository{w: serviceWork()}
	r.w.LeaseUntil = time.Now().Add(30 * time.Millisecond)
	o := &serviceObjects{stall: true}
	s := testAttachmentService(t, r, o)
	done := make(chan error, 1)
	go func() { done <- s.HandleWork(context.Background(), r.w.Message) }()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) || o.begins != 1 || r.finished != 0 {
			t.Fatal("claimed deadline not enforced", err, o.begins)
		}
	case <-time.After(250 * time.Millisecond):
		t.Fatal("owned provider call outlived lease")
	}
}
func TestAttachmentServiceReconcilesOriginalFrozenGeneration(t *testing.T) {
	r := &serviceRepository{w: serviceWork()}
	r.w.Phase = "complete"
	o := &serviceObjects{freezeMemory: &freezeMemory{staging: "abc", uncertain: true}}
	s := testAttachmentService(t, r, o)
	if err := s.HandleWork(context.Background(), r.w.Message); err == nil || r.finished != 0 || r.prepared.SHA256 == "" || o.creates != 1 {
		t.Fatal("uncertain freeze emitted receipt", err, r, o.creates)
	}
	o.staging = "replacement"
	if err := s.HandleWork(context.Background(), r.w.Message); err != nil || r.finished != 1 || o.creates != 1 || r.object.SHA256 != r.prepared.SHA256 {
		t.Fatal("did not reconcile original generation", err, r, o.creates)
	}
}

func (r *serviceRepository) FinishWork(_ context.Context, w Work) error {
	if w.Message != r.w.Message || !w.Completed {
		return ErrLeaseLost
	}
	r.finished++
	return nil
}
func TestAttachmentServiceExhaustedDeliveryDoesNotProcess(t *testing.T) {
	for _, kind := range []string{"attachment_scan", "attachment_finalize"} {
		for _, completed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%t", kind, completed), func(t *testing.T) {
				r := &serviceRepository{w: serviceWork()}
				r.w.Message.Kind = kind
				r.w.Message.ReadCount = jobs.MaxDeliveries + 1
				r.w.State = "held"
				r.w.Completed = completed
				o := &serviceObjects{}
				s := testAttachmentService(t, r, o)
				err := s.HandleWork(context.Background(), r.w.Message)
				if kind == "attachment_finalize" {
					if !errors.Is(err, jobs.ErrInvalidContract) || r.claimed.ID != 0 {
						t.Fatal("exhausted finalize accepted", err, r.claimed)
					}
				} else if completed {
					if err != nil || r.finished != 1 {
						t.Fatal("terminal scan outcome not reconciled", err, r.finished)
					}
				} else if !errors.Is(err, ErrLeaseLost) || r.finished != 0 {
					t.Fatal("exhausted scan processing permitted", err, r.finished)
				}
				if o.begins != 0 || o.creates != 0 {
					t.Fatal("exhausted outcome performed provider effect", o)
				}
			})
		}
	}
}
