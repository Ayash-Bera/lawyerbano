package certificateruntime

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/api"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type readinessObjects struct {
	mu        sync.Mutex
	data      map[string][]byte
	beforeGet func(context.Context) error
}

func (s *readinessObjects) Get(ctx context.Context, key string, limit int) ([]byte, string, error) {
	s.mu.Lock()
	hook := s.beforeGet
	s.beforeGet = nil
	s.mu.Unlock()
	if hook != nil {
		if err := hook(ctx); err != nil {
			return nil, "", err
		}
	}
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

func (s *readinessObjects) List(_ context.Context, prefix string, limit int) ([]recovery.ObjectInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := []recovery.ObjectInfo{}
	for key, b := range s.data {
		if strings.HasPrefix(key, prefix) {
			result = append(result, recovery.ObjectInfo{Key: key, Bytes: int64(len(b))})
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Key < result[j].Key })
	if len(result) > limit {
		return nil, recovery.ErrHeld
	}
	return result, nil
}

func (s *readinessObjects) Create(_ context.Context, key string, body []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.data[key]; exists {
		return recovery.ErrConflict
	}
	s.data[key] = bytes.Clone(body)
	return nil
}

func (s *readinessObjects) CompareAndSwap(_ context.Context, key, previous string, body []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, exists := s.data[key]
	if exists && recovery.DigestBytes(old) != previous || !exists && previous != "" {
		return recovery.ErrConflict
	}
	s.data[key] = bytes.Clone(body)
	return nil
}

type readinessEmptyJournal struct{ domain int }

func (*readinessEmptyJournal) Record(context.Context, recovery.Evidence) error {
	return recovery.ErrUnavailable
}
func (*readinessEmptyJournal) Verify(_ context.Context, epoch int64, records []recovery.Evidence) error {
	if epoch != 1 || len(records) != 0 {
		return recovery.ErrHeld
	}
	return nil
}
func (*readinessEmptyJournal) ReadInventory(context.Context, int64) ([]recovery.Evidence, error) {
	return []recovery.Evidence{}, nil
}

func TestCertificateRuntimeDisposableHeldDrillActivation(t *testing.T) {
	ownerURL, runtimeURL := os.Getenv("TEST_MIGRATION_DATABASE_URL"), os.Getenv("TEST_DATABASE_URL")
	if ownerURL == "" || runtimeURL == "" {
		t.Skip("disposable database variables are not set")
	}
	ownerConfig, err := pgx.ParseConfig(ownerURL)
	if err != nil || ownerConfig.Host != "127.0.0.1" || ownerConfig.Database != "lawyerbano_test" || ownerConfig.User != "lawyerbano_owner" {
		t.Fatal("requires the disposable database runner")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err = db.Migrate(ctx, ownerURL); err != nil {
		t.Fatal(err)
	}
	ownerPoolConfig, err := pgxpool.ParseConfig(ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	ownerPoolConfig.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	owner, err := pgxpool.NewWithConfig(ctx, ownerPoolConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	if _, err = owner.Exec(ctx, "UPDATE app.recovery_barrier SET held=true"); err != nil {
		t.Fatal(err)
	}
	var journals [4]recovery.EvidenceJournal
	for i := range journals {
		journals[i] = &readinessEmptyJournal{domain: i}
	}
	objects := &readinessObjects{data: map[string][]byte{}}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	binding := recovery.Binding{Environment: "local-certificate-drill", Lineage: uuid.NewString()}
	control, err := recovery.NewControlVerifier(objects, binding, map[string]ed25519.PublicKey{"local-key": pub}, recovery.Head{})
	if err != nil {
		t.Fatal(err)
	}
	operator, err := recovery.NewControlOperator(control, objects, "local-key", key, "local-operator")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	event := recovery.ControlEvent{Version: 2, Binding: binding, Generation: 1, OperationID: uuid.NewString(), Target: "local-source", Mode: recovery.Maintenance, Reason: "local_verification", Scopes: []recovery.Domain{recovery.Security, recovery.Finance, recovery.Live, recovery.Certificate}, StartedAt: now, Deadline: now.Add(recovery.OperationBudget)}
	head, err := operator.Advance(ctx, event, now)
	if err != nil {
		t.Fatal(err)
	}
	codec, err := recovery.NewSnapshotCodec(objects, objects, binding, "local-encryption", bytes.Repeat([]byte{7}, 32), "local-key", pub, key)
	if err != nil {
		t.Fatal(err)
	}
	m := recovery.Manifest{Version: 2, Binding: binding, CheckpointID: uuid.NewString(), OperationID: event.OperationID, SourceCommit: "dd1535016141ac62dad8d4affba1a1d9b6a5b2b3", SourceTree: "a75ec3a46f101c17e7a62ef810a0d0ee5bf4186e", SourceEpoch: 1, Control: head, EncryptionKeyID: "local-encryption", SigningKeyID: "local-key", ClosedScopes: []string{}, Retention: recovery.RetentionBinding{Revision: 1, Digest: recovery.DigestBytes([]byte("local retention"))}}
	m, payload, err := db.CaptureCertificateRecovery(ctx, owner, journals, m)
	if err != nil {
		t.Fatal("capture", err)
	}
	checkpoint, err := codec.PublishSnapshot(ctx, m, payload)
	if err != nil {
		t.Fatal("publish local checkpoint", err)
	}
	owner.Close()
	adminConfig := ownerConfig.Copy()
	adminConfig.User, adminConfig.Password, adminConfig.Database = "postgres", "local-admin-only", "postgres"
	admin, err := pgx.ConnectConfig(ctx, adminConfig)
	if err != nil {
		t.Fatal("connect disposable administrator", err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	targetName := "drill-" + uuid.NewString()
	if _, err = admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{targetName}.Sanitize()+" WITH TEMPLATE lawyerbano_test OWNER lawyerbano_owner"); err != nil {
		t.Fatal("clone disposable held target", err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP DATABASE "+pgx.Identifier{targetName}.Sanitize()+" WITH (FORCE)")
	})
	targetConfig, err := pgxpool.ParseConfig(ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	targetConfig.ConnConfig.Database = targetName
	targetConfig.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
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
		t.Fatal("verify held restore", err)
	}
	owner, err = pgxpool.NewWithConfig(ctx, ownerPoolConfig)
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
	c, d := constructorFixture(t)
	d.Pool, d.ReleaseApproved, d.Recovery, d.Restore = pool, true, adapter, request
	d.Accounts = db.NewIdentityStore(pool, journals[0])
	d.Payments = db.NewPaymentStore(pool, d.Accounts, journals[1], db.PaymentOptions{})
	d.Live = db.NewLiveStore(pool, d.Accounts, d.Payments, journals[2], db.LiveOptions{})
	r, err := New(c, d)
	if err != nil {
		t.Fatal(err)
	}
	cipher, err := identity.NewTokenCipher(d.InboxKey)
	if err != nil {
		t.Fatal(err)
	}
	// Only the remote journal transport is replaced; all proof and SQL paths are real.
	store, err := db.NewCertificateBackend(pool, d.Accounts, d.Payments, d.Live, cipher, journals[3], db.CertificateOptions{Approval: c.Approval, FilesOrigin: c.FilesOrigin, RateKey: d.RateKey})
	if err != nil {
		t.Fatal(err)
	}
	r.store, r.executor.Repository, r.download.Repository = store, store, store
	r.options.Repository, r.options.RateLimiter, r.options.Downloader = store, store, r.download
	ready, err := r.CheckReadiness(ctx)
	if err != nil || ready.Epoch() != 1 || ready.CheckpointID() != checkpoint.ID || r.API() != nil {
		t.Fatal("readiness check must not activate", err)
	}
	if err = r.Activate(ctx); err != nil || r.API() == nil {
		t.Fatal("complete concrete readiness refused", err)
	}
	worker, err := r.Worker(nil)
	queue, ok := worker.Queue.(activatedQueue)
	if err != nil || !ok || queue.runtime.store != store || worker.Handle == nil {
		t.Fatal("activated worker composition", err)
	}
	mounted := api.New(api.Options{Certificates: r.API()})
	files := r.FilesHost(http.NotFoundHandler())
	checkConcurrentDeactivation(t, ctx, r, objects)
	if r.API() != nil {
		t.Fatal("cleanup retained API activation")
	}
	if _, err = worker.Queue.Next(ctx); !errors.Is(err, ErrCoverageUnavailable) {
		t.Fatal("cleanup retained worker activation", err)
	}
	if err = r.Activate(ctx); err != nil {
		t.Fatal("fresh activation after cleanup refused", err)
	}
	r.release = false
	if err = r.Activate(ctx); !errors.Is(err, ErrReleaseUnapproved) {
		t.Fatal("removed release approval retained activation", err)
	}
	if _, err = worker.Queue.Next(ctx); !errors.Is(err, ErrCoverageUnavailable) {
		t.Fatal("previously returned worker retained activation", err)
	}
	for _, operation := range []func() error{
		func() error { return worker.Queue.Archive(ctx, jobs.Message{}) },
		func() error { return worker.Queue.Fail(ctx, jobs.Message{}, "handler_failed", true) },
		func() error { return worker.Handle(ctx, jobs.Message{}) },
	} {
		if err = operation(); !errors.Is(err, ErrCoverageUnavailable) {
			t.Fatal("previously returned worker mutated held work", err)
		}
	}
	for _, fixture := range []struct {
		handler http.Handler
		url     string
	}{
		{mounted, "https://app.example.test/v1/public/certificates/" + strings.Repeat("a", 32)},
		{files, "https://files.example.test/v1/certificate-files/" + strings.Repeat("a", 43)},
	} {
		response := httptest.NewRecorder()
		fixture.handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, fixture.url, nil))
		if response.Code != http.StatusServiceUnavailable {
			t.Fatal("previously mounted route retained activation", response.Code)
		}
	}
	r.release = true
	if err = r.Activate(ctx); err != nil {
		t.Fatal("complete restored approval refused", err)
	}
	var held bool
	if err = target.QueryRow(ctx, "SELECT held FROM app.recovery_barrier WHERE singleton").Scan(&held); err != nil || !held {
		t.Fatal("activation released restore target", err)
	}
	if _, err = owner.Exec(ctx, "UPDATE app.recovery_barrier SET held=true"); err != nil {
		t.Fatal(err)
	}
	if _, err = store.CommandHead(ctx, identity.Session{}, "certificate-finalize"); !errors.Is(err, identity.ErrRecoveryUnavailable) {
		t.Fatal("activation bypassed current recovery authority")
	}
	if err = r.Activate(ctx); !errors.Is(err, ErrCoverageUnavailable) || r.API() != nil {
		t.Fatal("source hold retained activation", err)
	}
	if _, err = owner.Exec(ctx, "UPDATE app.recovery_barrier SET held=false"); err != nil {
		t.Fatal(err)
	}
	event.Generation, event.Previous, event.OperationID = 3, head.Digest, uuid.NewString()
	if _, err = operator.Advance(ctx, event, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err = r.Activate(ctx); !errors.Is(err, ErrCoverageUnavailable) || r.API() != nil {
		t.Fatal("stale signed hold retained activation", err)
	}
}

func checkConcurrentDeactivation(t *testing.T, parent context.Context, r *Runtime, objects *readinessObjects) {
	t.Helper()
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	reached, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	objects.mu.Lock()
	objects.beforeGet = func(ctx context.Context) error {
		close(reached)
		select {
		case <-resume:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	objects.mu.Unlock()
	activated := make(chan error, 1)
	go func() { activated <- r.Activate(ctx) }()
	select {
	case <-reached:
	case <-ctx.Done():
		t.Fatal("activation did not reach retained proof", ctx.Err())
	}
	started, deactivated := make(chan struct{}), make(chan struct{})
	go func() {
		close(started)
		r.Deactivate()
		close(deactivated)
	}()
	<-started
	select {
	case <-deactivated:
		t.Fatal("deactivation returned before activation finished")
	case <-time.After(20 * time.Millisecond):
	}
	release()
	select {
	case err := <-activated:
		if err != nil {
			t.Fatal("concurrent activation proof", err)
		}
	case <-ctx.Done():
		t.Fatal("activation did not finish", ctx.Err())
	}
	select {
	case <-deactivated:
	case <-ctx.Done():
		t.Fatal("deactivation did not finish", ctx.Err())
	}
	if r.API() != nil {
		t.Fatal("late activation escaped deactivation")
	}
}
