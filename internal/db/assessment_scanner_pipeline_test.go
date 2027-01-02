package db_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/api"
	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/Ayash-Bera/lawyerbano/internal/scannerfixture"
	"github.com/google/uuid"
)

type scannerObjects struct {
	attachments.ObjectStore
	mu     sync.Mutex
	bodies map[string][]byte
	refs   map[string]attachments.ObjectRef
	plans  map[string]attachments.FreezePlan
}

func (o *scannerObjects) Begin(_ context.Context, u attachments.Upload) (string, error) {
	return "nonproduction-" + u.ID, nil
}
func (o *scannerObjects) Complete(_ context.Context, u attachments.Upload, parts []attachments.Part) (attachments.ObjectRef, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	ref, ok := o.refs["staging/"+u.ID]
	if !ok || len(parts) != 1 || parts[0].Bytes != ref.Bytes {
		return attachments.ObjectRef{}, attachments.ErrIntegrity
	}
	return ref, nil
}
func (o *scannerObjects) Read(_ context.Context, r attachments.ObjectRef) (io.ReadCloser, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.refs[r.Key] != r {
		return nil, attachments.ErrIntegrity
	}
	return io.NopCloser(bytes.NewReader(bytes.Clone(o.bodies[r.Key]))), nil
}
func (o *scannerObjects) Create(_ context.Context, p attachments.FreezePlan, r io.ReadSeeker) (attachments.ObjectRef, error) {
	body, err := io.ReadAll(r)
	if err != nil {
		return attachments.ObjectRef{}, err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if _, exists := o.refs[p.TargetKey]; exists || fmt.Sprintf("%x", sha256.Sum256(body)) != p.SHA256 {
		return attachments.ObjectRef{}, attachments.ErrIntegrity
	}
	ref := attachments.ObjectRef{Key: p.TargetKey, Version: uuid.NewString(), ETag: uuid.NewString(), Bytes: int64(len(body))}
	o.bodies[p.TargetKey], o.refs[p.TargetKey], o.plans[p.TargetKey] = body, ref, p
	return ref, nil
}
func (o *scannerObjects) Inspect(_ context.Context, key string) (attachments.ObjectRef, attachments.FreezePlan, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	ref, ok := o.refs[key]
	if !ok {
		return ref, attachments.FreezePlan{}, attachments.ErrNotFound
	}
	return ref, o.plans[key], nil
}

type scannerScenario struct {
	SessionPath        string            `json:"session_path"`
	OrderID            string            `json:"order_id"`
	ResourceID         string            `json:"resource_id"`
	ReceiptID          string            `json:"receipt_id"`
	Filename           string            `json:"filename"`
	MediaType          string            `json:"media_type"`
	Bytes              int64             `json:"bytes"`
	SHA256             string            `json:"sha256"`
	State              attachments.State `json:"state"`
	PublicationDenied  bool              `json:"publication_denied"`
	RegistrationDenied bool              `json:"registration_denied"`
	GrantDenied        bool              `json:"grant_denied"`
	Malware            string            `json:"malware"`
	Coverage           string            `json:"coverage"`
	RuntimeGeneration  string            `json:"runtime_generation"`
	session            identity.Session
	body               []byte
}
type scannerPipeline struct {
	assessmentFixture
	service   *attachments.Service
	policy    attachments.ScanPolicy
	scenarios map[string]scannerScenario
}

func newScannerPipeline(t *testing.T) scannerPipeline {
	t.Helper()
	options := attachments.ScannerOptions{Network: "managed", Address: scannerfixture.Manifest(t), ParserPolicyVersion: attachments.ResourceParserVersion, MaxSignatureAge: 72 * time.Hour, Timeout: 20 * time.Second, MaxBytes: 64 << 20}
	options.ConfigVersion = attachments.ManagedPolicyVersion(options)
	scanner, err := attachments.NewManagedScanner(t.Context(), options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := scanner.Close(); err != nil {
			t.Error(err)
		}
	})
	f := seedAssessmentCheckoutFixture(t, newFinanceFixture(t), 120, true)
	policy := attachments.ScanPolicy{ConfigVersion: options.ConfigVersion, ParserPolicyVersion: options.ParserPolicyVersion, MaxSignatureAge: options.MaxSignatureAge, Formats: []string{"text/plain", "application/pdf", "application/zip"}}
	course := db.NewCourseworkStore(f.pool, f.accounts, f.store)
	files := db.NewAttachmentStore(f.pool, course, policy)
	f.api.SetResourceStore(files)
	objects := &scannerObjects{bodies: map[string][]byte{}, refs: map[string]attachments.ObjectRef{}, plans: map[string]attachments.FreezePlan{}}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	service, err := attachments.NewService(files, objects, scanner, attachments.Options{DownloadsEnabled: true, TempDir: dir, FilesOrigin: "https://files.example.test", GrantKey: bytes.Repeat([]byte{51}, 32), GrantTTL: time.Minute, TransferTimeout: 4 * time.Second, UploadTTL: time.Hour, WorkTimeout: 20 * time.Second, MaxConcurrentJobs: 1, MaxReservedBytesPerAccount: 1 << 30, MaxReservedBytesPerBatch: 1 << 30, ScanPolicy: policy})
	if err != nil {
		t.Fatal(err)
	}
	result := scannerPipeline{assessmentFixture: f, service: service, policy: policy, scenarios: map[string]scannerScenario{}}
	queue := db.NewProductQueue(db.NewLiveQueue(db.NewStore(f.pool, bytes.Repeat([]byte{51}, 32)), nil, false, false, false), course, true)
	drain := func() {
		t.Helper()
		for range 10 {
			msg, err := queue.Next(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			if msg == nil {
				return
			}
			if msg.Kind != "attachment_finalize" && msg.Kind != "attachment_scan" {
				continue
			}
			if err = service.HandleWork(f.ctx, *msg); err != nil {
				t.Fatal("normal attachment work", msg.Kind, err)
			}
			if err = queue.Archive(f.ctx, *msg); err != nil {
				t.Fatal("archive attachment work", err)
			}
		}
		t.Fatal("attachment queue exceeded fixture bound")
	}
	pdf := scannerfixture.PDF("")
	marker := "X5O!P%@AP[4\\PZX54(P^)7CC)7}$EICAR-STANDARD-ANTIVIRUS-TEST-FILE!$H+H*"
	for _, asset := range []struct {
		name, filename, format string
		body                   []byte
		want                   attachments.State
	}{
		{"safe_pdf", "nonproduction-notes.pdf", "application/pdf", pdf, attachments.Released},
		{"safe_zip", "nonproduction-pack.zip", "application/zip", scannerfixture.ZIP(t, scannerfixture.Member{Name: "notes.pdf", Data: pdf}, scannerfixture.Member{Name: "notes.txt", Data: []byte("Nonproduction scanner fixture.\n")}), attachments.Released},
		{"blocked_pdf", "nonproduction-detected.pdf", "application/pdf", scannerfixture.PDFContent("%"+marker+"\nBT /F1 12 Tf 30 100 Td (Nonproduction fixture.) Tj ET\n", ""), attachments.Blocked},
		{"held_pdf", "nonproduction-held.pdf", "application/pdf", scannerfixture.PDF("/OpenAction 6 0 R", "<< /S /JavaScript /JS (app.alert) >>"), attachments.InspectionRequired},
	} {
		material, err := course.CreateMaterial(f.ctx, f.staff, f.request.BatchID, uuid.NewString(), coursework.MaterialInput{Title: "NONPRODUCTION scanner " + asset.name})
		if err != nil {
			t.Fatal(err)
		}
		upload, err := service.CreateUpload(f.ctx, f.staff, material.MaterialID, uuid.NewString(), attachments.UploadInput{ExpectedRevision: 1, Filename: asset.filename, Bytes: int64(len(asset.body))})
		if err != nil {
			t.Fatal(err)
		}
		drain()
		upload, err = service.Upload(f.ctx, f.staff, upload.ID)
		if err != nil || upload.State != attachments.Uploading {
			t.Fatal("normal initiation", upload, err)
		}
		_, part, err := files.AuthorizePart(f.ctx, f.staff, upload.ID, uuid.NewString(), attachments.PartInput{ExpectedRevision: upload.Revision, Number: 1})
		if err != nil {
			t.Fatal(err)
		}
		part.ETag = "original-fixture-part"
		ref := attachments.ObjectRef{Key: "staging/" + upload.ID, Version: uuid.NewString(), ETag: part.ETag, Bytes: int64(len(asset.body))}
		objects.mu.Lock()
		objects.refs[ref.Key], objects.bodies[ref.Key] = ref, bytes.Clone(asset.body)
		objects.mu.Unlock()
		_, err = service.CompleteUpload(f.ctx, f.staff, upload.ID, uuid.NewString(), attachments.CompleteInput{ExpectedRevision: upload.Revision, Parts: []attachments.Part{part}})
		if err != nil {
			t.Fatal(err)
		}
		drain()
		upload, err = service.Upload(f.ctx, f.staff, upload.ID)
		if err != nil || upload.State != asset.want || upload.Receipt == nil {
			t.Fatal("actual scan state", asset.name, upload, err)
		}
		receipt := upload.Receipt
		digest := fmt.Sprintf("%x", sha256.Sum256(asset.body))
		if receipt.Object.SHA256 != digest || receipt.Object.Bytes != int64(len(asset.body)) {
			t.Fatal("original byte binding lost")
		}
		var evidence attachments.ScanEvidence
		var raw []byte
		if err = f.pool.QueryRow(f.ctx, "SELECT a.evidence FROM app.attachment_scan_heads h JOIN app.attachment_scan_attempts a ON a.id=h.scan_id WHERE h.receipt_id=$1", receipt.ID).Scan(&raw); err != nil || json.Unmarshal(raw, &evidence) != nil || evidence.RuntimeGeneration == "" || evidence.ConfigVersion != policy.ConfigVersion {
			t.Fatal("real managed evidence missing", err)
		}
		resource := assessments.Resource{ID: uuid.NewString(), Version: 1, Title: "NONPRODUCTION " + asset.name, Kind: "legal_bundle", ReceiptID: receipt.ID, Filename: asset.filename, MediaType: asset.format, Bytes: int64(len(asset.body)), SHA256: digest, Nonproduction: true}
		scenario := scannerScenario{SessionPath: "/__test/scanner/session/" + asset.name, ResourceID: resource.ID, ReceiptID: receipt.ID, Filename: asset.filename, MediaType: asset.format, Bytes: resource.Bytes, SHA256: digest, State: upload.State, Malware: evidence.Malware, Coverage: evidence.Coverage, RuntimeGeneration: evidence.RuntimeGeneration, session: f.session, body: asset.body}
		_, pubErr := course.PublishMaterial(f.ctx, f.staff, material.MaterialID, uuid.NewString(), coursework.PublishInput{ExpectedRevision: 1, ReceiptIDs: []string{receipt.ID}})
		regErr := f.api.RegisterResource(f.ctx, f.staff, uuid.NewString(), resource)
		if asset.want != attachments.Released {
			if !errors.Is(pubErr, coursework.ErrHeld) || regErr == nil {
				t.Fatal("unsafe publication/registration", asset.name, pubErr, regErr)
			}
			paid := result.scenarios["safe_pdf"]
			scenario.OrderID, scenario.session = paid.OrderID, paid.session
			_, grantErr := f.api.GrantResource(f.ctx, paid.session, paid.OrderID, resource.ID, uuid.NewString())
			if grantErr == nil {
				t.Fatal("unsafe resource grant")
			}
			scenario.PublicationDenied, scenario.RegistrationDenied, scenario.GrantDenied = true, true, true
			result.scenarios[asset.name] = scenario
			continue
		}
		if pubErr != nil || regErr != nil {
			t.Fatal("normal publication/registration", pubErr, regErr)
		}
		resources := []assessments.ResourceInclusion{{Resource: resource, AmountPaise: 3334}}
		for _, kind := range []string{"dictionary", "bare_acts"} {
			r := resource
			r.ID = uuid.NewString()
			r.Kind = kind
			if err = f.api.RegisterResource(f.ctx, f.staff, uuid.NewString(), r); err != nil {
				t.Fatal(err)
			}
			resources = append(resources, assessments.ResourceInclusion{Resource: r, AmountPaise: 3333})
		}
		choice := assessments.Choice{ID: uuid.NewString(), Version: 1, Title: "NONPRODUCTION scanned " + asset.name, Kind: "single", Currency: "INR", TotalPaise: 39900, Terms: "Original disposable scanner fixture only.", Nonproduction: true, Items: []assessments.Item{{OfferID: f.offers[0].ID, Title: f.offers[0].Title, AmountPaise: 29900}}, Commercial: &assessments.Commercial{Version: 1, Tier: "resources", Resources: resources}}
		if err = f.api.Draft(f.ctx, f.staff, uuid.NewString(), assessments.Draft{Choice: &choice}); err != nil {
			t.Fatal(err)
		}
		if err = f.api.Publish(f.ctx, f.staff, uuid.NewString(), assessments.Publication{Kind: "choice", ID: choice.ID, Published: true, ApprovalRef: "NONPRODUCTION real scanner path"}); err != nil {
			t.Fatal(err)
		}
		local := f
		local.session = f.actor(t, "student")
		local.choice = choice
		pending, err := f.api.Prepare(f.ctx, local.session, uuid.NewString(), assessments.CreateOrder{ChoiceID: choice.ID, AcceptTerms: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.api.GrantResource(f.ctx, local.session, pending.ID, resource.ID, uuid.NewString()); !errors.Is(err, assessments.ErrAccess) {
			t.Fatal("unpaid real scanned asset grant", err)
		}
		order, observation := local.capture(t, pending)
		capturedAssessmentTime(t, local, order, observation, time.Now().Add(-time.Second))
		scenario.OrderID, scenario.session = order.ID, local.session
		result.scenarios[asset.name] = scenario
		t.Logf("normal upload/freeze/scan/publish/register/order: %s %s bytes=%d sha256=%s generation=%s", asset.name, asset.want, resource.Bytes, digest, evidence.RuntimeGeneration)
	}
	result.scenarios["outsider"] = scannerScenario{SessionPath: "/__test/scanner/session/outsider", session: f.actor(t, "student")}
	return result
}

func TestAssessmentManagedResourcePipeline(t *testing.T) {
	p := newScannerPipeline(t)
	foreign := p.scenarios["outsider"].session
	for _, name := range []string{"safe_pdf", "safe_zip"} {
		s := p.scenarios[name]
		if _, err := p.api.GrantResource(p.ctx, foreign, s.OrderID, s.ResourceID, uuid.NewString()); err == nil {
			t.Fatal("foreign grant")
		}
		key := uuid.NewString()
		grant, err := p.api.GrantResource(p.ctx, s.session, s.OrderID, s.ResourceID, key)
		if err != nil {
			t.Fatal(err)
		}
		again, err := p.api.GrantResource(p.ctx, s.session, s.OrderID, s.ResourceID, key)
		if err != nil || again != grant {
			t.Fatal("grant retry", err)
		}
		download, err := p.service.OpenAuthorizedDownload(p.ctx, func(ctx context.Context) (attachments.DownloadSource, error) {
			return p.api.RedeemResource(ctx, s.session, grant.ID)
		}, func(ctx context.Context, source attachments.DownloadSource) error {
			return p.api.RevalidateResource(ctx, s.session, grant.ID, source)
		})
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(download.Body)
		closeErr := download.Body.Close()
		if err != nil || closeErr != nil || !bytes.Equal(body, s.body) {
			t.Fatal("exact frozen bytes", err, closeErr)
		}
		if _, err = p.api.RedeemResource(p.ctx, s.session, grant.ID); err == nil {
			t.Fatal("single use replay")
		}
		grant, err = p.api.GrantResource(p.ctx, s.session, s.OrderID, s.ResourceID, uuid.NewString())
		if err != nil {
			t.Fatal(err)
		}
		withdrawn := p.policy
		withdrawn.ConfigVersion = "withdrawn-scanner-policy"
		course := db.NewCourseworkStore(p.pool, p.accounts, p.store)
		p.api.SetResourceStore(db.NewAttachmentStore(p.pool, course, withdrawn))
		if _, err = p.api.RedeemResource(p.ctx, s.session, grant.ID); err == nil {
			t.Fatal("policy withdrawn after grant still redeemed")
		}
		p.api.SetResourceStore(db.NewAttachmentStore(p.pool, course, p.policy))
		if err = p.refund(p.ctx, name, "pending"); err != nil {
			t.Fatal(err)
		}
		if _, err = p.api.RedeemResource(p.ctx, s.session, grant.ID); !errors.Is(err, assessments.ErrAccess) {
			t.Fatal("pending refund granted transfer", err)
		}
		if err = p.refund(p.ctx, name, "processed"); err != nil {
			t.Fatal(err)
		}
		if _, err = p.api.GrantResource(p.ctx, s.session, s.OrderID, s.ResourceID, uuid.NewString()); !errors.Is(err, assessments.ErrAccess) {
			t.Fatal("confirmed refund grant", err)
		}
	}
}

func (p scannerPipeline) refund(ctx context.Context, name, state string) error {
	s, ok := p.scenarios[name]
	if !ok || (name != "safe_pdf" && name != "safe_zip") || (state != "pending" && state != "processed") {
		return assessments.ErrValidation
	}
	current, err := p.api.Refund(ctx, s.session, s.OrderID)
	if err != nil {
		return err
	}
	if current.State == "processed" {
		return nil
	}
	if current.ID == "" {
		_, err = p.api.RequestRefund(ctx, s.session, s.OrderID, uuid.NewSHA1(uuid.MustParse(s.OrderID), []byte("nonproduction-refund")).String(), assessments.RefundInput{Reason: "change_of_mind", Details: "Original scanner fixture refund"})
		if err != nil {
			return err
		}
	}
	w, _, err := p.api.ClaimAssessmentRefund(ctx, s.session, s.OrderID)
	if err != nil {
		return err
	}
	return p.api.RecordAssessmentRefund(ctx, s.session, s.OrderID, payments.RefundDetails{Receipt: w.Request.Receipt, MerchantContext: w.Payment.Merchant, Refund: payments.ProviderRefund{ID: "nonproduction-refund-" + w.Request.Receipt, PaymentID: w.Request.PaymentID, Total: w.Request.Total, Status: state, Binding: w.Payment.Binding}})
}

func scannerPreviewHandler(t *testing.T, p scannerPipeline, origin, address string, stop chan struct{}) http.Handler {
	t.Helper()
	auth := certificateBrowserAuth{productBrowserAuth: productBrowserAuth{accounts: p.accounts, tokens: map[string]identity.Digest{}}, states: map[identity.Key]identity.SecurityState{}}
	tokens := map[string]string{}
	for name, s := range p.scenarios {
		token := uuid.NewString()
		tokens[name] = token
		auth.tokens[token] = s.session.AccessHash
		auth.states[s.session.Key] = identity.SecurityState{Exists: true}
	}
	account := &api.IdentityOptions{Service: auth, Accounts: p.accounts, FrontendOrigin: origin}
	account.SetReady(true)
	router := api.New(api.Options{Identity: account, Origins: []string{origin}, Ready: p.pool.Ping, Assessments: &api.AssessmentOptions{Repository: p.api, RateLimiter: db.NewStore(p.pool, bytes.Repeat([]byte{51}, 32)), Resources: p.api, ResourceFiles: p.service, Refunds: p.api}})
	var stopped sync.Once
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != address {
			http.Error(w, "Loopback fixture host required", 403)
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/__test/") {
			router.ServeHTTP(w, r)
			return
		}
		if r.URL.RawQuery != "" || (r.Header.Get("Origin") != "" && r.Header.Get("Origin") != origin) || (r.Method == "POST" && r.Header.Get("Origin") != origin) {
			http.Error(w, "Invalid local control", 403)
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		switch {
		case r.Method == "GET" && r.URL.Path == "/__test/scanner/fixture":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"nonproduction": true, "policy_version": p.policy.ConfigVersion, "lifecycle": "upload/freeze/scan/publish/register/order", "scenarios": p.scenarios})
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/__test/scanner/session/"):
			name := strings.TrimPrefix(r.URL.Path, "/__test/scanner/session/")
			s, ok := p.scenarios[name]
			if !ok {
				http.NotFound(w, r)
				return
			}
			cookie, err := account.Cookies.Session(tokens[name], s.session, time.Now())
			if err != nil {
				http.Error(w, "Session unavailable", 503)
				return
			}
			http.SetCookie(w, cookie)
			http.Redirect(w, r, origin+"/account", 303)
		case r.Method == "POST" && r.URL.Path == "/__test/stop":
			stopped.Do(func() { close(stop) })
			w.WriteHeader(204)
		case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/__test/scanner/refund/"):
			parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/__test/scanner/refund/"), "/")
			if len(parts) != 2 {
				http.NotFound(w, r)
				return
			}
			if err := p.refund(r.Context(), parts[0], parts[1]); err != nil {
				http.Error(w, "Refund fixture rejected", 409)
				return
			}
			w.WriteHeader(204)
		default:
			http.NotFound(w, r)
		}
	})
}

func TestAssessmentManagedScannerPreview(t *testing.T) {
	address := os.Getenv("TEST_SCANNER_PREVIEW_ADDR")
	if address == "" {
		t.Skip("explicit disposable preview not requested")
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil || host != "127.0.0.1" {
		t.Fatal("loopback preview address required")
	}
	origin := os.Getenv("TEST_ASSESSMENT_PREVIEW_ORIGIN")
	if !strings.HasPrefix(origin, "http://127.0.0.1:") && !strings.HasPrefix(origin, "http://localhost:") {
		t.Fatal("loopback frontend required")
	}
	p := newScannerPipeline(t)
	stop := make(chan struct{})
	handler := scannerPreviewHandler(t, p, origin, address, stop)
	listener, err := net.Listen("tcp", ":"+port)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 25 * time.Second, IdleTimeout: 60 * time.Second}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
	})
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Log("NONPRODUCTION managed scanner preview ready", address)
	select {
	case err = <-done:
	case <-stop:
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if e := server.Shutdown(ctx); e != nil {
			t.Fatal(e)
		}
		err = <-done
	}
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		t.Fatal(err)
	}
}

func TestAssessmentManagedScannerRoutes(t *testing.T) {
	p := newScannerPipeline(t)
	const origin, address = "http://127.0.0.1:3000", "127.0.0.1:19193"
	h := scannerPreviewHandler(t, p, origin, address, make(chan struct{}))
	var cookie *http.Cookie
	request := func(method, path, key string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://"+address+path, strings.NewReader("{}"))
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-Token", "local")
		r.Header.Set("Idempotency-Key", key)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(&downloadWaitResponse{ResponseRecorder: w}, r)
		return w
	}
	for _, name := range []string{"blocked_pdf", "held_pdf"} {
		s := p.scenarios[name]
		w := request("GET", s.SessionPath, "")
		if w.Code != 303 {
			t.Fatal("negative session", w.Code)
		}
		cookie = w.Result().Cookies()[0]
		w = request("POST", "/v1/assessment-orders/"+s.OrderID+"/resources/"+s.ResourceID+"/download-grants", uuid.NewString())
		if w.Code != 404 || !s.PublicationDenied || !s.RegistrationDenied || !s.GrantDenied {
			t.Fatal("unsafe resource route", name, w.Code, w.Body.String())
		}
		if name == "blocked_pdf" && s.Malware != "infected" || name == "held_pdf" && s.Coverage == "complete" {
			t.Fatal("unsafe result classification", name, s.Malware, s.Coverage)
		}
	}
	for _, name := range []string{"safe_pdf", "safe_zip"} {
		s := p.scenarios[name]
		w := request("GET", s.SessionPath, "")
		if w.Code != 303 {
			t.Fatal("session", w.Code)
		}
		cookie = w.Result().Cookies()[0]
		w = request("POST", "/v1/assessment-orders/"+s.OrderID+"/resources/"+s.ResourceID+"/download-grants", uuid.NewString())
		var response struct {
			Data struct{ Download assessments.ResourceGrant }
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil {
			t.Fatal("real route grant", w.Code, w.Body.String())
		}
		w = request("GET", response.Data.Download.DownloadPath, "")
		if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), s.body) || w.Header().Get("Content-Type") != "application/octet-stream" || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") || !strings.Contains(w.Header().Get("Content-Disposition"), s.Filename) {
			t.Fatal("private exact byte route", w.Code, w.Header())
		}
		w = request("POST", "/v1/assessment-orders/"+s.OrderID+"/resources/"+s.ResourceID+"/download-grants", uuid.NewString())
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil {
			t.Fatal("grant before refund", w.Code)
		}
		for _, state := range []string{"pending", "processed"} {
			if w = request("POST", "/__test/scanner/refund/"+name+"/"+state, ""); w.Code != 204 {
				t.Fatal("refund control", state, w.Code, w.Body.String())
			}
			w = request("GET", "/v1/assessment-orders/"+s.OrderID+"/refund", "")
			var refund struct {
				Data struct{ Refund assessments.Refund }
			}
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &refund) != nil || refund.Data.Refund.State != state {
				t.Fatal("current refund read", state, w.Code, w.Body.String())
			}
			w = request("GET", response.Data.Download.DownloadPath, "")
			if w.Code != 403 || !strings.Contains(w.Body.String(), "assessment_access_denied") || w.Header().Get("Content-Type") == "application/octet-stream" {
				t.Fatal("refund denial response", state, w.Code, w.Body.String())
			}
		}
	}
}
