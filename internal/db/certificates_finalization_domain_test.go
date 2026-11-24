package db

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/jackc/pgx/v5"
)

// These typed fixtures exercise the callback's actual read sequence, not SQL
// execution, independent receipt authentication or provider authority.
type certificateDomainCutFixture struct {
	graph certificateCapacityGraph
	ids   []string
	err   error
}

func (f *certificateDomainCutFixture) AnchorIDsTx(context.Context, pgx.Tx) ([]string, error) {
	return f.ids, f.err
}
func (f *certificateDomainCutFixture) GraphAt(_ context.Context, _ pgx.Tx, epoch int64, generation uint64) (certificateCapacityGraph, error) {
	if epoch != f.graph.SourceEpoch || generation != f.graph.ChannelGeneration {
		return certificateCapacityGraph{}, certificates.ErrRecovery
	}
	return f.graph, f.err
}

type certificateDomainRow struct {
	values []any
	err    error
}

func (r certificateDomainRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != len(r.values) {
		return fmt.Errorf("fixture scan width %d != %d", len(dest), len(r.values))
	}
	for i, value := range r.values {
		reflect.ValueOf(dest[i]).Elem().Set(reflect.ValueOf(value))
	}
	return nil
}

type certificateDomainTx struct {
	pgx.Tx
	original              certificateOperation
	snapshot              certificates.FinalizationSnapshot
	raw                   []byte
	head, pending, course string
	revision              uint64
	now                   time.Time
	missing               bool
	reads                 int
}

func (f *certificateDomainTx) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	f.reads++
	o := f.original
	switch {
	case sql == "SELECT clock_timestamp()":
		return certificateDomainRow{values: []any{f.now}}
	case strings.Contains(sql, "FROM app.certificate_operations"):
		if f.missing {
			return certificateDomainRow{err: pgx.ErrNoRows}
		}
		return certificateDomainRow{values: []any{o.ID, o.Kind, o.ActorID, o.BatchID, o.State, o.TaskID, o.Epoch, o.Hash, o.Intent, o.Result, o.CreatedAt, o.AdmittedAt, o.AdmissionUntil, o.PreparedUntil}}
	case strings.Contains(sql, "FROM app.certificate_curricula"):
		return certificateDomainRow{values: []any{f.head, f.revision, f.pending}}
	case sql == "SELECT course_id FROM app.batches WHERE id=$1":
		return certificateDomainRow{values: []any{f.course}}
	case strings.Contains(sql, "FROM app.certificate_finalizations"):
		s := f.snapshot
		classes := certificateJSON(struct {
			BatchID string                        `json:"batch_id"`
			Classes []attendance.ClassDisposition `json:"classes"`
		}{s.BatchID, s.Classes})
		return certificateDomainRow{values: []any{f.raw, hashBytes(f.raw), s.BatchID, s.CourseID, s.Revision, s.ParentID, hashBytes(classes)}}
	}
	return certificateDomainRow{err: fmt.Errorf("unexpected fixture query: %s", sql)}
}

type certificateDomainFixture struct {
	domain                 *certificateFinalizationDomain
	tx                     *certificateDomainTx
	cut                    *certificateDomainCutFixture
	command                recovery.CertificateCommandRequestV2
	fenceErr, actorErr     error
	fenceHook              func()
	fenceCalls, actorCalls int
}

func newCertificateDomainFixture(t *testing.T, state string) *certificateDomainFixture {
	t.Helper()
	o := certificateCapacityNodeTestFixture(t, 1, "finalize").root
	var in certificateIntent
	if err := certificateDecode(o.Intent, &in); err != nil {
		t.Fatal(err)
	}
	var snapshot certificates.FinalizationSnapshot
	if err := certificateDecode(in.Candidate, &snapshot); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	o.CreatedAt = now.Add(-time.Minute)
	o.AdmittedAt, o.AdmissionUntil, o.PreparedUntil = o.CreatedAt, o.CreatedAt.Add(certificates.AdmissionLifetime), o.CreatedAt.Add(certificates.PreparedLifetime)
	in.CreatedAt, in.AdmittedAt, in.AdmissionUntil, in.PreparedUntil = o.CreatedAt, o.AdmittedAt, o.AdmissionUntil, o.PreparedUntil
	snapshot.FinalizedAt = o.CreatedAt
	snapshot.Approval.RecordUntil = now.Add(24 * time.Hour)
	snapshot.Approval.DocumentUntil, snapshot.Approval.PublicUntil = now.Add(12*time.Hour), now.Add(12*time.Hour)
	in.Candidate = certificateJSON(snapshot)
	o.Intent = certificateJSON(in)
	o.Result = certificateJSON(certificateResult{Receipt: certificates.Receipt{OperationID: o.ID, ResourceID: o.ID, Revision: snapshot.Revision, State: "confirmed"}, Data: in.Candidate})
	o.State = state
	if state == "prepared" {
		o.Result = nil
	}
	f := &certificateDomainFixture{tx: &certificateDomainTx{original: o, snapshot: snapshot, raw: bytes.Clone(in.Candidate), course: snapshot.CourseID, now: now}, command: *in.Command}
	f.cut = &certificateDomainCutFixture{graph: *in.CapacityGraph, ids: []string{o.ActorID, in.CapacityGraph.Enrollments[0].StudentID}}
	f.project(state)
	var err error
	f.domain, err = newCertificateFinalizationDomain(o, f.command, f.cut, func(context.Context, pgx.Tx) error {
		f.fenceCalls++
		if f.fenceHook != nil {
			f.fenceHook()
		}
		return f.fenceErr
	}, func(context.Context, pgx.Tx) (live.Authority, error) { f.actorCalls++; return in.Authority, f.actorErr })
	if err != nil {
		t.Fatal("fixture domain", err)
	}
	return f
}

func (f *certificateDomainFixture) project(state string) {
	f.tx.original.State = state
	if state == "confirmed" {
		f.tx.head, f.tx.revision, f.tx.pending = f.tx.snapshot.ID, f.tx.snapshot.Revision, ""
	} else {
		f.tx.head, f.tx.revision, f.tx.pending = f.tx.snapshot.ParentID, f.tx.snapshot.Revision-1, f.tx.original.ID
	}
	if state == "prepared" {
		f.tx.original.Result = nil
	} else {
		f.tx.original.Result = certificateJSON(certificateResult{Receipt: certificates.Receipt{OperationID: f.tx.original.ID, ResourceID: f.tx.original.ID, Revision: f.tx.snapshot.Revision, State: "confirmed"}, Data: f.tx.raw})
	}
}

func TestCertificateFinalizationDomainLifecycle(t *testing.T) {
	for _, state := range []string{"prepared", "applied", "confirmed"} {
		t.Run(state, func(t *testing.T) {
			f := newCertificateDomainFixture(t, state)
			for _, phase := range []commandProofPhase{commandProofRead, commandProofTransition, commandProofConfirm} {
				if err := f.domain.CheckAt(context.Background(), f.tx, phase); err != nil {
					t.Fatal(err)
				}
			}
			g, err := f.domain.GraphAt(context.Background(), f.tx)
			if err != nil || g.TotalOperations != 7 || g.TotalReceipts != 14 {
				t.Fatal(g.TotalOperations, err)
			}
			if f.fenceCalls != 4 || f.actorCalls != 4 {
				t.Fatal("callbacks were not reached")
			}
			g.Enrollments[0].StudentID = g.ActorID
			if _, err = f.domain.GraphAt(context.Background(), f.tx); err != nil {
				t.Fatal("returned graph mutated retained seal", err)
			}
			ids, err := f.domain.AnchorIDsTx(context.Background(), f.tx)
			if err != nil || len(ids) != 2 {
				t.Fatal(ids, err)
			}
			ids[0] = "changed"
			if _, err = f.domain.AnchorIDsTx(context.Background(), f.tx); err != nil {
				t.Fatal("returned anchors mutated cut", err)
			}
		})
	}
	f := newCertificateDomainFixture(t, "prepared")
	deadline := f.domain.deadline
	for _, state := range []string{"applied", "confirmed"} {
		f.project(state)
		if err := f.domain.CheckAt(context.Background(), f.tx, commandProofConfirm); err != nil {
			t.Fatal("same original phase advance", err)
		}
		if f.domain.deadline != deadline {
			t.Fatal("phase advance renewed deadline")
		}
	}
}

func TestCertificateFinalizationDomainRefusalAndRestore(t *testing.T) {
	mutations := map[string]func(*certificateDomainFixture){
		"missing original":         func(f *certificateDomainFixture) { f.tx.missing = true },
		"rewound phase":            func(f *certificateDomainFixture) { f.project("prepared") },
		"rewound curriculum":       func(f *certificateDomainFixture) { f.tx.head = ""; f.tx.revision = 0 },
		"foreign pending":          func(f *certificateDomainFixture) { f.tx.pending = f.tx.original.ActorID },
		"wrong course":             func(f *certificateDomainFixture) { f.tx.course = f.tx.original.ActorID },
		"restored snapshot":        func(f *certificateDomainFixture) { f.tx.raw = []byte(`{}`) },
		"missing purchase receipt": func(f *certificateDomainFixture) { f.cut.err = certificates.ErrRecovery },
		"changed sealed member": func(f *certificateDomainFixture) {
			f.cut.graph.Enrollments = append([]certificates.Enrollment{}, f.cut.graph.Enrollments...)
			f.cut.graph.Enrollments[0].CaptureSHA256 = strings.Repeat("0", 64)
		},
		"changed cost":              func(f *certificateDomainFixture) { f.cut.graph.TotalOperations-- },
		"attendance changed":        func(f *certificateDomainFixture) { f.fenceErr = attendance.ErrConflict },
		"current authority lost":    func(f *certificateDomainFixture) { f.actorErr = identity.ErrForbidden },
		"changed after fence wait":  func(f *certificateDomainFixture) { f.fenceHook = func() { f.tx.head = f.tx.original.ActorID } },
		"deadline after fence wait": func(f *certificateDomainFixture) { f.fenceHook = func() { f.tx.now = f.domain.deadline } },
		"rebound envelope": func(f *certificateDomainFixture) {
			var in certificateIntent
			_ = certificateDecode(f.tx.original.Intent, &in)
			in.Command.RequestBody += " "
			in.Command.RequestSHA256 = certificateHash([]byte(in.Command.RequestBody))
			f.tx.original.Intent = certificateJSON(in)
		},
		"aborted result": func(f *certificateDomainFixture) {
			var r certificateResult
			_ = certificateDecode(f.tx.original.Result, &r)
			r.Error = "operation_aborted"
			r.Receipt.State = "rejected"
			f.tx.original.Result = certificateJSON(r)
		},
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			f := newCertificateDomainFixture(t, "confirmed")
			if err := f.domain.CheckAt(context.Background(), f.tx, commandProofRead); err != nil {
				t.Fatal("positive before", err)
			}
			original := f.tx.original
			raw := bytes.Clone(f.tx.raw)
			graph := f.cut.graph
			now := f.tx.now
			mutate(f)
			if g, err := f.domain.GraphAt(context.Background(), f.tx); err == nil || len(g.Nodes) != 0 {
				t.Fatal("changed domain supplied graph", err)
			}
			f.tx.original, f.tx.raw, f.cut.graph, f.tx.now = original, raw, graph, now
			f.tx.missing = false
			f.tx.course = f.tx.snapshot.CourseID
			f.cut.err = nil
			f.fenceErr = nil
			f.actorErr = nil
			f.fenceHook = nil
			f.project("confirmed")
			if err := f.domain.CheckAt(context.Background(), f.tx, commandProofRead); err != nil {
				t.Fatal("restored positive", err)
			}
		})
	}
}

func TestCertificateFinalizationDomainOriginalAndAnchors(t *testing.T) {
	f := newCertificateDomainFixture(t, "confirmed")
	for _, mutate := range []func(*recovery.CertificateCommandRequestV2){
		func(c *recovery.CertificateCommandRequestV2) {
			c.RequestBody += " "
			c.RequestSHA256 = certificateHash([]byte(c.RequestBody))
		},
		func(c *recovery.CertificateCommandRequestV2) { c.ChannelGeneration++ },
		func(c *recovery.CertificateCommandRequestV2) { c.ActorID = c.BatchID },
	} {
		c := f.command
		mutate(&c)
		if d, err := newCertificateFinalizationDomain(f.tx.original, c, f.cut, f.domain.fence, f.domain.authorize); err == nil || d != nil {
			t.Fatal("substituted original accepted")
		}
	}
	ids := append([]string{}, f.cut.ids...)
	f.cut.ids = f.cut.ids[:1]
	if got, err := f.domain.AnchorIDsTx(context.Background(), f.tx); err == nil || got != nil {
		t.Fatal("incomplete anchor union accepted")
	}
	f.cut.ids = ids
	if _, err := f.domain.AnchorIDsTx(context.Background(), f.tx); err != nil {
		t.Fatal("restored anchors", err)
	}
	if _, _, err := (*CertificateStore)(nil).prepareCertificateFinalizationCommandProof(context.Background(), nil, identity.Session{}, f.command); err == nil {
		t.Fatal("missing concrete proof dependencies accepted")
	}
}

func TestCertificateFinalizationDomainReachedCancellation(t *testing.T) {
	f := newCertificateDomainFixture(t, "confirmed")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reached := make(chan struct{})
	result := make(chan error, 1)
	f.domain.fence = func(ctx context.Context, _ pgx.Tx) error { close(reached); <-ctx.Done(); return ctx.Err() }
	go func() { result <- f.domain.CheckAt(ctx, f.tx, commandProofRead) }()
	select {
	case <-reached:
	case <-time.After(time.Second):
		t.Fatal("fence not reached")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("canceled callback did not settle")
	}
	if f.actorCalls != 0 {
		t.Fatal("authority callback reached after canceled fence")
	}
	f.domain.fence = func(context.Context, pgx.Tx) error { return nil }
	if err := f.domain.CheckAt(context.Background(), f.tx, commandProofRead); err != nil {
		t.Fatal("restored positive", err)
	}
}

type certificateDomainAttendanceFixture struct {
	CertificateAttendance
	classes      []attendance.ClassDisposition
	fence        attendance.CurrentFence
	err          error
	prepareCalls int
	nilCheck     bool
}

func (f *certificateDomainAttendanceFixture) ProofFinalization(context.Context, string) ([]attendance.ClassDisposition, attendance.CurrentFence, error) {
	return f.classes, f.fence, f.err
}

func (f *certificateDomainAttendanceFixture) PrepareCertificateFence(_ context.Context, original attendance.CurrentFence) (func(context.Context, pgx.Tx) error, error) {
	f.prepareCalls++
	if !bytes.Equal(certificateJSON(original.Classes), certificateJSON(f.fence.Classes)) {
		return nil, certificates.ErrStale
	}
	if f.nilCheck {
		return nil, nil
	}
	return func(context.Context, pgx.Tx) error { return nil }, nil
}

func TestCertificateFinalizationDomainFullAttendanceOriginal(t *testing.T) {
	f := newCertificateDomainFixture(t, "confirmed")
	snapshot := f.domain.snapshot
	source := &certificateDomainAttendanceFixture{classes: snapshot.Classes, fence: snapshot.Fence}
	source.fence.CurriculumRevision = 0
	source.fence.CurriculumSHA256 = ""
	if check, err := prepareCertificateFinalizationFence(context.Background(), source, snapshot); err != nil || check == nil {
		t.Fatal("positive", err)
	}
	source.classes = append([]attendance.ClassDisposition{}, snapshot.Classes...)
	source.classes[0].Journal.ReceiptSHA256 = strings.Repeat("0", 64)
	if check, err := prepareCertificateFinalizationFence(context.Background(), source, snapshot); err == nil || check != nil {
		t.Fatal("changed disposition receipt accepted")
	}
	if source.prepareCalls != 1 {
		t.Fatal("changed original reached fence acquisition")
	}
	source.classes = snapshot.Classes
	source.fence.Classes = append([]attendance.ClassFence{}, snapshot.Fence.Classes...)
	source.fence.Classes[0].Heads = []attendance.HeadFence{}
	if check, err := prepareCertificateFinalizationFence(context.Background(), source, snapshot); err == nil || check != nil {
		t.Fatal("non-nil selected heads accepted")
	}
	source.fence = snapshot.Fence
	source.nilCheck = true
	if check, err := prepareCertificateFinalizationFence(context.Background(), source, snapshot); err == nil || check != nil {
		t.Fatal("missing frozen callback accepted")
	}
	source.nilCheck = false
	source.err = certificates.ErrRecovery
	if check, err := prepareCertificateFinalizationFence(context.Background(), source, snapshot); err == nil || check != nil {
		t.Fatal("missing independent source accepted")
	}
	source.err = nil
	if check, err := prepareCertificateFinalizationFence(context.Background(), source, snapshot); err != nil || check == nil {
		t.Fatal("restored positive", err)
	}
}
