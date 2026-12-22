package db

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type certificateRestoreObjects struct{ data map[string][]byte }

func (o *certificateRestoreObjects) Get(ctx context.Context, key string, max int) ([]byte, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	b, ok := o.data[key]
	if !ok {
		return nil, "", recovery.ErrObjectMissing
	}
	if len(b) > max {
		return nil, "", recovery.ErrHeld
	}
	return bytes.Clone(b), recovery.DigestBytes(b), nil
}
func (o *certificateRestoreObjects) List(ctx context.Context, prefix string, max int) ([]recovery.ObjectInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := []recovery.ObjectInfo{}
	for k, v := range o.data {
		if strings.HasPrefix(k, prefix) {
			out = append(out, recovery.ObjectInfo{Key: k, Bytes: int64(len(v))})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	if len(out) > max {
		return nil, recovery.ErrHeld
	}
	return out, nil
}
func (o *certificateRestoreObjects) Create(ctx context.Context, key string, b []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if old, ok := o.data[key]; ok {
		if !bytes.Equal(old, b) {
			return recovery.ErrConflict
		}
		return nil
	}
	o.data[key] = bytes.Clone(b)
	return nil
}
func (o *certificateRestoreObjects) CompareAndSwap(ctx context.Context, key, etag string, b []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	old, ok := o.data[key]
	if ok && recovery.DigestBytes(old) != etag || !ok && etag != "" {
		return recovery.ErrConflict
	}
	o.data[key] = bytes.Clone(b)
	return nil
}

func certificateRestoreJournals(t *testing.T, journals [4]*liveTestJournal) ([4]*certificateReadJournal, [4]recovery.EvidenceJournal) {
	t.Helper()
	var concrete [4]*certificateReadJournal
	var out [4]recovery.EvidenceJournal
	for i, j := range journals {
		port := &certificateReadJournal{records: []recovery.Evidence{}}
		if j != nil {
			for key, body := range j.records {
				if len(key) < 37 {
					t.Fatal("invalid recorded fixture evidence")
				}
				id, stage := key[:36], key[36:]
				var header struct {
					Kind string `json:"kind"`
				}
				if json.Unmarshal([]byte(j.records[id+"intent"]), &header) != nil || header.Kind == "" {
					t.Fatal("missing independently recorded intent")
				}
				if i == 3 {
					header.Kind = "certificate_" + header.Kind
				}
				port.records = append(port.records, recovery.Evidence{OperationID: id, Kind: header.Kind, Stage: stage, Body: []byte(body)})
			}
		}
		sort.Slice(port.records, func(i, j int) bool {
			return port.records[i].OperationID+port.records[i].Stage < port.records[j].OperationID+port.records[j].Stage
		})
		concrete[i], out[i] = port, port
	}
	return concrete, out
}

func certificateRestoreClone(t *testing.T, ctx context.Context) (*pgxpool.Pool, string) {
	t.Helper()
	source, err := url.Parse(os.Getenv("TEST_MIGRATION_DATABASE_URL"))
	if err != nil || source.Hostname() != "127.0.0.1" || source.Path != "/lawyerbano_test" || source.User.Username() != "lawyerbano_owner" {
		t.Fatal("requires isolated disposable database")
	}
	admin := *source
	admin.User = url.UserPassword("postgres", "local-admin-only")
	admin.Path = "/postgres"
	conn, err := pgx.Connect(ctx, admin.String())
	if err != nil {
		t.Fatal(err)
	}
	name := "drill-" + uuid.NewString()
	if _, err = conn.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()+" OWNER lawyerbano_owner"); err != nil {
		conn.Close(ctx)
		t.Fatal(err)
	}
	t.Cleanup(func() {
		clean, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := conn.Exec(clean, "DROP DATABASE "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
		conn.Close(clean)
	})
	dumpSource := admin
	dumpSource.Path = source.Path
	dump := exec.CommandContext(ctx, "pg_dump", "--format=custom", "--dbname", dumpSource.String())
	var diagnostics bytes.Buffer
	dump.Stderr = &diagnostics
	body, err := dump.Output()
	if err != nil {
		t.Fatalf("disposable dump: %v: %s", err, diagnostics.String())
	}
	target := admin
	target.Path = "/" + name
	restore := exec.CommandContext(ctx, "pg_restore", "--exit-on-error", "--dbname", target.String())
	restore.Stdin = bytes.NewReader(body)
	diagnostics.Reset()
	restore.Stderr = &diagnostics
	if err = restore.Run(); err != nil {
		t.Fatalf("disposable restore: %v: %s", err, diagnostics.String())
	}
	owner := *source
	owner.Path = "/" + name
	pool, err := certificateRestoreOwnerPool(ctx, owner.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool, name
}

func certificateRestoreDrill(t *testing.T, ctx context.Context, source *pgxpool.Pool, journals [4]recovery.EvidenceJournal, assets CertificateRecoveryAssets) (*CertificateRestoreAdapter, recovery.RestoreContract, *certificateRestoreObjects, *recovery.ControlOperator) {
	t.Helper()
	objects := &certificateRestoreObjects{data: map[string][]byte{}}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	binding := recovery.Binding{Environment: "disposable", Lineage: uuid.NewString()}
	codec, err := recovery.NewSnapshotCodec(objects, objects, binding, "local-encryption", bytes.Repeat([]byte{17}, 32), "local-signing", pub, key)
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := recovery.NewControlVerifier(objects, binding, map[string]ed25519.PublicKey{"local-signing": pub}, recovery.Head{})
	if err != nil {
		t.Fatal(err)
	}
	operator, err := recovery.NewControlOperator(verifier, objects, "local-signing", key, "test-operator")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	captureEvent := recovery.ControlEvent{Version: 2, Binding: binding, Generation: 1, OperationID: uuid.NewString(), Target: "capture-source", Mode: recovery.Maintenance, Reason: "local-capture", Scopes: []recovery.Domain{recovery.Security, recovery.Finance, recovery.Live, recovery.Certificate}, StartedAt: now.Add(-time.Second), Deadline: now.Add(-time.Second).Add(recovery.OperationBudget)}
	captureHead, err := operator.Advance(ctx, captureEvent, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	m := recovery.Manifest{Version: 2, Binding: binding, CheckpointID: uuid.NewString(), OperationID: captureEvent.OperationID, SourceCommit: strings.Repeat("a", 40), SourceTree: strings.Repeat("b", 40), SourceEpoch: 1, Control: captureHead, EncryptionKeyID: "local-encryption", SigningKeyID: "local-signing", ClosedScopes: []string{"coursework", "discussions", "provider_activation"}, Retention: recovery.RetentionBinding{Revision: 1}}
	m, p, err := CaptureCertificateRecovery(ctx, source, journals, m, assets.AttendanceCipher)
	if err != nil {
		t.Fatal("capture", err)
	}
	ref, err := codec.PublishSnapshot(ctx, m, p)
	if err != nil {
		t.Fatal("publish checkpoint", err)
	}
	target, name := certificateRestoreClone(t, ctx)
	now = time.Now().UTC().Truncate(time.Microsecond)
	event := recovery.ControlEvent{Version: 2, Binding: binding, Generation: 2, Previous: captureHead.Digest, OperationID: uuid.NewString(), Target: name, Mode: recovery.Maintenance, CheckpointID: ref.ID, CheckpointDigest: ref.Digest, Reason: "local-drill", Scopes: []recovery.Domain{recovery.Security, recovery.Finance, recovery.Live, recovery.Certificate}, StartedAt: now.Add(-time.Second), Deadline: now.Add(-time.Second).Add(recovery.OperationBudget)}
	head, err := operator.Advance(ctx, event, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	r := recovery.RestoreContract{Version: 1, Binding: binding, OperationID: event.OperationID, Checkpoint: ref, Target: name, Hold: head, Phase: "restored_held", SourceEpoch: 1, SchemaDigest: m.SchemaDigest, Ledgers: p.Ledgers, Quarantine: p.Quarantine}
	a, err := NewCertificateRestoreAdapter(target, codec, verifier, journals, assets)
	if err != nil {
		t.Fatal(err)
	}
	return a, r, objects, operator
}

func CertificateRecoveryHeldRestoreTest(t *testing.T, ctx context.Context, s *CertificateStore, actor identity.Session, task string, artifactObjects certificates.ObjectStore) {
	t.Helper()
	owner, err := certificateRestoreOwnerPool(ctx, os.Getenv("TEST_MIGRATION_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	certificateRecoveryReferenceRefusals(t, ctx, s)
	var originalName string
	if err = owner.QueryRow(ctx, "SELECT name FROM app.accounts WHERE id=$1", actor.Account.ID).Scan(&originalName); err != nil {
		t.Fatal(err)
	}
	if _, err = owner.Exec(ctx, "UPDATE app.recovery_barrier SET held=true"); err != nil {
		t.Fatal(err)
	}
	ports, journals := certificateRestoreRecordedJournals(t, ctx, s)
	a, request, objects, operator := certificateRestoreDrill(t, ctx, owner, journals, CertificateRecoveryAssets{Objects: artifactObjects, AttendanceCipher: s.attendance.(*AttendanceStore).cipher})
	if err = recovery.CheckRestoreContract(ctx, a.control, a, a, request); err == nil {
		t.Fatal("restored pending task accepted before quarantine")
	}
	if err = a.QuarantineCertificateRestore(ctx, request); err != nil {
		t.Fatal("held quarantine", err)
	}
	if err = a.QuarantineCertificateRestore(ctx, request); err != nil {
		t.Fatal("quarantine replay", err)
	}
	if _, err = owner.Exec(ctx, "UPDATE app.recovery_barrier SET held=false"); err != nil {
		t.Fatal(err)
	}
	ready, err := CheckCertificateRecoveryReady(ctx, s.pool, a, request)
	if err != nil || ready.ValidateFor(s.pool) != nil || ready.Epoch() != 1 || ready.CheckpointID() != request.Checkpoint.ID {
		t.Fatal("ready", err)
	}
	if err = ready.ValidateFor(a.target); err == nil {
		t.Fatal("foreign pool consumed readiness")
	}
	var held bool
	var state string
	if err = a.target.QueryRow(ctx, "SELECT held,(SELECT state FROM app.certificate_tasks WHERE id=$1) FROM app.recovery_barrier WHERE singleton", task).Scan(&held, &state); err != nil || !held || state != "exhausted" && state != "complete" {
		t.Fatal("restore escaped hold", held, state, err)
	}
	noObjects, err := NewCertificateRestoreAdapter(a.target, a.codec, a.control, a.journals, CertificateRecoveryAssets{AttendanceCipher: a.attendanceCipher})
	if err != nil {
		t.Fatal(err)
	}
	if err = recovery.CheckRestoreContract(ctx, a.control, noObjects, noObjects, request); err == nil {
		t.Fatal("retained PDF omitted")
	}

	originalCipher := a.attendanceCipher
	wrongCipher, err := identity.NewTokenCipher(bytes.Repeat([]byte{92}, 32))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		cipher identity.TokenCipher
	}{{"missing_attendance_key", nil}, {"wrong_attendance_key", wrongCipher}} {
		t.Run(tc.name, func(t *testing.T) {
			a.attendanceCipher = tc.cipher
			if _, err := CheckCertificateRecoveryReady(ctx, s.pool, a, request); err == nil {
				t.Fatal("retained encrypted report accepted")
			}
		})
	}
	a.attendanceCipher = originalCipher
	for _, mode := range []string{"missing", "truncated", "changed", "unreadable"} {
		a.objects = certificateRecoveryFaultObjects{artifactObjects, mode}
		if _, err = CheckCertificateRecoveryReady(ctx, s.pool, a, request); err == nil {
			t.Fatal("retained artifact accepted", mode)
		}
	}
	a.objects = artifactObjects
	var grants int
	if err = a.target.QueryRow(ctx, "SELECT count(*) FROM app.certificate_grants WHERE consumed_at IS NULL").Scan(&grants); err != nil || grants != 0 {
		t.Fatal("restored grants usable", grants, err)
	}

	calls := 0
	a.objects = certificateRecoveryHookObjects{artifactObjects, func() {
		calls++
		if calls == 4 {
			if _, err := owner.Exec(ctx, "UPDATE app.accounts SET name='Late source mutation' WHERE id=$1", actor.Account.ID); err != nil {
				t.Fatal(err)
			}
		}
	}}
	if _, err = CheckCertificateRecoveryReady(ctx, s.pool, a, request); err == nil || calls != 4 {
		t.Fatal("source mutated during final target verification accepted", calls, err)
	}
	if _, err = owner.Exec(ctx, "UPDATE app.accounts SET name=$2 WHERE id=$1", actor.Account.ID, originalName); err != nil {
		t.Fatal(err)
	}
	a.objects = artifactObjects
	for _, mode := range []string{"missing", "extra", "changed"} {
		original := cloneCommandEvidence(ports[3].records)
		switch mode {
		case "missing":
			ports[3].records = ports[3].records[1:]
		case "extra":
			extra := ports[3].records[0]
			extra.OperationID = uuid.NewString()
			ports[3].records = append(ports[3].records, extra)
		case "changed":
			ports[3].records[0].Body = append(bytes.Clone(ports[3].records[0].Body), ' ')
		}
		if _, err = CheckCertificateRecoveryReady(ctx, s.pool, a, request); err == nil {
			t.Fatal("accepted journal", mode)
		}
		ports[3].records = original
	}
	var readerDefinition string
	if err = a.target.QueryRow(ctx, "SELECT pg_get_functiondef('app.read_job()'::regprocedure)").Scan(&readerDefinition); err != nil {
		t.Fatal(err)
	}
	changedReader := strings.Replace(readerDefinition, "q.vt<=clock_timestamp()", "q.vt<=clock_timestamp() AND true", 1)
	if changedReader == readerDefinition {
		t.Fatal("queue reader fixture definition")
	}
	if _, err = a.target.Exec(ctx, changedReader); err != nil {
		t.Fatal(err)
	}
	if _, err = CheckCertificateRecoveryReady(ctx, s.pool, a, request); err == nil {
		t.Fatal("changed restored generic queue reader accepted")
	}
	if _, err = a.target.Exec(ctx, readerDefinition); err != nil {
		t.Fatal(err)
	}
	bad := request
	bad.Target = "drill-" + uuid.NewString()
	if _, err = CheckCertificateRecoveryReady(ctx, s.pool, a, bad); err == nil {
		t.Fatal("wrong target accepted")
	}
	if _, err = a.target.Exec(ctx, "CREATE INDEX certificate_restore_test_index ON app.certificate_operations(actor_id)"); err != nil {
		t.Fatal(err)
	}
	if _, err = CheckCertificateRecoveryReady(ctx, s.pool, a, request); err == nil {
		t.Fatal("changed registered schema accepted")
	}
	if _, err = a.target.Exec(ctx, "DROP INDEX app.certificate_restore_test_index"); err != nil {
		t.Fatal(err)
	}
	if _, err = owner.Exec(ctx, "UPDATE app.accounts SET name='Changed source' WHERE id=$1", actor.Account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = CheckCertificateRecoveryReady(ctx, s.pool, a, request); err == nil {
		t.Fatal("same epoch and schema different source accepted")
	}
	if _, err = owner.Exec(ctx, "UPDATE app.accounts SET name=$2 WHERE id=$1", actor.Account.ID, originalName); err != nil {
		t.Fatal(err)
	}
	if _, err = CheckCertificateRecoveryReady(ctx, s.pool, a, request); err != nil {
		t.Fatal("source restored", err)
	}
	key := "snapshots/" + request.Checkpoint.ID + "/chunks/0000.json"
	original := bytes.Clone(objects.data[key])
	objects.data[key][len(objects.data[key])-1] ^= 1
	if _, err = CheckCertificateRecoveryReady(ctx, s.pool, a, request); err == nil {
		t.Fatal("tampered authenticated chunk accepted")
	}
	objects.data[key] = original
	current, err := a.control.Current(ctx)
	if err != nil {
		t.Fatal(err)
	}
	event := current.Event
	event.Generation++
	event.Previous = current.Head.Digest
	event.Mode = recovery.CheckpointActive
	if _, err = operator.Advance(ctx, event, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err = CheckCertificateRecoveryReady(ctx, s.pool, a, request); !errors.Is(err, recovery.ErrHeld) {
		t.Fatal("stale hold accepted", err)
	}
	if ctx.Err() != nil || !time.Now().Before(event.Deadline) {
		t.Fatal("negative checks exceeded verification window", ctx.Err())
	}

}

func certificateRestoreOwnerPool(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	return pgxpool.NewWithConfig(ctx, config)
}

func CertificateRecoveryCountedRestoreTest(t *testing.T, ctx context.Context, s *CertificateStore, actor identity.Session, command certificates.CommandRequest) {
	t.Helper()
	if _, err := s.ChangeCommand(ctx, actor, command); err != nil {
		t.Fatal("typed root", err)
	}
	owner, err := certificateRestoreOwnerPool(ctx, os.Getenv("TEST_MIGRATION_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	message, err := s.Next(ctx)
	if err != nil || message == nil {
		t.Fatal("next", err)
	}
	if _, err = s.ClaimWork(ctx, *message); err != nil {
		t.Fatal(err)
	}
	if err = s.EvaluateTask(ctx, *message); err != nil {
		t.Fatal("counted descendant", err)
	}
	if err = s.Archive(ctx, *message); err != nil {
		t.Fatal(err)
	}

	leased, err := s.Next(ctx)
	if err != nil || leased == nil {
		t.Fatal("pending enrollment", err)
	}
	if _, err = s.ClaimWork(ctx, *leased); err != nil {
		t.Fatal("active retained lease", err)
	}
	var original []byte
	if err = owner.QueryRow(ctx, "SELECT intent FROM app.certificate_operations WHERE id=$1", command.Change.Key).Scan(&original); err != nil {
		t.Fatal(err)
	}
	if _, err = owner.Exec(ctx, "UPDATE app.recovery_barrier SET held=true"); err != nil {
		t.Fatal(err)
	}
	_, journals := certificateRestoreRecordedJournals(t, ctx, s)
	a, request, _, _ := certificateRestoreDrill(t, ctx, owner, journals, CertificateRecoveryAssets{AttendanceCipher: s.attendance.(*AttendanceStore).cipher})
	if request.Ledgers[3].Operations != 2 || request.Ledgers[3].ReservedOperations != 5 || request.Ledgers[3].ReservedReceipts != 10 {
		t.Fatal("counted reservation omitted", request.Ledgers[3])
	}
	if err = a.QuarantineCertificateRestore(ctx, request); err != nil {
		t.Fatal(err)
	}

	var leaseState string
	var leaseUntil *time.Time
	if err = a.target.QueryRow(ctx, "SELECT state,lease_until FROM app.certificate_tasks WHERE id=$1", leased.OperationKey).Scan(&leaseState, &leaseUntil); err != nil || leaseState != "exhausted" || leaseUntil == nil {
		t.Fatal("active lease not quarantined", leaseState, err)
	}
	matched := false
	for _, q := range request.Quarantine {
		if q.Source == "certificate_tasks" && q.Classification == "restored_lease" {
			matched = true
		}
	}
	if !matched {
		t.Fatal("restored lease inventory missing")
	}
	var restored []byte
	var reserved, receipts, charges int
	var state string
	if err = a.target.QueryRow(ctx, "SELECT intent FROM app.certificate_operations WHERE id=$1", command.Change.Key).Scan(&restored); err != nil || !bytes.Equal(restored, original) {
		t.Fatal("graph identity changed", err)
	}
	if err = a.target.QueryRow(ctx, "SELECT reserved_operations,reserved_receipts,(SELECT count(*) FROM app.certificate_capacity_charges),state FROM app.certificate_capacity_reservations WHERE root_operation_id=$1", command.Change.Key).Scan(&reserved, &receipts, &charges, &state); err != nil || reserved != 5 || receipts != 10 || charges != 2 || state != "open" {
		t.Fatal("restored counted inventory", reserved, receipts, charges, state, err)
	}
	if _, err = owner.Exec(ctx, "UPDATE app.recovery_barrier SET held=false"); err != nil {
		t.Fatal(err)
	}
	if _, err = CheckCertificateRecoveryReady(ctx, s.pool, a, request); err != nil {
		t.Fatal("counted recovery readiness", err)
	}
	if _, err = a.target.Exec(ctx, "UPDATE app.certificate_capacity_charges SET receipt_slots=1"); err == nil {
		t.Fatal("restore weakened charge protection")
	}
}

func certificateRestoreRecordedJournals(t *testing.T, ctx context.Context, s *CertificateStore) ([4]*certificateReadJournal, [4]recovery.EvidenceJournal) {
	t.Helper()
	source := [4]recovery.EvidenceJournal{s.accounts.journal, s.payments.journal, s.attendance.(*AttendanceStore).access.journal, s.journal}
	var ports [4]*certificateReadJournal
	var journals [4]recovery.EvidenceJournal
	for i, j := range source {
		inventory, ok := j.(recovery.JournalInventory)
		if !ok {
			t.Fatal("fixture journal has no recorded inventory")
		}
		records, err := inventory.ReadInventory(ctx, 1)
		if err != nil || j.Verify(ctx, 1, records) != nil {
			t.Fatal("independent fixture evidence", err)
		}
		ports[i] = &certificateReadJournal{records: cloneCommandEvidence(records)}
		journals[i] = ports[i]
	}
	return ports, journals
}
func TestDisposableCertificateRecoveryMissingAttendance(t *testing.T) {
	f, s, change, _ := newCertificateFinalizationFixture(t)
	if _, err := s.Change(f.ctx, f.session, change); err != nil {
		t.Fatal(err)
	}
	tx, err := f.store.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	h, err := certificateHistoryAt(f.ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = certificateRestoreProjectionProofAt(f.ctx, tx, h, nil); err == nil {
		t.Fatal("unresolved attendance references accepted")
	}
}

type certificateRecoveryFaultObjects struct {
	certificates.ObjectStore
	mode string
}

func (o certificateRecoveryFaultObjects) Get(ctx context.Context, a certificates.Artifact) ([]byte, error) {
	if o.mode == "missing" {
		return nil, certificates.ErrNotFound
	}
	if o.mode == "unreadable" {
		return nil, certificates.ErrUnavailable
	}
	body, err := o.ObjectStore.Get(ctx, a)
	if err != nil {
		return nil, err
	}
	if o.mode == "truncated" {
		return body[:len(body)-1], nil
	}
	body = bytes.Clone(body)
	body[0] ^= 1
	return body, nil
}

type certificateRecoveryHookObjects struct {
	certificates.ObjectStore
	hook func()
}

func (o certificateRecoveryHookObjects) Get(ctx context.Context, a certificates.Artifact) ([]byte, error) {
	body, err := o.ObjectStore.Get(ctx, a)
	o.hook()
	return body, err
}

func TestCertificateRecoveryQuarantineTransitions(t *testing.T) {
	task := recovery.TableImage{Schema: recovery.TableSchema{Name: "certificate_tasks", Columns: []recovery.Column{{Name: "state"}}}}
	for _, tc := range []struct {
		before, after string
		held, valid   bool
	}{
		{"running", "exhausted", true, true}, {"pending", "exhausted", true, true},
		{"running", "running", true, false}, {"complete", "exhausted", true, false},
		{"exhausted", "pending", false, false}, {"pending", "running", false, false},
	} {
		left, right, err := certificateRestoreQuarantinePair(task, []recovery.Cell{{Text: tc.before}}, []recovery.Cell{{Text: tc.after}}, tc.held)
		valid := err == nil && reflect.DeepEqual(left, right)
		if valid != tc.valid {
			t.Fatalf("task %s to %s: %v", tc.before, tc.after, err)
		}
	}
	grant := recovery.TableImage{Schema: recovery.TableSchema{Name: "certificate_grants", Columns: []recovery.Column{{Name: "created_at"}, {Name: "consumed_at"}}}}
	created := recovery.Cell{Text: "2026-01-01 00:00:00+00"}
	old := recovery.Cell{Text: "2026-01-01 00:01:00+00"}
	for _, tc := range []struct {
		before, after recovery.Cell
		valid         bool
	}{
		{recovery.Cell{Null: true}, created, true}, {recovery.Cell{Null: true}, old, false},
		{old, old, true}, {old, created, false}, {old, recovery.Cell{Null: true}, false},
	} {
		left, right, err := certificateRestoreQuarantinePair(grant, []recovery.Cell{created, tc.before}, []recovery.Cell{created, tc.after}, true)
		if valid := err == nil && reflect.DeepEqual(left, right); valid != tc.valid {
			t.Fatalf("grant transition: %v", err)
		}
	}
}

func certificateRecoveryReferenceRefusals(t *testing.T, ctx context.Context, s *CertificateStore) {
	t.Helper()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	h, err := certificateHistoryAt(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = certificateRestoreProjectionProofAt(ctx, tx, h, s.attendance.(*AttendanceStore).cipher); err != nil {
		t.Fatal("original reference positive", err)
	}
	found := false
	for index, o := range h.Operations {
		if o.Kind != "evaluate" {
			continue
		}
		var in certificateIntent
		var candidate certificateEvaluation
		var result certificateResult
		if certificateDecode(o.Intent, &in) != nil || certificateDecode(in.Candidate, &candidate) != nil || certificateDecode(o.Result, &result) != nil {
			t.Fatal("fixture original")
		}
		if candidate.Acceptance == nil {
			continue
		}
		found = true
		for _, mode := range []string{"payment_capture_reference", "attendance_receipt_reference", "finalization_snapshot_reference"} {
			t.Run(mode, func(t *testing.T) {
				var changed certificateEvaluation
				if certificateDecode(in.Candidate, &changed) != nil {
					t.Fatal("fixture candidate")
				}
				switch mode {
				case "payment_capture_reference":
					changed.Acceptance.Enrollment.CaptureSHA256 = strings.Repeat("f", 64)
				case "attendance_receipt_reference":
					changed.Acceptance.Refs[0].Journal.ReceiptSHA256 = strings.Repeat("f", 64)
				case "finalization_snapshot_reference":
					changed.Acceptance.FinalizationSHA256 = strings.Repeat("f", 64)
				}
				altered := h
				altered.Operations = append([]certificateOperation(nil), h.Operations...)
				mutated := in
				mutated.Candidate = certificateJSON(changed)
				receipt := result
				receipt.Data = mutated.Candidate
				altered.Operations[index].Intent = certificateJSON(mutated)
				altered.Operations[index].Result = certificateJSON(receipt)
				if _, err = certificateRestoreProjectionProofAt(ctx, tx, altered, s.attendance.(*AttendanceStore).cipher); err == nil {
					t.Fatal("mismatched historical reference accepted")
				}
			})
		}
		break
	}
	if !found {
		t.Fatal("nonempty acceptance required")
	}
}

func TestDisposableCertificateRecoverySchemaRegistration(t *testing.T) {
	f := newLiveTestFixture(t)
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	original, err := certificateRecoverySchemaAt(f.ctx, tx, "certificate_tasks")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, sql string }{
		{"column_acl", "GRANT SELECT(id) ON app.certificate_tasks TO PUBLIC"},
		{"trigger_mode", "ALTER TABLE app.certificate_tasks ENABLE ALWAYS TRIGGER certificate_task_identity"},
		{"trigger_function_acl", "GRANT EXECUTE ON FUNCTION app.protect_certificate_task() TO PUBLIC"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			save, err := tx.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer save.Rollback(f.ctx)
			if _, err = save.Exec(f.ctx, tc.sql); err != nil {
				t.Fatal(err)
			}
			changed, err := certificateRecoverySchemaAt(f.ctx, save, "certificate_tasks")
			if err != nil {
				t.Fatal(err)
			}
			if changed.ConstraintDigest == original.ConstraintDigest {
				t.Fatal("registered schema ignored drift")
			}
		})
	}
	names, err := certificateRecoveryNamesAt(f.ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"classes", "class_revisions", "class_heads", "host_requests", "host_fact_heads", "schedule_results", "schedule_requests", "checkout_orders", "payment_observations", "purchase_outbox", "refund_decisions", "attendance_evaluations", "certificate_grants", "certificate_capacity_charges"} {
		if !slices.Contains(names, name) {
			t.Fatal("required original projection not registered", name)
		}
	}
}
