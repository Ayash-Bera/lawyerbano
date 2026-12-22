package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/jackc/pgx/v5"
)

// These are original-body and membership fixtures, not authenticated SQL stores.
func certificateReadFinanceFixture(t *testing.T, kind string) financialOperation {
	t.Helper()
	o := financialOperation{ID: "10000000-0000-4000-8000-000000000001", ActorID: "20000000-0000-4000-8000-000000000001", OrderID: "30000000-0000-4000-8000-000000000001", Kind: kind, Epoch: 1, State: "confirmed", Result: []byte(`{"data":{}}`)}
	body := json.RawMessage(`{"original":true}`)
	h := sha256.Sum256(append([]byte(kind+"|"+o.ActorID+"|"+o.OrderID+"|"), body...))
	o.Hash = bytes.Clone(h[:])
	var err error
	o.Intent, err = encodeFinancialIntent(o.ID, kind, o.ActorID, o.OrderID, o.Epoch, h, body)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestCertificateReadFinancialBoundary(t *testing.T) {
	for _, kind := range []string{"quote", "order_create", "order_dispatch", "order_associate", "order_unsent", "payment_observe", "refund_request", "refund_decision", "refund_cancel", "refund_dispatch", "refund_submission", "document_sync", "document_render", "document_result", "download_grant", "export_request", "export_result", "report_request", "report_result", "dispute_review", "dispute_access"} {
		t.Run(kind, func(t *testing.T) {
			good := certificateReadFinanceFixture(t, kind)
			if err := validateCertificateReadFinancialOriginal(good); err != nil {
				t.Fatal(err)
			}
			for name, change := range map[string]func(*financialOperation){
				"prepared": func(o *financialOperation) { o.State = "prepared"; o.Result = nil },
				"applied":  func(o *financialOperation) { o.State = "applied" },
				"actor":    func(o *financialOperation) { o.ActorID = o.OrderID },
				"epoch":    func(o *financialOperation) { o.Epoch++ },
				"command": func(o *financialOperation) {
					o.Intent = append(bytes.Clone(o.Intent[:len(o.Intent)-1]), []byte(`,"command":null}`)...)
				},
				"mixed":          func(o *financialOperation) { o.Result = []byte(`{"error":"validation","data":{}}`) },
				"unknown_result": func(o *financialOperation) { o.Result = []byte(`{"data":{},"future":true}`) },
				"unknown_error":  func(o *financialOperation) { o.Result = []byte(`{"error":"future"}`) },
			} {
				t.Run(name, func(t *testing.T) {
					o := good
					change(&o)
					if validateCertificateReadFinancialOriginal(o) == nil {
						t.Fatal("unsupported original accepted")
					}
					if validateCertificateReadFinancialOriginal(good) != nil {
						t.Fatal("restored original refused")
					}
				})
			}
			for _, code := range []string{"validation", "operation_aborted"} {
				o := good
				o.Result, _ = json.Marshal(financialResult{Error: code})
				if validateCertificateReadFinancialOriginal(o) != nil {
					t.Fatal("confirmed refusal omitted")
				}
			}
		})
	}
	for _, kind := range []string{"review_decision", "review_disclosure", "review_acceptance", "review_open", "future"} {
		if validateCertificateReadFinancialOriginal(certificateReadFinanceFixture(t, kind)) == nil {
			t.Fatal("unsupported command accepted", kind)
		}
	}
}

func TestCertificateReadCompleteMembership(t *testing.T) {
	for ledger := 0; ledger < 4; ledger++ {
		t.Run(fmt.Sprint(ledger), func(t *testing.T) {
			originals := []commandInventoryOriginal{}
			records := []recovery.Evidence{}
			for n := 1; n <= 2; n++ {
				id := fmt.Sprintf("10000000-0000-4000-8000-%012d", n)
				o := commandInventoryOriginal{id: id, kind: fmt.Sprintf("ledger%d", ledger), state: "confirmed", intent: []byte(`{"original":1}`), receipt: []byte(`{"result":1}`)}
				originals = append(originals, o)
				records = append(records, recovery.Evidence{OperationID: id, Kind: o.kind, Stage: "intent", Body: o.intent}, recovery.Evidence{OperationID: id, Kind: o.kind, Stage: "applied", Body: o.receipt})
			}
			if got, err := commandInventoryMembership(originals, records, ""); err != nil || len(got) != 2 {
				t.Fatal("complete membership", got, err)
			}
			for index := range records {
				missing := append(cloneCommandEvidence(records[:index]), records[index+1:]...)
				if _, err := commandInventoryMembership(originals, missing, ""); err == nil {
					t.Fatal("missing receipt accepted", index)
				}
				changed := cloneCommandEvidence(records)
				changed[index].Body = []byte(`{"changed":true}`)
				if _, err := commandInventoryMembership(originals, changed, ""); err == nil {
					t.Fatal("substituted receipt accepted", index)
				}
			}
			if _, err := commandInventoryMembership(originals, append(cloneCommandEvidence(records), records[0]), ""); err == nil {
				t.Fatal("duplicate receipt accepted")
			}
			originals[0].state = "applied"
			missing := append(cloneCommandEvidence(records[:1]), records[2:]...)
			if _, err := commandInventoryMembership(originals, missing, ""); err == nil {
				t.Fatal("unselected pending original accepted")
			}
			if got, err := commandInventoryMembership(originals, missing, originals[0].id); err != nil || got[originals[0].id] {
				t.Fatal("selected uncertainty became applied membership", got, err)
			}
			originals[0].state = "confirmed"
			if _, err := commandInventoryMembership(originals, records, ""); err != nil {
				t.Fatal("restored membership", err)
			}
		})
	}
}

func TestCertificateReadProtocolRefusals(t *testing.T) {
	for _, kind := range []string{"finalize", "revoke", "reissue", "correct_name"} {
		o := certificateCommandIntentFixture(t, kind)
		h := certificateHistory{Epoch: o.Epoch, Revision: 1, Operations: []certificateOperation{o}}
		if err := validateCertificateReadHistory(h); err != nil {
			t.Fatal(kind, err)
		}
		h.Operations = append(h.Operations, o)
		if validateCertificateReadHistory(h) == nil {
			t.Fatal("duplicate original accepted")
		}
	}
	f := certificateCapacityNodeTestFixture(t, 1, "finalize")
	sort.Slice(f.history.Operations, func(i, j int) bool { return f.history.Operations[i].ID < f.history.Operations[j].ID })
	if err := validateCertificateReadHistory(f.history); err != nil {
		t.Fatal("complete counted lineage rejected", err)
	}
	for _, o := range []certificateOperation{f.leaf, f.reserve, f.render} {
		if validateCommandCertificateOriginal(o) != nil {
			t.Fatal("canonical reference rejected")
		}
		if validateCertificateReadHistory(certificateHistory{Epoch: o.Epoch, Revision: 1, Operations: []certificateOperation{o}}) == nil {
			t.Fatal("reference admitted without complete root lineage")
		}
	}
	actor := "20000000-0000-4000-8000-000000000001"
	id := "10000000-0000-4000-8000-000000000001"
	request := json.RawMessage(`{}`)
	hash := sha256.Sum256(append([]byte("attendance_review|"+actor+"|class|"+id+"|"), request...))
	in := liveIntent{Epoch: 1, OperationID: id, Kind: "attendance_review", ActorID: actor, ResourceKind: "class", ResourceID: id, RequestHash: hex.EncodeToString(hash[:]), Authority: live.Authority{AccountID: actor, Issuer: "issuer", Subject: "subject"}, Request: request}
	o := liveOperation{ID: id, Kind: in.Kind, ActorID: actor, ResourceKind: in.ResourceKind, ResourceID: id, Epoch: 1, State: "confirmed", Hash: bytes.Clone(hash[:]), Result: []byte(`{"data":{}}`)}
	o.Intent, _ = json.Marshal(in)
	if err := validateCertificateReadLiveOriginal(o); err != nil {
		t.Fatal("legacy live original", err)
	}
	for _, change := range []func(*liveOperation){
		func(o *liveOperation) { o.State = "applied" },
		func(o *liveOperation) { o.Kind = "attendance_command" },
		func(o *liveOperation) {
			o.Intent = append(bytes.Clone(o.Intent[:len(o.Intent)-1]), []byte(`,"capacity_v2":null}`)...)
		},
	} {
		bad := o
		change(&bad)
		if validateCertificateReadLiveOriginal(bad) == nil {
			t.Fatal("unsupported live original accepted")
		}
	}
}

type certificateReadClockRow struct{ checked time.Time }

func (r certificateReadClockRow) Scan(dest ...any) error {
	*dest[0].(*time.Time) = r.checked
	return nil
}

type certificateReadClockTx struct {
	pgx.Tx
	checked time.Time
}

func (tx certificateReadClockTx) QueryRow(context.Context, string, ...any) pgx.Row {
	return certificateReadClockRow{tx.checked}
}

func TestCertificateReadLifetimeAndNoMutationPhase(t *testing.T) {
	now := time.Now()
	session := identity.Session{AccessExpiresAt: now.Add(time.Minute), AbsoluteExpiresAt: now.Add(time.Hour), IdleExpiresAt: now.Add(time.Minute)}
	a := commandAuthority{Session: &session, Deadline: now.Add(30 * time.Second)}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	got, err := certificateReadAuthorityDeadlineAt(ctx, certificateReadClockTx{checked: now.Add(-5*time.Minute + time.Second)}, a)
	if err != nil || !got.Deadline.Equal(now.Add(time.Second)) {
		t.Fatal("original security lifetime not retained", got.Deadline, err)
	}
	a.Session.AccessExpiresAt = now.Add(-time.Second)
	if _, err := certificateReadAuthorityDeadlineAt(ctx, certificateReadClockTx{checked: now}, a); err == nil {
		t.Fatal("expired session accepted")
	}
	a.Session.AccessExpiresAt = now.Add(time.Minute)
	a.Deadline = now.Add(-time.Second)
	if certificateReadLifetimeCurrent(ctx, a) == nil {
		t.Fatal("expired original deadline accepted")
	}
	canceled, stop := context.WithCancel(context.Background())
	stop()
	if !errors.Is(certificateReadLifetimeCurrent(canceled, a), context.Canceled) {
		t.Fatal("cancellation lost")
	}
	store := &commandProofStore{}
	p := commandProof{store: store, verified: true, ledger: 3}
	for _, phase := range []commandProofPhase{commandProofTransition, commandProofConfirm, "future"} {
		if !errors.Is(store.checkCommandAt(ctx, nil, p, phase), identity.ErrRecoveryUnavailable) {
			t.Fatal("nonread phase entered SQL")
		}
	}
}

func TestCertificateReadSelectedOriginalAndCopies(t *testing.T) {
	o := certificateCommandIntentFixture(t, "finalize")
	in, err := decodeCommandCertificateIntent(o)
	if err != nil {
		t.Fatal(err)
	}
	p := commandProof{store: &commandProofStore{}, verified: true, ledger: 3, own: o.ID, authority: commandAuthority{Original: in.Authority}, certificates: certificateHistory{Epoch: o.Epoch, Revision: 1, Operations: []certificateOperation{o}}}
	if !commandSelectedAuthority(p) {
		t.Fatal("matching original refused")
	}
	p.own = "90000000-0000-4000-8000-000000000001"
	if commandSelectedAuthority(p) {
		t.Fatal("missing selected original accepted")
	}
	p.own = o.ID
	wrapped := certificateCommandProof{p}
	history, err := wrapped.history()
	if err != nil {
		t.Fatal(err)
	}
	history.Operations[0].Intent[0] ^= 1
	got, _, err := wrapped.original(o.ID)
	if err != nil || !bytes.Equal(got.Intent, o.Intent) {
		t.Fatal("history alias escaped")
	}
	got.Hash[0] ^= 1
	if bytes.Equal(got.Hash, o.Hash) {
		t.Fatal("original hash not cloned")
	}
	if _, err := newCommandProofStore(nil, nil); err == nil {
		t.Fatal("missing proof stores accepted")
	}
}

type certificateReadJournal struct {
	records       []recovery.Evidence
	read, verify  func() error
	reads, checks int
}

func (j *certificateReadJournal) Record(context.Context, recovery.Evidence) error {
	panic("read proof attempted to record evidence")
}

func (j *certificateReadJournal) ReadInventory(context.Context, int64) ([]recovery.Evidence, error) {
	j.reads++
	if j.read != nil {
		if err := j.read(); err != nil {
			return nil, err
		}
	}
	return cloneCommandEvidence(j.records), nil
}

func (j *certificateReadJournal) Verify(_ context.Context, epoch int64, records []recovery.Evidence) error {
	j.checks++
	if epoch != 1 || !reflect.DeepEqual(records, j.records) {
		return errors.New("different verification input")
	}
	if j.verify != nil {
		return j.verify()
	}
	return nil
}

func certificateReadJournalFixture() (commandProof, [4]*certificateReadJournal, [4]recovery.EvidenceJournal) {
	now := time.Now()
	p := commandProof{ledger: 3, own: "40000000-0000-4000-8000-000000000001", authority: commandAuthority{Deadline: now.Add(time.Minute), Session: &identity.Session{AccessExpiresAt: now.Add(time.Minute), AbsoluteExpiresAt: now.Add(time.Hour), IdleExpiresAt: now.Add(time.Minute)}}}
	p.security = securityHistory{Epoch: 1, Originals: []securityOriginal{{ID: "10000000-0000-4000-8000-000000000001", Kind: "security_snapshot", State: "confirmed", Epoch: 1, Intent: []byte(`{"epoch":1}`), Result: []byte(`{}`)}}}
	p.financial = financialHistory{Epoch: 1, Operations: []financialOperation{{ID: "20000000-0000-4000-8000-000000000001", Kind: "quote", State: "confirmed", Epoch: 1, Intent: []byte(`{"epoch":1}`), Result: []byte(`{"data":{}}`)}}}
	p.live = liveHistory{Epoch: 1, Operations: []liveOperation{{ID: "30000000-0000-4000-8000-000000000001", Kind: "host_change", State: "confirmed", Epoch: 1, Intent: []byte(`{"epoch":1}`), Result: []byte(`{"data":{}}`)}}}
	p.certificates = certificateHistory{Epoch: 1, Operations: []certificateOperation{{ID: p.own, Kind: "finalize", State: "confirmed", Epoch: 1, Intent: []byte(`{"epoch":1}`), Result: []byte(`{"data":{}}`)}}}
	var ports [4]*certificateReadJournal
	var journals [4]recovery.EvidenceJournal
	for ledger, originals := range commandOriginals(p) {
		ports[ledger] = &certificateReadJournal{}
		for _, o := range originals {
			ports[ledger].records = append(ports[ledger].records, recovery.Evidence{OperationID: o.id, Kind: o.kind, Stage: "intent", Body: o.intent}, recovery.Evidence{OperationID: o.id, Kind: o.kind, Stage: "applied", Body: o.receipt})
		}
		journals[ledger] = ports[ledger]
	}
	return p, ports, journals
}

func TestCertificateReadJournalFaults(t *testing.T) {
	fault := errors.New("journal fault")
	for ledger := 0; ledger < 4; ledger++ {
		for _, mode := range []string{"read_error", "verify_error", "missing", "cancel_after_read", "expire_after_read", "expire_after_verify"} {
			t.Run(fmt.Sprintf("%d/%s", ledger, mode), func(t *testing.T) {
				p, ports, journals := certificateReadJournalFixture()
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				reached := false
				fail := func() error { reached = true; return fault }
				expire := func() error {
					reached = true
					p.authority.Session.AccessExpiresAt = time.Now().Add(-time.Second)
					return nil
				}
				switch mode {
				case "read_error":
					ports[ledger].read = fail
				case "verify_error":
					ports[ledger].verify = fail
				case "missing":
					ports[ledger].read = func() error { reached = true; ports[ledger].records = ports[ledger].records[:1]; return nil }
				case "cancel_after_read":
					ports[ledger].read = func() error { reached = true; cancel(); return nil }
				case "expire_after_read":
					ports[ledger].read = expire
				case "expire_after_verify":
					ports[ledger].verify = expire
				}
				got, err := verifyCertificateReadJournals(ctx, p, journals)
				if err == nil || !reached || !reflect.DeepEqual(got, commandProof{}) {
					t.Fatal("journal fault returned proof", err, reached)
				}
				if (mode == "read_error" || mode == "verify_error") && !errors.Is(err, fault) {
					t.Fatal("journal error lost", err)
				}
				for i := ledger + 1; i < 4; i++ {
					if ports[i].reads != 0 || ports[i].checks != 0 {
						t.Fatal("later journal entered after refusal")
					}
				}
				if (mode == "cancel_after_read" || mode == "expire_after_read") && ports[ledger].checks != 0 {
					t.Fatal("verification entered after original lifetime ended")
				}
				p, ports, journals = certificateReadJournalFixture()
				got, err = verifyCertificateReadJournals(context.Background(), p, journals)
				if err != nil || got.verified {
					t.Fatal("restored journals or private proof boundary", err)
				}
				for i := range ports {
					if ports[i].reads != 1 || ports[i].checks != 1 || len(got.applied[i]) != 1 {
						t.Fatal("complete independent verification not reached", i)
					}
					ports[i].records[0].Body[0] ^= 1
					if bytes.Equal(ports[i].records[0].Body, got.membership[i][0].Body) {
						t.Fatal("retained membership aliases journal data")
					}
				}
			})
		}
	}
}
