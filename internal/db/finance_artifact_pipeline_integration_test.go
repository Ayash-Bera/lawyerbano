package db_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/documentrender"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
)

const pipelineImage = "sha256:4d40972e96f870cc1fed54d2795ea65b44e6b50df5f4d466fc50d4da4ae9a1c7"
const pipelineManifest = "788b85756a8928223d5afcf6fbc0d8a8d5688ecf867509b1ba26f84537559ad8"

func TestDisposableFinanceArtifactPipeline(t *testing.T) {
	if os.Getenv("FINANCE_ARTIFACT_PIPELINE") != "1" {
		t.Skip("local artifact pipeline requires FINANCE_ARTIFACT_PIPELINE=1")
	}
	for _, name := range []string{"TEST_DATABASE_URL", "TEST_MIGRATION_DATABASE_URL", "AO_SESSION_ID"} {
		if os.Getenv(name) == "" {
			t.Fatalf("opt-in requires %s", name)
		}
	}
	for name, value := range map[string]string{
		"DOCUMENTRENDER_TEST_RUNTIME": "/usr/bin/docker", "DOCUMENTRENDER_TEST_SOCKET": "/var/run/docker.sock",
		"DOCUMENTRENDER_TEST_IMAGE": pipelineImage, "DOCUMENTRENDER_TEST_MANIFEST": pipelineManifest,
	} {
		if os.Getenv(name) != value {
			t.Fatalf("opt-in requires the agreed explicit %s", name)
		}
	}
	c := documentrender.Config{RuntimePath: os.Getenv("DOCUMENTRENDER_TEST_RUNTIME"), SocketPath: os.Getenv("DOCUMENTRENDER_TEST_SOCKET"), ImageID: pipelineImage, ManifestSHA256: pipelineManifest, SessionID: os.Getenv("AO_SESSION_ID")}
	runner, err := documentrender.New(c)
	if err != nil {
		t.Fatal("required local renderer", err)
	}
	configDir := t.TempDir()
	owned := func() []string {
		t.Helper()
		out := pipelineDocker(t, c, configDir, "ps", "--all", "--quiet", "--no-trunc", "--filter=label=ao.session="+c.SessionID, "--filter=name=^/documentrender-")
		return strings.Fields(string(out))
	}
	if ids := owned(); len(ids) != 0 {
		t.Fatal("preexisting owned renderer containers must be resolved by their owner", ids)
	}
	t.Cleanup(func() {
		if ids := owned(); len(ids) != 0 {
			t.Error("pipeline left owned renderer containers", ids)
			pipelineDocker(t, c, configDir, append([]string{"rm", "--force", "--"}, ids...)...)
			if left := owned(); len(left) != 0 {
				t.Error("owned cleanup unconfirmed", left)
			}
		}
	})
	t.Run("invoice_and_linked_credit", func(t *testing.T) { pipelineDocuments(t, runner) })
	t.Run("text_fidelity_refusal", func(t *testing.T) { pipelineRefusal(t, runner) })
	t.Run("scoped_exports", pipelineExports)
}

func pipelineDocker(t *testing.T, c documentrender.Config, dir string, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.RuntimePath, append([]string{"--host=unix://" + c.SocketPath, "--config=" + dir}, args...)...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C", "LC_ALL=C"}
	out, err := cmd.Output()
	if err != nil {
		t.Fatal("required local container command", err)
	}
	return out
}

type pipelineObject struct {
	body       []byte
	puts, gets int
}

type pipelineObjects struct {
	t         *testing.T
	mu        sync.Mutex
	objects   map[string]*pipelineObject
	target    *url.URL
	transport http.RoundTripper
	tamper    string
	afterRead map[string]func() error
	store     *finance.Artifacts
}

func newPipelineObjects(t *testing.T) *pipelineObjects {
	t.Helper()
	p := &pipelineObjects{t: t, objects: map[string]*pipelineObject{}, afterRead: map[string]func() error{}}
	server := httptest.NewTLSServer(http.HandlerFunc(p.serve))
	t.Cleanup(server.Close)
	p.target, _ = url.Parse(server.URL)
	p.transport = server.Client().Transport
	var err error
	p.store, err = finance.NewArtifacts(finance.ArtifactConfig{AccountID: strings.Repeat("a", 32), AccessKeyID: "pipeline-test", SecretAccessKey: "pipeline-test-only", Bucket: "pipeline-test"}, p)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (p *pipelineObjects) allow(key string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.objects[key] = &pipelineObject{}
}

func (p *pipelineObjects) state(key string) pipelineObject {
	p.mu.Lock()
	defer p.mu.Unlock()
	v := *p.objects[key]
	v.body = bytes.Clone(v.body)
	return v
}

func (p *pipelineObjects) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" || r.URL.Host != "pipeline-test."+strings.Repeat("a", 32)+".r2.cloudflarestorage.com" || r.URL.RawQuery != "x-id="+map[string]string{"PUT": "PutObject", "GET": "GetObject"}[r.Method] {
		p.t.Error("SDK request escaped fixed synthetic origin or operation")
		return nil, finance.ErrArtifactUnavailable
	}
	key := strings.TrimPrefix(r.URL.Path, "/")
	p.mu.Lock()
	_, allowed := p.objects[key]
	var after func() error
	if r.Method == http.MethodGet {
		after = p.afterRead[key]
		delete(p.afterRead, key)
	}
	p.mu.Unlock()
	if !allowed || (r.Method != http.MethodGet && r.Method != http.MethodPut) {
		p.t.Error("SDK request escaped exact allocated object keys")
		return nil, finance.ErrArtifactUnavailable
	}
	clone := r.Clone(r.Context())
	address := *r.URL
	address.Scheme, address.Host = p.target.Scheme, p.target.Host
	clone.URL, clone.Host = &address, address.Host
	response, err := p.transport.RoundTrip(clone)
	if err == nil && after != nil {
		response.Body = &pipelineAfterRead{ReadCloser: response.Body, after: after}
	}
	return response, err
}

type pipelineAfterRead struct {
	io.ReadCloser
	after func() error
}

func (r *pipelineAfterRead) Close() error { return errors.Join(r.ReadCloser.Close(), r.after()) }

func (p *pipelineObjects) serve(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	key := strings.TrimPrefix(r.URL.Path, "/")
	o := p.objects[key]
	if o == nil || r.Header.Get("Authorization") == "" {
		p.t.Error("unbound or unsigned local SDK request")
		w.WriteHeader(http.StatusForbidden)
		return
	}
	switch r.Method {
	case http.MethodPut:
		o.puts++
		if r.Header.Get("If-None-Match") != "*" {
			p.t.Error("unconditional artifact write")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, finance.ExportMaxBytes+1))
		sum := sha256.Sum256(body)
		if err != nil || len(body) == 0 || len(body) > finance.ExportMaxBytes || r.Header.Get("X-Amz-Meta-Sha256") != hex.EncodeToString(sum[:]) || r.ContentLength != int64(len(body)) {
			p.t.Error("invalid SDK body or hash metadata", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		if o.body != nil {
			w.WriteHeader(http.StatusPreconditionFailed)
			_, _ = io.WriteString(w, "<Error><Code>PreconditionFailed</Code></Error>")
			return
		}
		o.body = bytes.Clone(body)
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, "<Error><Code>ServiceUnavailable</Code><Message>synthetic lost response</Message></Error>")
	case http.MethodGet:
		o.gets++
		if o.body == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		body := bytes.Clone(o.body)
		if p.tamper == key {
			body[0] ^= 1
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		_, _ = w.Write(body)
	default:
		p.t.Error("unexpected local storage method")
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

type pipelineRenderer struct {
	*documentrender.Runner
	calls int
}

func (r *pipelineRenderer) Render(ctx context.Context, snapshot []byte) (documentrender.Result, error) {
	r.calls++
	return r.Runner.Render(ctx, snapshot)
}

func pipelineApprove(t *testing.T, f financeFixture, d finance.Document, content finance.DocumentContent) {
	t.Helper()
	raw, err := json.Marshal(content)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(raw)
	series := f.documentSeries(t, d.Kind)
	result, err := f.owner.Exec(f.ctx, `INSERT INTO app.document_approvals(document_id,order_id,refund_id,source_operation_id,tax_profile_version_id,approval_ref,content,content_hash,series_id,template_id,template_version,locale,image_id,manifest_sha256) SELECT d.id,d.order_id,d.refund_id,d.source_operation_id,q.tax_profile_version_id,'TEST ONLY local artifact pipeline',$2,$3,$4,'lawyerbano-finance-v1',1,'en-IN',$5,$6 FROM app.finance_documents d JOIN app.checkout_orders o ON o.id=d.order_id JOIN app.payment_quotes q ON q.id=o.quote_id WHERE d.id=$1`, d.ID, raw, hash[:], series, pipelineImage, pipelineManifest)
	if err != nil || result.RowsAffected() != 1 {
		t.Fatal("synthetic approval", err)
	}
}

func pipelineAllocation(t *testing.T, f financeFixture, id string) string {
	t.Helper()
	var snapshot, hash []byte
	var number string
	if err := f.pool.QueryRow(f.ctx, "SELECT snapshot,snapshot_hash,number FROM app.document_allocations WHERE document_id=$1", id).Scan(&snapshot, &hash, &number); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(snapshot)
	var v finance.DocumentSnapshot
	if json.Unmarshal(snapshot, &v) != nil || finance.ValidateDocumentSnapshot(v) != nil || v.Number != number || !bytes.Equal(sum[:], hash) {
		t.Fatal("allocation identity mismatch")
	}
	return string(snapshot)
}

func pipelineRender(t *testing.T, f financeFixture, actor identity.Session, d finance.Document, content finance.DocumentContent, runner *documentrender.Runner, objects *pipelineObjects, recoverReceipt bool) (finance.Document, finance.DocumentArtifact, finance.DownloadGrant) {
	t.Helper()
	pipelineApprove(t, f, d, content)
	op := uuid.NewString()
	in := finance.RevisionRequest{ExpectedRevision: d.Revision}
	if result, err := f.store.RequestDocumentRender(f.ctx, actor, d.ID, op, in); err != nil || result.Status != "confirmed" {
		t.Fatal("render request", result, err)
	}
	before := pipelineAllocation(t, f, d.ID)
	w, err := f.store.LoadDocumentWork(f.ctx, d.ID)
	if err != nil || w.OperationID != op || string(w.Snapshot) != before || w.ImageID != pipelineImage || w.ManifestSHA256 != pipelineManifest {
		t.Fatal("allocated work", err)
	}
	key := "finance/documents/" + d.ID + ".pdf"
	objects.allow(key)
	r := &pipelineRenderer{Runner: runner}
	service := finance.NewDocumentService(f.store, r, objects.store, pipelineImage, pipelineManifest)
	if recoverReceipt {
		f.journal.failStage = "applied"
	}
	err = service.Process(f.ctx, d.ID)
	if recoverReceipt {
		if !errors.Is(err, checkout.ErrPending) {
			t.Fatal("expected unconfirmed result receipt", err)
		}
		f.journal.failStage = ""
		if _, err := f.store.DocumentArtifact(f.ctx, f.session, d.ID); err == nil {
			t.Fatal("unconfirmed artifact escaped")
		}
		if err := f.store.ReconcileFinancial(f.ctx); err != nil {
			t.Fatal("result receipt recovery", err)
		}
	} else if err != nil {
		t.Fatal("real document service", err)
	}
	stored := objects.state(key)
	if stored.puts != 1 || stored.gets != 1 || r.calls != 1 || !bytes.HasPrefix(stored.body, []byte("%PDF-")) || !bytes.HasSuffix(bytes.TrimSpace(stored.body), []byte("%%EOF")) {
		t.Fatal("real render and ambiguous PUT readback", stored.puts, stored.gets, r.calls)
	}
	d, err = f.store.Document(f.ctx, f.session, d.ID)
	if err != nil || d.Status != "ready" || d.OperationStatus != "confirmed" || d.Number == nil || d.SHA256 == nil || !d.AllowedActions.Download {
		t.Fatal("confirmed document", d, err)
	}
	a, err := f.store.DocumentArtifact(f.ctx, f.session, d.ID)
	sum := sha256.Sum256(stored.body)
	if err != nil || a.SHA256 != hex.EncodeToString(sum[:]) || *d.SHA256 != a.SHA256 || a.Size != int64(len(stored.body)) || a.ObjectKey != key || a.ImageID != pipelineImage || a.ManifestSHA256 != pipelineManifest {
		t.Fatal("first descriptor", a, err)
	}
	if err := service.Process(f.ctx, d.ID); !errors.Is(err, checkout.ErrConflict) || r.calls != 1 || objects.state(key).puts != 1 || pipelineAllocation(t, f, d.ID) != before {
		t.Fatal("confirmed work regenerated or allocation changed", err)
	}
	if replay, err := f.store.RequestDocumentRender(f.ctx, actor, d.ID, op, in); err != nil || replay.Status != "confirmed" || pipelineAllocation(t, f, d.ID) != before {
		t.Fatal("request recovery changed allocation", err)
	}
	grant, err := f.store.CreateDocumentDownload(f.ctx, f.session, d.ID, uuid.NewString(), finance.RevisionRequest{ExpectedRevision: d.Revision})
	if err != nil {
		t.Fatal("owned document grant", err)
	}
	pipelineDownload(t, f, f.session, objects, grant, key, "application/pdf", d.ID+".pdf")
	return d, a, grant
}

func pipelineDownload(t *testing.T, f financeFixture, actor identity.Session, objects *pipelineObjects, grant finance.DownloadGrant, key, mime, filename string) []byte {
	t.Helper()
	w, err := f.store.DownloadWork(f.ctx, actor, grant.DownloadID)
	if err != nil || w.Grant != grant || grant.ContentPath != "/v1/downloads/"+grant.DownloadID || w.Artifact.ObjectKey != key {
		t.Fatal("owned download work", err)
	}
	content, err := finance.NewDownloadService(f.store, objects.store).Download(f.ctx, actor, grant.DownloadID)
	sum := sha256.Sum256(content.Body)
	if err != nil || !bytes.Equal(content.Body, objects.state(key).body) || content.MIME != mime || content.Filename != filename || int64(len(content.Body)) != w.Artifact.Size || hex.EncodeToString(sum[:]) != w.Artifact.SHA256 {
		t.Fatal("exact downloaded bytes", err)
	}
	return content.Body
}

func pipelineDenyDownloads(t *testing.T, f financeFixture, actor identity.Session, objects *pipelineObjects, grant finance.DownloadGrant, key string) {
	t.Helper()
	service := finance.NewDownloadService(f.store, objects.store)
	objects.mu.Lock()
	objects.tamper = key
	objects.mu.Unlock()
	content, err := service.Download(f.ctx, actor, grant.DownloadID)
	if !errors.Is(err, finance.ErrArtifactConflict) || len(content.Body) != 0 || content.MIME != "" || content.Filename != "" {
		t.Fatal("tampered download released content", err)
	}
	read := false
	objects.mu.Lock()
	objects.tamper = ""
	objects.afterRead[key] = func() error {
		read = true
		_, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", actor.Account.ID)
		return err
	}
	objects.mu.Unlock()
	content, err = service.Download(f.ctx, actor, grant.DownloadID)
	if !read || (!errors.Is(err, identity.ErrSessionStale) && !errors.Is(err, identity.ErrForbidden) && !errors.Is(err, identity.ErrUnauthenticated)) || len(content.Body) != 0 || content.MIME != "" || content.Filename != "" {
		t.Fatal("authority lost after object read released content", read, err)
	}
}

func pipelineDocuments(t *testing.T, runner *documentrender.Runner) {
	f := newFinanceFixture(t)
	actor, order, refund, _ := f.approvedRefund(t, payments.RefundRetain)
	objects := newPipelineObjects(t)
	invoice := f.invoiceDocument(t, order.Order.ID)
	invoice, artifact, grant := pipelineRender(t, f, actor, invoice, documentFixtureContent(order.Order.Quote.TotalPaise), runner, objects, true)
	body := objects.state(artifact.ObjectKey).body
	again, err := objects.store.Put(f.ctx, artifact.ObjectKey, body)
	if err != nil || again.SHA256 != artifact.SHA256 || !bytes.Equal(body, objects.state(artifact.ObjectKey).body) || objects.state(artifact.ObjectKey).puts != 2 {
		t.Fatal("identical conditional replay", err)
	}
	claim := uuid.NewString()
	if _, err = f.store.ClaimRefundDispatch(f.ctx, actor, refund, claim, finance.RevisionRequest{ExpectedRevision: 2}); err != nil {
		t.Fatal(err)
	}
	dispatch, err := f.store.AuthorizeRefundDispatch(f.ctx, actor, refund, claim)
	if err != nil {
		t.Fatal(err)
	}
	detail := payments.RefundDetails{Refund: payments.ProviderRefund{ID: "rfnd_pipeline", PaymentID: dispatch.Request.PaymentID, Status: "processed", Total: dispatch.Request.Total}, Receipt: refund, MerchantContext: dispatch.MerchantContext}
	observation := capturedObservation(order)
	observation.Refunds = []payments.ProviderRefund{detail.Refund}
	observation.ProcessedRefundPaise, observation.Payment.AmountRefundedPaise = detail.Refund.Total.AmountPaise, detail.Refund.Total.AmountPaise
	if err := f.store.ObserveRefunds(f.ctx, order.Order.ID, observation, []payments.RefundDetails{detail}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.SyncDocuments(f.ctx, 100); err != nil {
		t.Fatal(err)
	}
	page, err := f.store.Documents(f.ctx, f.session, order.Order.ID, 10, "")
	if err != nil || len(page.Documents) != 2 {
		t.Fatal("linked credit source", err)
	}
	var credit finance.Document
	for _, d := range page.Documents {
		if d.Kind == "credit_note" {
			credit = d
		}
	}
	credit, _, _ = pipelineRender(t, f, actor, credit, documentFixtureContent(detail.Refund.Total.AmountPaise), runner, objects, false)
	var snapshot finance.DocumentSnapshot
	if json.Unmarshal([]byte(pipelineAllocation(t, f, credit.ID)), &snapshot) != nil || snapshot.OriginalDocument == nil || snapshot.OriginalDocument.DocumentID != invoice.ID || snapshot.OriginalDocument.Number != *invoice.Number || credit.OriginalDocumentID == nil || *credit.OriginalDocumentID != invoice.ID {
		t.Fatal("rendered credit lost original invoice link")
	}
	pipelineDenyDownloads(t, f, f.session, objects, grant, artifact.ObjectKey)
}

func pipelineRefusal(t *testing.T, runner *documentrender.Runner) {
	f := newFinanceFixture(t)
	actor, order := f.actor(t, "super_admin"), f.captured(t)
	d := f.invoiceDocument(t, order.Order.ID)
	content := documentFixtureContent(order.Order.Quote.TotalPaise)
	content.Buyer.Name = "TEST: Aditi अदिति শ্রেয়া"
	content.Lines[0].Description = "क्षेत्र ज्ञान प्रार्थना किंतु বাংলা শ্রদ্ধা যুক্তি ক্ষত্রিয় Café"
	content.Notes = []string{"TEST RTL: العربية עברית 123", "क्‍ष ক্‌ষ"}
	pipelineApprove(t, f, d, content)
	op := uuid.NewString()
	if _, err := f.store.RequestDocumentRender(f.ctx, actor, d.ID, op, finance.RevisionRequest{ExpectedRevision: d.Revision}); err != nil {
		t.Fatal(err)
	}
	before := pipelineAllocation(t, f, d.ID)
	objects := newPipelineObjects(t)
	key := "finance/documents/" + d.ID + ".pdf"
	objects.allow(key)
	r := &pipelineRenderer{Runner: runner}
	if err := finance.NewDocumentService(f.store, r, objects.store, pipelineImage, pipelineManifest).Process(f.ctx, d.ID); err != nil {
		t.Fatal("safe refusal recording", err)
	}
	d, err := f.store.Document(f.ctx, f.session, d.ID)
	var result []byte
	if err != nil || d.Status != "held" || d.OperationStatus != "confirmed" || d.Number == nil || d.SHA256 != nil || d.AllowedActions.Download {
		t.Fatal("refusal state", d, err)
	}
	if err = f.pool.QueryRow(f.ctx, "SELECT result FROM app.document_render_results WHERE document_id=$1 AND request_operation_id=$2", d.ID, op).Scan(&result); err != nil {
		t.Fatal(err)
	}
	var refused finance.DocumentResult
	if json.Unmarshal(result, &refused) != nil || refused.Artifact != nil || refused.ErrorCode != "E_TEXT_FIDELITY" || r.calls != 1 || objects.state(key).puts != 0 || objects.state(key).body != nil {
		t.Fatal("refusal produced bytes or wrong safe code", refused.ErrorCode)
	}
	if err := f.store.ReconcileFinancial(f.ctx); err != nil || pipelineAllocation(t, f, d.ID) != before {
		t.Fatal("refusal recovery changed allocation", err)
	}
	if _, err := f.store.CreateDocumentDownload(f.ctx, f.session, d.ID, uuid.NewString(), finance.RevisionRequest{ExpectedRevision: d.Revision}); !errors.Is(err, checkout.ErrUnavailable) {
		t.Fatal("held document download", err)
	}
}

type pipelineExportRepository struct{ *db.PaymentStore }

func (r pipelineExportRepository) RecordExportResult(ctx context.Context, id string, result finance.ExportResult) error {
	return r.PaymentStore.RecordExportResult(ctx, id, id, result)
}

func pipelineExports(t *testing.T) {
	f := newFinanceFixture(t)
	order := f.order(t)
	f.associate(t, order)
	observation := exportObservation(order)
	observation.Refunds = []payments.ProviderRefund{{ID: "rfnd_pipeline", PaymentID: observation.Payment.ID, Status: "pending", Total: payments.Money{AmountPaise: 5000, Currency: "INR"}, CreatedAt: observation.Payment.CreatedAt}}
	if err := f.store.Observe(f.ctx, order.Order.ID, observation); err != nil {
		t.Fatal(err)
	}
	actor := f.actor(t, "instructor")
	grantor := f
	grantor.session = f.actor(t, "super_admin")
	exportGrant(t, grantor, actor, finance.ExportScope{Kind: "course", ID: order.Order.Quote.CourseID}, nil)
	objects := newPipelineObjects(t)
	for _, dataset := range []string{"payments", "refunds"} {
		t.Run(dataset, func(t *testing.T) {
			w := exportRowsWork(t, f, actor, dataset, finance.ExportScope{Kind: "batch", ID: order.Order.Quote.BatchID})
			key, err := finance.ExportObjectKey(w.ID)
			if err != nil {
				t.Fatal(err)
			}
			objects.allow(key)
			service := finance.NewExportService(pipelineExportRepository{f.store}, objects.store)
			if err := service.Process(f.ctx, w.ID); err != nil {
				t.Fatal("real export pipeline", err)
			}
			state := objects.state(key)
			v, err := f.store.Export(f.ctx, actor, w.ID)
			if err != nil || v.Status != "ready" || v.OperationStatus != "confirmed" || v.RowCount == nil || *v.RowCount != 1 || !v.AllowedActions.Download || state.puts != 1 || state.gets != 1 {
				t.Fatal("confirmed export after ambiguous PUT", v, state.puts, state.gets, err)
			}
			a, err := f.store.ExportArtifact(f.ctx, actor, w.ID)
			sum := sha256.Sum256(state.body)
			if err != nil || a.ObjectKey != key || a.SHA256 != hex.EncodeToString(sum[:]) || a.Size != int64(len(state.body)) || a.RowCount != 1 {
				t.Fatal("first CSV descriptor", a, err)
			}
			if err := service.Process(f.ctx, w.ID); !errors.Is(err, checkout.ErrConflict) || objects.state(key).puts != 1 {
				t.Fatal("confirmed export regenerated", err)
			}
			grant, err := f.store.CreateExportDownload(f.ctx, actor, w.ID, uuid.NewString())
			if err != nil {
				t.Fatal(err)
			}
			body := pipelineDownload(t, f, actor, objects, grant, key, "text/csv", w.ID+".csv")
			records, err := csv.NewReader(bytes.NewReader(body)).ReadAll()
			var id string
			var observed time.Time
			if err != nil || len(records) != 2 {
				t.Fatal("actual CSV records", err)
			}
			if err = f.pool.QueryRow(f.ctx, "SELECT id::text,observed_at FROM app.payment_observations WHERE order_id=$1", order.Order.ID).Scan(&id, &observed); err != nil {
				t.Fatal(err)
			}
			header := "observation_id,observed_at,order_id,course_id,batch_id,provider_order_id,provider_payment_id,status,currency,amount_paise,refunded_paise,captured"
			want := []string{id, observed.UTC().Format(time.RFC3339Nano), order.Order.ID, order.Order.Quote.CourseID, order.Order.Quote.BatchID, "order_local", "pay_local", "captured", "INR", "11800", "0", "true"}
			if dataset == "refunds" {
				header = "observation_id,observed_at,order_id,course_id,batch_id,provider_payment_id,provider_refund_id,status,currency,amount_paise,provider_created_at,refund_list_complete"
				want = []string{id, observed.UTC().Format(time.RFC3339Nano), order.Order.ID, order.Order.Quote.CourseID, order.Order.Quote.BatchID, "pay_local", "rfnd_pipeline", "pending", "INR", "5000", observation.Payment.CreatedAt.UTC().Format(time.RFC3339Nano), "true"}
			}
			if !reflect.DeepEqual(records[0], strings.Split(header, ",")) || !reflect.DeepEqual(records[1], want) {
				t.Fatal("exact CSV header, integers and text", records)
			}
			if dataset == "refunds" {
				pipelineDenyDownloads(t, f, actor, objects, grant, key)
			}
		})
	}
}
