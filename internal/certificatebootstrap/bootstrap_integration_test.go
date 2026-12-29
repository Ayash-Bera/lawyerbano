package certificatebootstrap

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/xml"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/certificateruntime"
	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/config"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/documentrender"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type bootstrapObjects struct {
	mu   sync.Mutex
	data map[string][]byte
}

func (s *bootstrapObjects) Get(_ context.Context, key string, limit int) ([]byte, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.data[key]
	if !ok {
		return nil, "", recovery.ErrObjectMissing
	}
	if len(b) > limit {
		return nil, "", recovery.ErrHeld
	}
	return bytes.Clone(b), recovery.DigestBytes(b), nil
}
func (s *bootstrapObjects) List(_ context.Context, prefix string, limit int) ([]recovery.ObjectInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []recovery.ObjectInfo{}
	for key, b := range s.data {
		if strings.HasPrefix(key, prefix) {
			out = append(out, recovery.ObjectInfo{Key: key, Bytes: int64(len(b))})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	if len(out) > limit {
		return nil, recovery.ErrHeld
	}
	return out, nil
}
func (s *bootstrapObjects) Create(_ context.Context, key string, b []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.data[key]; ok {
		return recovery.ErrConflict
	}
	s.data[key] = bytes.Clone(b)
	return nil
}
func (s *bootstrapObjects) CompareAndSwap(_ context.Context, key, previous string, b []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, ok := s.data[key]
	if ok && recovery.DigestBytes(old) != previous || !ok && previous != "" {
		return recovery.ErrConflict
	}
	s.data[key] = bytes.Clone(b)
	return nil
}
func (s *bootstrapObjects) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "read only", 405)
		return
	}
	bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if r.URL.Query().Get("list-type") == "2" {
		type item struct {
			Key  string
			Size int64
		}
		result := struct {
			XMLName     xml.Name `xml:"ListBucketResult"`
			IsTruncated bool
			Contents    []item
		}{}
		if bucket == "recovery-test" {
			rows, _ := s.List(r.Context(), r.URL.Query().Get("prefix"), 10000)
			for _, row := range rows {
				result.Contents = append(result.Contents, item{row.Key, row.Bytes})
			}
		}
		w.Header().Set("Content-Type", "application/xml")
		_ = xml.NewEncoder(w).Encode(result)
		return
	}
	if bucket != "recovery-test" {
		http.Error(w, "not found", 404)
		return
	}
	b, etag, err := s.Get(r.Context(), key, 2<<20)
	if err != nil {
		http.Error(w, "not found", 404)
		return
	}
	w.Header().Set("ETag", `"`+etag+`"`)
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	_, _ = w.Write(b)
}

type loopbackObjectTransport struct {
	target    *url.URL
	transport http.RoundTripper
}

func (t loopbackObjectTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	account := strings.Repeat("a", 32) + ".r2.cloudflarestorage.com"
	bucket := ""
	if r.URL.Host != account {
		var host string
		bucket, host, _ = strings.Cut(r.URL.Host, ".")
		if host != account || (bucket != "recovery-test" && bucket != "receipt-test" && bucket != "certificate-test") {
			return nil, errors.New("unexpected external request")
		}
	}
	if r.URL.Scheme != "https" {
		return nil, errors.New("unexpected external request")
	}
	copy := r.Clone(r.Context())
	u := *r.URL
	copy.URL = &u
	if bucket != "" {
		copy.URL.Path = "/" + bucket + copy.URL.Path
	}
	copy.URL.Scheme, copy.URL.Host, copy.Host = t.target.Scheme, t.target.Host, t.target.Host
	return t.transport.RoundTrip(copy)
}

func TestBootstrapDisposableSignedHeldDrill(t *testing.T) {
	ownerURL, runtimeURL := os.Getenv("TEST_MIGRATION_DATABASE_URL"), os.Getenv("TEST_DATABASE_URL")
	if ownerURL == "" || runtimeURL == "" {
		t.Skip("disposable database variables are not set")
	}
	ownerConfig, err := pgx.ParseConfig(ownerURL)
	if err != nil || ownerConfig.Host != "127.0.0.1" || ownerConfig.Database != "lawyerbano_test" || ownerConfig.User != "lawyerbano_owner" {
		t.Fatal("requires disposable database runner")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err = db.Migrate(ctx, ownerURL); err != nil {
		t.Fatal(err)
	}
	poolConfig, err := pgxpool.ParseConfig(ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	poolConfig.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	owner, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	if _, err = owner.Exec(ctx, "UPDATE app.recovery_barrier SET held=true"); err != nil {
		t.Fatal(err)
	}
	objects := &bootstrapObjects{data: map[string][]byte{}}
	server := httptest.NewServer(objects)
	defer server.Close()
	endpoint, _ := url.Parse(server.URL)
	originalTransport := http.DefaultTransport
	http.DefaultTransport = loopbackObjectTransport{endpoint, originalTransport}
	defer func() { http.DefaultTransport = originalTransport }()
	journalConfig := recovery.R2Config{AccountID: strings.Repeat("a", 32), AccessKeyID: "fixture-journal", SecretAccessKey: "fixture-secret", Bucket: "receipt-test", KeyID: "fixture-key", EncryptionKey: make([]byte, 32)}
	var journals [4]recovery.EvidenceJournal
	for i, constructor := range []func(recovery.R2Config) (*recovery.ObjectJournal, error){recovery.NewR2Journal, recovery.NewFinancialR2Journal, recovery.NewLiveR2Journal, recovery.NewCertificateR2Journal} {
		journals[i], err = constructor(journalConfig)
		if err != nil {
			t.Fatal(err)
		}
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	binding := recovery.Binding{Environment: "bootstrap-test", Lineage: uuid.NewString()}
	control, err := recovery.NewControlVerifier(objects, binding, map[string]ed25519.PublicKey{"fixture-key": pub}, recovery.Head{})
	if err != nil {
		t.Fatal(err)
	}
	operator, err := recovery.NewControlOperator(control, objects, "fixture-key", key, "fixture-operator")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	event := recovery.ControlEvent{Version: 2, Binding: binding, Generation: 1, OperationID: uuid.NewString(), Target: "local-source", Mode: recovery.Maintenance, Reason: "local_verification", Scopes: []recovery.Domain{recovery.Security, recovery.Finance, recovery.Live, recovery.Certificate}, StartedAt: now, Deadline: now.Add(recovery.OperationBudget)}
	head, err := operator.Advance(ctx, event, now)
	if err != nil {
		t.Fatal(err)
	}
	codec, err := recovery.NewSnapshotCodec(objects, objects, binding, "fixture-encryption", bytes.Repeat([]byte{7}, 32), "fixture-key", pub, key)
	if err != nil {
		t.Fatal(err)
	}
	m := recovery.Manifest{Version: 2, Binding: binding, CheckpointID: uuid.NewString(), OperationID: event.OperationID, SourceCommit: "dd1535016141ac62dad8d4affba1a1d9b6a5b2b3", SourceTree: strings.Repeat("a", 40), SourceEpoch: 1, Control: head, EncryptionKeyID: "fixture-encryption", SigningKeyID: "fixture-key", ClosedScopes: []string{}, Retention: recovery.RetentionBinding{Revision: 1, Digest: recovery.DigestBytes([]byte("local retention"))}}
	m, payload, err := db.CaptureCertificateRecovery(ctx, owner, journals, m)
	if err != nil {
		t.Fatal("capture", err)
	}
	checkpoint, err := codec.PublishSnapshot(ctx, m, payload)
	if err != nil {
		t.Fatal(err)
	}
	owner.Close()
	adminConfig := ownerConfig.Copy()
	adminConfig.User, adminConfig.Password, adminConfig.Database = "postgres", "local-admin-only", "postgres"
	admin, err := pgx.ConnectConfig(ctx, adminConfig)
	if err != nil {
		t.Fatal("disposable administrator", err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	targetName := "drill-" + uuid.NewString()
	if _, err = admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{targetName}.Sanitize()+" WITH TEMPLATE lawyerbano_test OWNER lawyerbano_owner"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP DATABASE "+pgx.Identifier{targetName}.Sanitize()+" WITH (FORCE)")
	})
	targetConfig := poolConfig.Copy()
	targetConfig.ConnConfig.Database = targetName
	target, err := pgxpool.NewWithConfig(ctx, targetConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(target.Close)
	event.Generation, event.Previous, event.OperationID = 2, head.Digest, uuid.NewString()
	event.Target, event.CheckpointID, event.CheckpointDigest = targetName, checkpoint.ID, checkpoint.Digest
	head, err = operator.Advance(ctx, event, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	request := recovery.RestoreContract{Version: 1, Binding: binding, OperationID: event.OperationID, Checkpoint: checkpoint, Target: targetName, Hold: head, Phase: "restored_held", SourceEpoch: 1, SchemaDigest: m.SchemaDigest, Ledgers: payload.Ledgers, Quarantine: payload.Quarantine}
	adapter, err := db.NewCertificateRestoreAdapter(target, codec, control, journals)
	if err != nil {
		t.Fatal(err)
	}
	if err = adapter.QuarantineCertificateRestore(ctx, request); err != nil {
		t.Fatal("prepare disposable held target", err)
	}
	owner, err = pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	if _, err = owner.Exec(ctx, "UPDATE app.recovery_barrier SET held=false"); err != nil {
		t.Fatal(err)
	}
	pool, err := db.Open(ctx, runtimeURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(t.TempDir(), "runtime.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	until := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	cert := config.Certificates{Configured: true, ReleaseApproved: true, Journal: journalConfig,
		Storage:     certificates.ObjectConfig{AccountID: journalConfig.AccountID, AccessKeyID: "fixture", SecretAccessKey: "fixture", Bucket: "certificate-test"},
		Renderer:    documentrender.Config{RuntimePath: executable, SocketPath: socket, ImageID: "sha256:" + strings.Repeat("1", 64), ManifestSHA256: strings.Repeat("2", 64), SessionID: "bootstrap-test"},
		FilesOrigin: "https://files.example.test", PublicOrigin: "https://app.example.test"}
	cert.Approval = certificates.Approval{Version: "fixture", Operator: "TEST ONLY Operator", Signatory: "TEST ONLY Signatory", AttendanceBasis: "TEST ONLY participation", CompletionConvention: "approved_calendar_date", RetentionPolicy: "fixture-policy", RecordUntil: until, DocumentUntil: until, PublicUntil: until, ImageID: cert.Renderer.ImageID, ManifestSHA256: cert.Renderer.ManifestSHA256}
	targetURL, _ := url.Parse(runtimeURL)
	targetURL.Path = "/" + targetName
	cert.Recovery = &config.CertificateRecovery{Version: 1, TargetDatabaseURL: targetURL.String(), Storage: config.CertificateRecoveryStorage{AccountID: journalConfig.AccountID, AccessKeyID: "fixture", SecretAccessKey: "fixture", Bucket: "recovery-test"}, Binding: binding, EncryptionKeyID: "fixture-encryption", EncryptionKey: bytes.Repeat([]byte{7}, 32), SigningKeyID: "fixture-key", SigningPublicKey: pub, ControlPublicKeys: map[string]ed25519.PublicKey{"fixture-key": pub}, Restore: request}
	c := config.Config{Environment: "test", DatabaseURL: runtimeURL, Certificates: cert, Identity: config.Identity{Journal: journalConfig}}
	accounts := db.NewIdentityStore(pool, journals[0])
	payments := db.NewPaymentStore(pool, accounts, journals[1], db.PaymentOptions{})
	d := certificateruntime.Dependencies{Pool: pool, Accounts: accounts, Payments: payments, Live: db.NewLiveStore(pool, accounts, payments, journals[2], db.LiveOptions{}), InboxKey: make([]byte, 32), RateKey: make([]byte, 32), AppOrigins: []string{"https://app.example.test"}}
	r, closeRuntime, err := New(ctx, c, d)
	if err != nil || r == nil || r.API() == nil {
		t.Fatal("complete bootstrap refused", err)
	}
	t.Cleanup(closeRuntime)
	worker, err := r.Worker(nil)
	if err != nil {
		t.Fatal(err)
	}
	files := r.FilesHost(http.NotFoundHandler())
	closeRuntime()
	closeRuntime()
	if r.API() != nil {
		t.Fatal("cleanup retained API")
	}
	if _, err = worker.Queue.Next(ctx); err == nil {
		t.Fatal("cleanup retained worker")
	}
	response := httptest.NewRecorder()
	files.ServeHTTP(response, httptest.NewRequest("GET", "https://files.example.test/v1/certificate-files/"+strings.Repeat("a", 43), nil))
	if response.Code != 503 {
		t.Fatal("cleanup retained mounted file route", response.Code)
	}
	var held bool
	if err = target.QueryRow(ctx, "SELECT held FROM app.recovery_barrier WHERE singleton").Scan(&held); err != nil || !held {
		t.Fatal("bootstrap changed target hold", err)
	}
	for _, variant := range []string{"missing", "wrong_target", "tampered_checkpoint", "stale_hold"} {
		t.Run(variant, func(t *testing.T) {
			changed := c
			rc := *c.Certificates.Recovery
			changed.Certificates.Recovery = &rc
			switch variant {
			case "missing":
				changed.Certificates.Recovery = nil
			case "wrong_target":
				rc.TargetDatabaseURL = runtimeURL
			case "tampered_checkpoint":
				rc.Restore.Checkpoint.Digest = strings.Repeat("f", 64)
			case "stale_hold":
				rc.Restore.Hold.Digest = strings.Repeat("f", 64)
			}
			got, cleanup, err := New(ctx, changed, d)
			cleanup()
			if got != nil || !errors.Is(err, ErrHeld) {
				t.Fatal("invalid evidence exposed runtime", err)
			}
		})
	}
}
