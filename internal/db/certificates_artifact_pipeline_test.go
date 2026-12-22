package db_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/documentrender"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/google/uuid"
)

const certificatePipelineImage = "sha256:941b7e8d040d7cced727a31da136f5d6c659cc3839744c6b359dbe5340ebc4b8"
const certificatePipelineManifest = "5d49caa76a102605ecaf5800eeae7179c0f7cffb2a86508080e74f77b06efc50"

type certificatePipelineObject struct {
	identity certificates.ArtifactIdentity
	reserved *certificates.Artifact
	body     []byte
	metadata map[string]string
	puts     int
	gets     int
}

type certificatePipelineTransport struct {
	t         *testing.T
	objects   map[string]*certificatePipelineObject
	beforePut func(context.Context, certificates.ArtifactIdentity) error
	afterRead func() error
	tamper    string
	store     *certificates.Objects
}

func newCertificatePipelineTransport(t *testing.T) *certificatePipelineTransport {
	t.Helper()
	p := &certificatePipelineTransport{t: t, objects: map[string]*certificatePipelineObject{}}
	var err error
	p.store, err = certificates.NewObjects(certificates.ObjectConfig{AccountID: strings.Repeat("a", 32), AccessKeyID: "fixture", SecretAccessKey: "fixture-only", Bucket: "certificate-pipeline"}, p)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (p *certificatePipelineTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	if r.URL.Scheme != "https" || r.URL.Host != "certificate-pipeline."+strings.Repeat("a", 32)+".r2.cloudflarestorage.com" || (r.URL.RawPath != "" && r.URL.RawPath != r.URL.Path) || r.Header.Get("Authorization") == "" || r.Header.Get("Cookie") != "" {
		p.t.Error("SDK escaped isolated signed storage origin")
		return nil, certificates.ErrUnavailable
	}
	key := strings.TrimPrefix(r.URL.Path, "/")
	o := p.objects[key]
	if o == nil || r.URL.RawQuery != "x-id="+map[string]string{http.MethodPut: "PutObject", http.MethodGet: "GetObject"}[r.Method] {
		p.t.Error("SDK escaped original allocated object or closed operation")
		return nil, certificates.ErrUnavailable
	}
	response := func(status int, body []byte, headers http.Header) *http.Response {
		return &http.Response{StatusCode: status, Header: headers, Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), Request: r}
	}
	switch r.Method {
	case http.MethodPut:
		if p.beforePut == nil {
			return nil, certificates.ErrUnavailable
		}
		if err := p.beforePut(r.Context(), o.identity); err != nil {
			return nil, err
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, certificates.MaxPDFBytes+1))
		if err != nil || len(body) == 0 || len(body) > certificates.MaxPDFBytes || r.ContentLength != int64(len(body)) || r.Header.Get("If-None-Match") != "*" || r.Header.Get("Content-Type") != "application/pdf" {
			p.t.Error("unbounded or unconditional PDF write")
			return nil, certificates.ErrConflict
		}
		sum := sha256.Sum256(body)
		if o.reserved == nil || o.reserved.Size != int64(len(body)) || o.reserved.SHA256 != hex.EncodeToString(sum[:]) {
			p.t.Error("PDF differs from confirmed original render reservation")
			return nil, certificates.ErrConflict
		}
		want := map[string]string{"purpose": "certificate_pdf", "issue-id": o.identity.IssueID, "operation-id": o.identity.OperationID, "snapshot-sha256": o.identity.SnapshotSHA256, "image-id": o.identity.ImageID, "manifest-sha256": o.identity.ManifestSHA256, "sha256": hex.EncodeToString(sum[:])}
		got := map[string]string{}
		for name, values := range r.Header {
			if name, ok := strings.CutPrefix(strings.ToLower(name), "x-amz-meta-"); ok {
				if len(values) != 1 {
					return nil, certificates.ErrConflict
				}
				got[name] = values[0]
			}
		}
		if !reflect.DeepEqual(got, want) {
			p.t.Error("PDF metadata lost original identity")
			return nil, certificates.ErrConflict
		}
		o.puts++
		if o.body != nil {
			return response(412, []byte("<Error><Code>PreconditionFailed</Code></Error>"), http.Header{"Content-Type": {"application/xml"}}), nil
		}
		o.body, o.metadata = bytes.Clone(body), got
		return response(503, []byte("<Error><Code>ServiceUnavailable</Code><Message>fixture lost response</Message></Error>"), http.Header{"Content-Type": {"application/xml"}}), nil
	case http.MethodGet:
		o.gets++
		if o.body == nil {
			return response(404, []byte("<Error><Code>NoSuchKey</Code></Error>"), http.Header{"Content-Type": {"application/xml"}}), nil
		}
		body := bytes.Clone(o.body)
		if p.tamper == "bytes" {
			body[len(body)-1] ^= 1
		}
		headers := http.Header{"Content-Type": {"application/pdf"}, "Content-Length": {strconv.Itoa(len(body))}}
		for name, value := range o.metadata {
			headers.Set("X-Amz-Meta-"+name, value)
		}
		if p.tamper == "purpose" {
			headers.Set("X-Amz-Meta-Purpose", "finance_document")
		}
		out := response(200, body, headers)
		if p.afterRead != nil {
			after := p.afterRead
			p.afterRead = nil
			out.Body = &certificatePipelineRead{ReadCloser: out.Body, after: after}
		}
		return out, nil
	default:
		return nil, certificates.ErrUnavailable
	}
}

type certificatePipelineRead struct {
	io.ReadCloser
	after func() error
}

func (r *certificatePipelineRead) Close() error {
	return errors.Join(r.ReadCloser.Close(), r.after())
}

type certificatePipelineRenderer struct {
	runner *documentrender.Runner
	inputs [][]byte
	pdfs   [][]byte
}

func (r *certificatePipelineRenderer) Render(ctx context.Context, input []byte) (documentrender.Result, error) {
	original := bytes.Clone(input)
	result, err := r.runner.Render(ctx, input)
	if err != nil {
		return result, err
	}
	if !bytes.Equal(original, input) || result.SHA256 != sha256.Sum256(result.PDF) {
		return documentrender.Result{}, certificates.ErrConflict
	}
	r.inputs = append(r.inputs, original)
	r.pdfs = append(r.pdfs, bytes.Clone(result.PDF))
	return result, nil
}

type certificatePipelineQueue struct {
	store    *db.CertificateStore
	cancel   context.CancelFunc
	count    int
	archived []jobs.Message
	err      error
}

func (q *certificatePipelineQueue) Next(ctx context.Context) (*jobs.Message, error) {
	m, err := q.store.Next(ctx)
	if err != nil {
		q.err = err
		q.cancel()
	}
	return m, err
}

func (q *certificatePipelineQueue) Archive(ctx context.Context, m jobs.Message) error {
	err := q.store.Archive(ctx, m)
	if err != nil {
		q.err = err
		q.cancel()
		return err
	}
	q.archived = append(q.archived, m)
	if len(q.archived) == q.count {
		q.cancel()
	}
	return nil
}

func (q *certificatePipelineQueue) Fail(ctx context.Context, m jobs.Message, reason string, terminal bool) error {
	q.err = errors.Join(errors.New("pipeline delivery failed"), q.store.Fail(ctx, m, reason, terminal))
	q.cancel()
	return q.err
}

type certificatePipelineDownloads struct {
	store  *db.CertificateStore
	checks int
}

func (d *certificatePipelineDownloads) ConsumeGrant(ctx context.Context, hash [32]byte) (certificates.GrantAccess, error) {
	return d.store.ConsumeGrant(ctx, hash)
}

func (d *certificatePipelineDownloads) CheckDownload(ctx context.Context, access certificates.GrantAccess) error {
	d.checks++
	return d.store.CheckDownload(ctx, access)
}

func TestDisposableCertificateArtifactPipeline(t *testing.T) {
	if os.Getenv("CERTIFICATE_ARTIFACT_PIPELINE") != "1" {
		t.Skip("explicit local certificate artifact pipeline required")
	}
	for _, name := range []string{"TEST_DATABASE_URL", "TEST_MIGRATION_DATABASE_URL", "AO_SESSION_ID"} {
		if os.Getenv(name) == "" {
			t.Fatalf("opt-in requires %s", name)
		}
	}
	for name, value := range map[string]string{"DOCUMENTRENDER_TEST_RUNTIME": "/usr/bin/docker", "DOCUMENTRENDER_TEST_SOCKET": "/var/run/docker.sock", "DOCUMENTRENDER_TEST_IMAGE": certificatePipelineImage, "DOCUMENTRENDER_TEST_MANIFEST": certificatePipelineManifest} {
		if os.Getenv(name) != value {
			t.Fatalf("opt-in requires the retained local %s", name)
		}
	}
	c := documentrender.Config{RuntimePath: os.Getenv("DOCUMENTRENDER_TEST_RUNTIME"), SocketPath: os.Getenv("DOCUMENTRENDER_TEST_SOCKET"), ImageID: certificatePipelineImage, ManifestSHA256: certificatePipelineManifest, SessionID: os.Getenv("AO_SESSION_ID")}
	runner, err := documentrender.New(c)
	if err != nil {
		t.Fatal("required real renderer", err)
	}
	dockerConfig := t.TempDir()
	owned := func() []string {
		return strings.Fields(string(pipelineDocker(t, c, dockerConfig, "ps", "--all", "--quiet", "--no-trunc", "--filter=label=ao.session="+c.SessionID, "--filter=name=^/documentrender-")))
	}
	if len(owned()) != 0 {
		t.Fatal("preexisting renderer containers require separate owner cleanup")
	}
	t.Cleanup(func() {
		if ids := owned(); len(ids) != 0 {
			t.Error("renderer cleanup incomplete")
			pipelineDocker(t, c, dockerConfig, append([]string{"rm", "--force", "--"}, ids...)...)
			if len(owned()) != 0 {
				t.Error("owned renderer cleanup remains unresolved")
			}
		}
	})
	fixture := newAttendancePipelineFixture(t)
	f, source := fixture.f, fixture.store
	t.Cleanup(func() {
		if _, err := f.owner.Exec(context.Background(), "TRUNCATE app.certificate_operations CASCADE"); err != nil {
			t.Error(err)
		}
	})
	if _, err = source.Reconcile(f.ctx, f.sa, uuid.NewString(), f.class, attendance.ReconcileRequest{ExpectedClassRevision: 1, Reason: "TEST ONLY artifact pipeline"}); err != nil {
		t.Fatal("actual attendance admission", err)
	}
	attendanceQueue := db.NewAttendanceQueue(source)
	message, err := attendanceQueue.Next(f.ctx)
	if err != nil || message == nil {
		t.Fatal("actual attendance delivery", message, err)
	}
	if err = (attendance.Worker{Repository: source, Reports: fixture.reports}).HandleWork(f.ctx, *message); err != nil {
		t.Fatal("actual attendance publication", err)
	}
	if err = attendanceQueue.Archive(f.ctx, *message); err != nil {
		t.Fatal("actual attendance archive", err)
	}
	until := time.Now().UTC().Add(24 * time.Hour)
	approval := certificates.Approval{Version: "TEST ONLY", Operator: "TEST ONLY Café Operator", Signatory: "TEST ONLY Signatory", AttendanceBasis: "TEST ONLY attendance", CompletionConvention: "approved_calendar_date", ImageID: c.ImageID, ManifestSHA256: c.ManifestSHA256, RetentionPolicy: "TEST ONLY", RecordUntil: until, DocumentUntil: until, PublicUntil: until}
	store := db.NewCertificateStore(f.pool, f.accounts, f.financeFixture.store, source, &testEvidence{records: map[string]string{}}, db.CertificateOptions{Approval: approval, FilesOrigin: "https://files.example.test", RateKey: bytes.Repeat([]byte{18}, 32)})
	transport := newCertificatePipelineTransport(t)
	renderer := &certificatePipelineRenderer{runner: runner}
	worker := certificates.Worker{Repository: store, Renderer: renderer, Objects: transport.store}
	putChecks := 0
	transport.beforePut = func(ctx context.Context, identity certificates.ArtifactIdentity) error {
		var confirmed bool
		var raw []byte
		if err := f.pool.QueryRow(ctx, `SELECT o.state='confirmed' AND s.status='pending' AND NOT EXISTS(SELECT 1 FROM app.certificate_artifacts WHERE issue_id=d.issue_id),d.artifact FROM app.certificate_render_digests d JOIN app.certificate_operations o ON o.id=d.operation_id JOIN app.certificate_status s ON s.issue_id=d.issue_id WHERE d.issue_id=$1`, identity.IssueID).Scan(&confirmed, &raw); err != nil {
			return err
		}
		var artifact certificates.Artifact
		if !confirmed || json.Unmarshal(raw, &artifact) != nil || artifact.ArtifactIdentity != identity || artifact.Validate() != nil {
			return certificates.ErrRecovery
		}
		transport.objects[identity.ObjectKey()].reserved = &artifact
		page, err := store.List(ctx, f.session, certificates.Query{Limit: 20})
		if err != nil {
			return err
		}
		for _, view := range page.Items {
			if view.ID == identity.IssueID && (view.Status != "pending" || view.Download) {
				return certificates.ErrConflict
			}
		}
		putChecks++
		return nil
	}
	run := func(kinds ...string) {
		t.Helper()
		ctx, cancel := context.WithCancel(f.ctx)
		defer cancel()
		queue := &certificatePipelineQueue{store: store, cancel: cancel, count: len(kinds)}
		var delivered []jobs.Message
		var handleErr error
		handle := func(ctx context.Context, m jobs.Message) error {
			delivered = append(delivered, m)
			if len(delivered) > len(kinds) || m.Kind != kinds[len(delivered)-1] || m.ReadCount != 1 || m.ID < 1 {
				handleErr = certificates.ErrConflict
				return handleErr
			}
			if m.Kind == "certificate_render" {
				var identity certificates.ArtifactIdentity
				var snapshot []byte
				err := f.pool.QueryRow(ctx, `SELECT i.id,i.operation_id,i.snapshot FROM app.certificate_tasks t JOIN app.certificate_issues i ON i.id::text=convert_from(t.body,'UTF8')::jsonb->>'issue_id' WHERE t.id=$1 AND t.msg_id=$2 AND t.kind=$3`, m.OperationKey, m.ID, m.Kind).Scan(&identity.IssueID, &identity.OperationID, &snapshot)
				if err != nil {
					handleErr = err
					return err
				}
				sum := sha256.Sum256(snapshot)
				identity.SnapshotSHA256, identity.ImageID, identity.ManifestSHA256 = hex.EncodeToString(sum[:]), c.ImageID, c.ManifestSHA256
				if identity.Validate() != nil || transport.objects[identity.ObjectKey()] != nil {
					handleErr = certificates.ErrConflict
					return handleErr
				}
				transport.objects[identity.ObjectKey()] = &certificatePipelineObject{identity: identity}
			}
			handleErr = worker.HandleWork(ctx, m)
			return handleErr
		}
		err := (jobs.Worker{Queue: queue, Handle: handle, PollInterval: time.Millisecond}).Run(ctx)
		if !errors.Is(err, context.Canceled) || handleErr != nil || queue.err != nil || len(delivered) != len(kinds) || !reflect.DeepEqual(delivered, queue.archived) {
			t.Fatal("actual queue/decoder/worker/archive", err, handleErr, queue.err, delivered, queue.archived)
		}
	}
	classes, fence, err := source.ProofFinalization(f.ctx, f.request.BatchID)
	if err != nil || len(fence.Classes) != 1 || len(fence.Classes[0].Heads) != 0 {
		t.Fatal("actual common finalization proof", err)
	}
	hash, err := certificates.CurriculumHash(f.request.BatchID, classes)
	if err != nil {
		t.Fatal(err)
	}
	change := certificates.Change{Key: uuid.NewString(), Kind: "finalize", BatchID: f.request.BatchID, CurriculumSHA256: hash, CompletionDate: "2026-01-01"}
	if receipt, err := store.Change(f.ctx, f.sa, change); err != nil || receipt.State != "confirmed" || receipt.OperationID != change.Key {
		t.Fatal("original finalization", receipt, err)
	}
	run("certificate_evaluate", "certificate_evaluate", "certificate_render")
	page, err := store.List(f.ctx, f.session, certificates.Query{Limit: 20})
	if err != nil || len(page.Items) != 1 || page.Items[0].Status != "valid" || !page.Items[0].Download || putChecks != 1 || len(renderer.pdfs) != 1 || len(transport.objects) != 1 {
		t.Fatal("real artifact issuance", page, err)
	}
	issued := page.Items[0]
	var artifact certificates.Artifact
	var raw, snapshot []byte
	var publicID string
	if err = f.pool.QueryRow(f.ctx, "SELECT a.body,i.snapshot,i.public_id FROM app.certificate_artifacts a JOIN app.certificate_issues i ON i.id=a.issue_id WHERE i.id=$1", issued.ID).Scan(&raw, &snapshot, &publicID); err != nil || json.Unmarshal(raw, &artifact) != nil || artifact.Validate() != nil {
		t.Fatal("original artifact receipt", err)
	}
	original := bytes.Clone(renderer.pdfs[0])
	o := transport.objects[artifact.ObjectKey()]
	if o == nil || o.puts != 1 || o.gets != 1 || !bytes.Equal(o.body, original) || !bytes.Equal(snapshot, renderer.inputs[0]) || !bytes.HasPrefix(original, []byte("%PDF-")) || !bytes.Contains(snapshot, []byte("Café")) {
		t.Fatal("lost response changed original artifact or snapshot")
	}
	if verified, err := store.Verify(f.ctx, publicID); err != nil || verified.Status != "valid" {
		t.Fatal("confirmed public validity", verified, err)
	}
	if _, err := store.Grant(f.ctx, f.sa, issued.ID); !errors.Is(err, certificates.ErrNotFound) {
		t.Fatal("foreign owner granted download", err)
	}
	downloadProof := &certificatePipelineDownloads{store: store}
	download := certificates.DownloadService{Repository: downloadProof, Objects: transport.store}
	grant := func() string {
		t.Helper()
		g, err := store.Grant(f.ctx, f.session, issued.ID)
		if err != nil || !strings.HasPrefix(g.URL, "https://files.example.test/v1/certificate-files/") {
			t.Fatal("owned file grant", err)
		}
		return strings.TrimPrefix(g.URL, "https://files.example.test/v1/certificate-files/")
	}
	token := grant()
	if body, err := download.Redeem(f.ctx, token); err != nil || !bytes.Equal(body.PDF, original) || downloadProof.checks != 1 {
		t.Fatal("real artifact owner download", err)
	}
	reads := o.gets
	if body, err := download.Redeem(f.ctx, token); err == nil || len(body.PDF) != 0 || o.gets != reads {
		t.Fatal("consumed grant reused", err)
	}
	for _, mutation := range []string{"bytes", "purpose"} {
		transport.tamper = mutation
		if _, err := transport.store.Get(f.ctx, artifact); !errors.Is(err, certificates.ErrConflict) {
			t.Fatal("corrupt SDK read accepted", mutation, err)
		}
		transport.tamper = ""
		if body, err := transport.store.Get(f.ctx, artifact); err != nil || !bytes.Equal(body, original) {
			t.Fatal("restored original read", err)
		}
	}
	token = grant()
	var revoked certificates.Receipt
	reached := false
	transport.afterRead = func() error {
		reached = true
		var err error
		revoked, err = store.Change(f.ctx, f.sa, certificates.Change{Key: uuid.NewString(), Kind: "revoke", BatchID: issued.BatchID, FamilyID: issued.FamilyID, ExpectedRevision: issued.ExpectedRevision, Reason: "TEST ONLY fetch boundary", SourceRef: "TEST ONLY original correction"})
		return err
	}
	if body, err := download.Redeem(f.ctx, token); !errors.Is(err, certificates.ErrNotFound) || len(body.PDF) != 0 || !reached || revoked.State != "confirmed" || downloadProof.checks != 2 {
		t.Fatal("revoke during object fetch exposed bytes", err, reached, revoked)
	}
	if _, err := store.Grant(f.ctx, f.session, issued.ID); err == nil {
		t.Fatal("revoked issue granted download")
	}
	if verified, err := store.Verify(f.ctx, publicID); err != nil || verified.Status != "revoked" {
		t.Fatal("confirmed revocation", verified, err)
	}
	reissue := certificates.Change{Key: uuid.NewString(), Kind: "reissue", BatchID: issued.BatchID, FamilyID: issued.FamilyID, ExpectedRevision: revoked.Revision, Reason: "TEST ONLY restored eligibility", SourceRef: "TEST ONLY source confirmation"}
	if receipt, err := store.Change(f.ctx, f.sa, reissue); err != nil || receipt.State != "confirmed" || receipt.OperationID != reissue.Key {
		t.Fatal("linked reissue", receipt, err)
	}
	run("certificate_evaluate", "certificate_render")
	page, err = store.List(f.ctx, f.session, certificates.Query{Limit: 20})
	if err != nil || len(page.Items) != 2 || len(renderer.pdfs) != 2 || len(transport.objects) != 2 || putChecks != 2 {
		t.Fatal("replacement result", page, err)
	}
	valid, replaced := 0, 0
	for _, v := range page.Items {
		if v.ID == issued.ID && v.Status == "replaced" && !v.Download && v.Serial == issued.Serial {
			replaced++
		}
		if v.ID != issued.ID && v.Status == "valid" && v.Download && v.PreviousID == issued.ID && v.Serial != issued.Serial {
			valid++
		}
	}
	if valid != 1 || replaced != 1 || o.puts != 1 {
		t.Fatal("replacement lost one-active or original identity", page)
	}
	if body, err := transport.store.Get(f.ctx, artifact); err != nil || !bytes.Equal(body, original) {
		t.Fatal("replacement changed original PDF", err)
	}
	if verified, err := store.Verify(f.ctx, publicID); err != nil || verified.Status != "replaced" {
		t.Fatal("old public status", verified, err)
	}
}
