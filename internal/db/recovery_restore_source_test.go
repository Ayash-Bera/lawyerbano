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
	"slices"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
)

// These ports contain fixture bytes only and intentionally do not implement Record.
type restoreSourceFixtureJournal struct {
	records          []recovery.Evidence
	reads, checks    int
	onRead, onVerify func(context.Context, int) error
}

func (j *restoreSourceFixtureJournal) ReadInventory(ctx context.Context, epoch int64) ([]recovery.Evidence, error) {
	j.reads++
	if epoch != 1 {
		return nil, errors.New("unexpected source epoch")
	}
	if j.onRead != nil {
		if err := j.onRead(ctx, j.reads); err != nil {
			return nil, err
		}
	}
	return cloneCommandEvidence(j.records), nil
}

func (j *restoreSourceFixtureJournal) Verify(ctx context.Context, epoch int64, records []recovery.Evidence) error {
	j.checks++
	if epoch != 1 || !reflect.DeepEqual(records, j.records) {
		return errors.New("different verification input")
	}
	if j.onVerify != nil {
		if err := j.onVerify(ctx, j.checks); err != nil {
			return err
		}
	}
	if len(records) > 0 {
		records[0].Body[0] ^= 1
	}
	return nil
}

func restoreSourceFixture(t *testing.T) (restoreSourceHistories, [4]*restoreSourceFixtureJournal, [4]restoreSourceJournal) {
	t.Helper()
	security, _ := commandCatalogueFixture(t, "course_edit")
	finance := certificateReadFinanceFixture(t, "quote")
	id, actor := "30000000-0000-4000-8000-000000000001", "20000000-0000-4000-8000-000000000001"
	request := json.RawMessage(`{}`)
	hash := sha256.Sum256(append([]byte("attendance_review|"+actor+"|class|"+id+"|"), request...))
	in := liveIntent{Epoch: 1, OperationID: id, Kind: "attendance_review", ActorID: actor, ResourceKind: "class", ResourceID: id, RequestHash: hex.EncodeToString(hash[:]), Authority: live.Authority{AccountID: actor, Issuer: "fixture", Subject: "fixture"}, Request: request}
	liveOriginal := liveOperation{ID: id, Kind: in.Kind, ActorID: actor, ResourceKind: in.ResourceKind, ResourceID: id, Epoch: 1, State: "confirmed", Hash: bytes.Clone(hash[:]), Result: []byte(`{"data":{}}`)}
	var err error
	liveOriginal.Intent, err = json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	source := restoreSourceHistories{
		security:     securityHistory{Epoch: 1, Originals: []securityOriginal{security}},
		financial:    financialHistory{Epoch: 1, Revision: 2, Operations: []financialOperation{finance}},
		live:         liveHistory{Epoch: 1, Revision: 3, Operations: []liveOperation{liveOriginal}},
		certificates: certificateHistory{Epoch: 1, Revision: 4, Operations: []certificateOperation{certificateCommandIntentFixture(t, "finalize")}},
	}
	ports, journals := restoreSourceFixturePorts(source)
	return source, ports, journals
}

func restoreSourceFixturePorts(source restoreSourceHistories) ([4]*restoreSourceFixtureJournal, [4]restoreSourceJournal) {
	var ports [4]*restoreSourceFixtureJournal
	var journals [4]restoreSourceJournal
	for i, originals := range commandOriginals(commandProof{security: source.security, financial: source.financial, live: source.live, certificates: source.certificates}) {
		ports[i] = &restoreSourceFixtureJournal{}
		for _, o := range originals {
			ports[i].records = append(ports[i].records, recovery.Evidence{OperationID: o.id, Kind: o.kind, Stage: "intent", Body: bytes.Clone(o.intent)}, recovery.Evidence{OperationID: o.id, Kind: o.kind, Stage: "applied", Body: bytes.Clone(o.receipt)})
		}
		journals[i] = ports[i]
	}
	return ports, journals
}

func requireRestoreSourceRefusal(t *testing.T, got restoreSourceInventory, err error, reason recovery.RestoreSourceReason) {
	t.Helper()
	var refusal *recovery.RestoreSourceRefusal
	if got != (restoreSourceInventory{}) || !errors.Is(err, recovery.ErrHeld) || !errors.As(err, &refusal) || refusal.Reason != reason {
		t.Fatalf("expected empty source result and %s refusal, got %+v, %v", reason, got, err)
	}
}

func TestRestoreSourceCompleteFixtureAndReplay(t *testing.T) {
	source, ports, journals := restoreSourceFixture(t)
	before, err := json.Marshal(source.security.Originals)
	if err != nil {
		t.Fatal(err)
	}
	for _, port := range ports {
		port.onRead = func(ctx context.Context, _ int) error {
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) > recovery.ObjectBudget {
				t.Fatal("unbounded source read")
			}
			return nil
		}
	}
	got, err := readRestoreSourceInventory(context.Background(), source, journals)
	if err != nil {
		t.Fatal(err)
	}
	for i, ledger := range got.Ledgers {
		if ledger.Epoch != 1 || ledger.Operations != 1 || ledger.Receipts != 2 || len(ledger.SHA256) != 64 || ports[i].reads != 2 || ports[i].checks != 2 {
			t.Fatalf("incomplete source checks: %+v", ledger)
		}
	}
	if got.Ledgers[0].Revision != 0 {
		t.Fatal("invented security revision")
	}
	for _, port := range ports {
		slices.Reverse(port.records)
	}
	again, err := readRestoreSourceInventory(context.Background(), source, journals)
	if err != nil || got != again {
		t.Fatal("exact replay or enumeration order changed comparison", err)
	}
	after, err := json.Marshal(source.security.Originals)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("source originals mutated", err)
	}
	source.financial.Revision++
	changed, err := readRestoreSourceInventory(context.Background(), source, journals)
	if err != nil || changed.Ledgers[1].SHA256 == got.Ledgers[1].SHA256 {
		t.Fatal("source revision omitted from comparison", err)
	}
}

func TestRestoreSourceJournalFaultsAndRestoredControls(t *testing.T) {
	fault := errors.New("fixture journal unavailable")
	for ledger := 0; ledger < 4; ledger++ {
		for _, mode := range []string{"missing_intent", "missing_applied", "extra", "duplicate", "body", "kind", "stage", "read_error", "verify_error", "reread", "cancel_read", "cancel_verify"} {
			t.Run(fmt.Sprintf("%d/%s", ledger, mode), func(t *testing.T) {
				source, ports, journals := restoreSourceFixture(t)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				port := ports[ledger]
				reason := recovery.RestoreSourceMembership
				reached := false
				port.onRead = func(_ context.Context, pass int) error {
					if mode == "reread" && pass == 1 {
						return nil
					}
					reached = true
					switch mode {
					case "missing_intent", "reread":
						port.records = port.records[1:]
					case "missing_applied":
						port.records = port.records[:1]
					case "extra":
						extra := port.records[0]
						extra.OperationID = "90000000-0000-4000-8000-000000000099"
						port.records = append(port.records, extra)
					case "duplicate":
						port.records = append(port.records, port.records[0])
					case "body":
						port.records[0].Body = []byte(`{"epoch":2}`)
					case "kind":
						port.records[0].Kind = "unknown"
					case "stage":
						port.records[0].Stage = "unknown"
					case "read_error":
						return fault
					case "cancel_read":
						cancel()
					}
					return nil
				}
				switch mode {
				case "reread":
					reason = recovery.RestoreSourceChanged
				case "read_error", "verify_error":
					reason = recovery.RestoreSourceJournal
				case "cancel_read", "cancel_verify":
					reason = recovery.RestoreSourceContext
				}
				if mode == "verify_error" || mode == "cancel_verify" {
					port.onVerify = func(context.Context, int) error {
						reached = true
						if mode == "verify_error" {
							return fault
						}
						cancel()
						return nil
					}
				}
				got, err := readRestoreSourceInventory(ctx, source, journals)
				requireRestoreSourceRefusal(t, got, err, reason)
				if !reached {
					t.Fatal("fault was not reached")
				}
				if (mode == "read_error" || mode == "verify_error") && !errors.Is(err, fault) {
					t.Fatal("lost journal cause")
				}
				for i := ledger + 1; i < 4; i++ {
					want := 0
					if mode == "reread" {
						want = 1
					}
					if ports[i].reads != want || ports[i].checks != want {
						t.Fatal("later journal entered after refusal")
					}
				}
				_, journals = restoreSourceFixturePorts(source)
				if _, err := readRestoreSourceInventory(context.Background(), source, journals); err != nil {
					t.Fatal("restored inventory refused", err)
				}
			})
		}
	}
}

func TestRestoreSourceOriginalRefusals(t *testing.T) {
	for name, mutate := range map[string]func(*restoreSourceHistories){
		"epoch":                   func(s *restoreSourceHistories) { s.financial.Epoch++ },
		"revision":                func(s *restoreSourceHistories) { s.live.Revision = 0 },
		"replayed_original_epoch": func(s *restoreSourceHistories) { s.live.Operations[0].Epoch++ },
		"financial_command": func(s *restoreSourceHistories) {
			s.financial.Operations[0] = certificateReadFinanceFixture(t, "review_decision")
		},
		"capacity_v2": func(s *restoreSourceHistories) {
			s.certificates.Operations[0] = certificateCapacityNodeTestFixture(t, 1, "finalize").leaf
		},
		"security_pending":    func(s *restoreSourceHistories) { s.security.Originals[0].State = "applied" },
		"finance_pending":     func(s *restoreSourceHistories) { s.financial.Operations[0].State = "applied" },
		"live_pending":        func(s *restoreSourceHistories) { s.live.Operations[0].State = "applied" },
		"certificate_pending": func(s *restoreSourceHistories) { s.certificates.Operations[0].State = "applied" },
		"duplicate": func(s *restoreSourceHistories) {
			s.financial.Operations = append(s.financial.Operations, s.financial.Operations[0])
		},
		"large_original": func(s *restoreSourceHistories) {
			s.security.Originals[0].Intent = bytes.Repeat([]byte("x"), recovery.MaxRowBytes+1)
		},
	} {
		t.Run(name, func(t *testing.T) {
			source, ports, journals := restoreSourceFixture(t)
			mutate(&source)
			got, err := readRestoreSourceInventory(context.Background(), source, journals)
			requireRestoreSourceRefusal(t, got, err, recovery.RestoreSourceUnsupported)
			for _, port := range ports {
				if port.reads != 0 {
					t.Fatal("journal entered for unsupported source")
				}
			}
			source, _, journals = restoreSourceFixture(t)
			if _, err := readRestoreSourceInventory(context.Background(), source, journals); err != nil {
				t.Fatal("restored source refused", err)
			}
		})
	}
}

func TestRestoreSourceUnsupportedKindsHaveCoherentBindings(t *testing.T) {
	for _, tc := range []struct {
		kind, supported string
		ledger          recovery.RestoreLedger
	}{
		{"attendance_command", "attendance_review", recovery.RestoreLive},
		{"push_login", "profile", recovery.RestoreSecurity},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			source, _, _ := restoreSourceFixture(t)
			bind := func(kind string) {
				if tc.ledger == recovery.RestoreLive {
					o := &source.live.Operations[0]
					var in liveIntent
					if err := recovery.DecodeCanonical(o.Intent, &in, recovery.MaxRowBytes); err != nil {
						t.Fatal(err)
					}
					o.Kind, in.Kind = kind, kind
					o.Hash = hashBytes(append([]byte(kind+"|"+o.ActorID+"|"+o.ResourceKind+"|"+o.ResourceID+"|"), in.Request...))
					in.RequestHash = hex.EncodeToString(o.Hash)
					o.Intent = commandCatalogueJSON(t, in)
					if got, err := operationAuthority(*o); err != nil || got != in.Authority || !commandLiveKind(kind) {
						t.Fatal("live fixture binding", err)
					}
					var result liveResult
					if recovery.DecodeCanonical(o.Result, &result, recovery.MaxRowBytes) != nil || result.Error != "" || len(result.Data) == 0 || len(liveReceipt(*o)) > recovery.MaxRowBytes {
						t.Fatal("live fixture result")
					}
					return
				}
				o := &source.security.Originals[0]
				o.Kind = kind
				request := json.RawMessage(`{}`)
				hash := sha256.Sum256(append([]byte(kind+"|"+o.ActorID+"|"+o.TargetID+"|"), request...))
				o.Hash = bytes.Clone(hash[:])
				var err error
				o.Intent, err = encodeSecurityIntent(o.ID, kind, o.ActorID, o.TargetID, o.Epoch, hash, request)
				o.Result = commandCatalogueJSON(t, operationResult{Error: "operation_aborted"})
				if err != nil || !originalIntentBinding(o.Intent, o.ID, kind, o.ActorID, o.TargetID, "target_id", o.Epoch, o.Hash) || !boundedSecurityResult(*o) {
					t.Fatal("security fixture binding", err)
				}
			}
			bind(tc.kind)
			ports, journals := restoreSourceFixturePorts(source)
			originals := commandOriginals(commandProof{security: source.security, financial: source.financial, live: source.live, certificates: source.certificates})
			for i, port := range ports {
				if _, err := commandInventoryMembership(originals[i], port.records, ""); err != nil {
					t.Fatal("fixture membership", err)
				}
			}
			got, err := readRestoreSourceInventory(context.Background(), source, journals)
			requireRestoreSourceRefusal(t, got, err, recovery.RestoreSourceUnsupported)
			var refusal *recovery.RestoreSourceRefusal
			if !errors.As(err, &refusal) || refusal.Ledger != tc.ledger {
				t.Fatal("wrong unsupported ledger", err)
			}
			for _, port := range ports {
				if port.reads != 0 || port.checks != 0 {
					t.Fatal("journal entered for unsupported kind")
				}
			}
			bind(tc.supported)
			ports, journals = restoreSourceFixturePorts(source)
			if _, err := readRestoreSourceInventory(context.Background(), source, journals); err != nil {
				t.Fatal("supported kind control", err)
			}
			for _, port := range ports {
				if port.reads != 2 || port.checks != 2 {
					t.Fatal("supported control did not reach inventory")
				}
			}
		})
	}
}

type restoreSourceMapJournal map[string]string

func (restoreSourceMapJournal) ReadInventory(context.Context, int64) ([]recovery.Evidence, error) {
	panic("uncomparable journal entered")
}
func (restoreSourceMapJournal) Verify(context.Context, int64, []recovery.Evidence) error {
	panic("uncomparable journal entered")
}

func TestRestoreSourceMissingInputsAndBounds(t *testing.T) {
	for _, mode := range []string{"missing", "typed_nil", "shared", "uncomparable", "cancelled", "deadline", "operations", "receipts", "body"} {
		t.Run(mode, func(t *testing.T) {
			source, ports, journals := restoreSourceFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			reason := recovery.RestoreSourceMissing
			switch mode {
			case "missing":
				journals[2] = nil
			case "typed_nil":
				journals[2] = (*restoreSourceFixtureJournal)(nil)
			case "shared":
				journals[2] = journals[0]
				reason = recovery.RestoreSourceBinding
			case "uncomparable":
				journals[2] = restoreSourceMapJournal{}
				reason = recovery.RestoreSourceBinding
			case "cancelled":
				cancel()
				reason = recovery.RestoreSourceContext
			case "deadline":
				ctx, cancel = context.WithDeadline(ctx, time.Now().Add(-time.Second))
				defer cancel()
				reason = recovery.RestoreSourceContext
			case "operations":
				source.financial.Operations = make([]financialOperation, recovery.MaxActiveOperations+1)
				reason = recovery.RestoreSourceBounds
			case "receipts":
				ports[0].records = make([]recovery.Evidence, recovery.MaxActiveReceipts+1)
				reason = recovery.RestoreSourceBounds
			case "body":
				ports[0].records[0].Body = bytes.Repeat([]byte("x"), recovery.MaxRowBytes+1)
				reason = recovery.RestoreSourceBounds
			}
			got, err := readRestoreSourceInventory(ctx, source, journals)
			requireRestoreSourceRefusal(t, got, err, reason)
		})
	}
	source, _, journals := restoreSourceFixture(t)
	got, err := readRestoreSourceInventory(nil, source, journals)
	requireRestoreSourceRefusal(t, got, err, recovery.RestoreSourceContext)
}

func TestRestoreSourceEmptyAndMaximumInventories(t *testing.T) {
	source := restoreSourceHistories{security: securityHistory{Epoch: 1}, financial: financialHistory{Epoch: 1, Revision: 1}, live: liveHistory{Epoch: 1, Revision: 1}, certificates: certificateHistory{Epoch: 1, Revision: 1}}
	_, journals := restoreSourceFixturePorts(source)
	if _, err := readRestoreSourceInventory(context.Background(), source, journals); err != nil {
		t.Fatal("explicit empty source", err)
	}
	for i := 0; i < recovery.MaxActiveOperations; i++ {
		o := certificateReadFinanceFixture(t, "quote")
		o.ID = fmt.Sprintf("10000000-0000-4000-8000-%012d", i+1)
		var hash [32]byte
		copy(hash[:], o.Hash)
		var err error
		o.Intent, err = encodeFinancialIntent(o.ID, o.Kind, o.ActorID, o.OrderID, o.Epoch, hash, json.RawMessage(`{"original":true}`))
		if err != nil {
			t.Fatal(err)
		}
		source.financial.Operations = append(source.financial.Operations, o)
	}
	_, journals = restoreSourceFixturePorts(source)
	got, err := readRestoreSourceInventory(context.Background(), source, journals)
	if err != nil || got.Ledgers[1].Operations != recovery.MaxActiveOperations || got.Ledgers[1].Receipts != recovery.MaxActiveReceipts {
		t.Fatal("maximum complete inventory", err)
	}
}
