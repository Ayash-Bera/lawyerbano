package recovery

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// These ports are proof fixtures, not production ledger or registration adapters.
type restoreContractPorts struct {
	want     RestoreContract
	calls    []string
	fault    int
	err      error
	callback func(context.Context, RestoreAuthorization)
}

func (p *restoreContractPorts) check(ctx context.Context, a RestoreAuthorization, name string) error {
	p.calls = append(p.calls, name)
	if !reflect.DeepEqual(a.Contract, p.want) || a.Control.Head != p.want.Hold || a.Control.Event.Operator != "local-operator" {
		return ErrConflict
	}
	if p.callback != nil {
		p.callback(ctx, a)
	}
	if p.fault == len(p.calls) {
		return p.err
	}
	return nil
}

func (p *restoreContractPorts) CheckRestoreRegistration(ctx context.Context, a RestoreAuthorization) error {
	return p.check(ctx, a, "registration")
}

func (p *restoreContractPorts) VerifyRestoreCheckpoint(ctx context.Context, a RestoreAuthorization) error {
	return p.check(ctx, a, "checkpoint")
}

func (p *restoreContractPorts) VerifyRestoreLedger(ctx context.Context, a RestoreAuthorization, ledger RestoreLedgerSnapshot) error {
	if !slices.Contains(p.want.Ledgers, ledger) {
		return ErrConflict
	}
	return p.check(ctx, a, string(ledger.Ledger))
}

func restoreContractFixture(t *testing.T) (*ControlVerifier, *recoveryObjects, RestoreContract, *restoreContractPorts, *ControlOperator, ControlEvent) {
	t.Helper()
	o, v, objects, event := controlFixture(t)
	event.StartedAt = time.Now().UTC().Add(-time.Second)
	event.Deadline = event.StartedAt.Add(OperationBudget)
	event.Target = "drill-35141b30-cb40-4112-8bb3-9d25b6df2b1b"
	event.CheckpointID = "423ebf50-be99-44d6-934c-ec3b5af2d39e"
	event.CheckpointDigest = DigestBytes([]byte("fixture authenticated checkpoint"))
	head, err := o.Advance(context.Background(), event, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	r := RestoreContract{Version: 1, Binding: event.Binding, OperationID: event.OperationID,
		Checkpoint: CheckpointRef{event.CheckpointID, event.CheckpointDigest}, Target: event.Target,
		Hold: head, Phase: "restored_held", SourceEpoch: 7, SchemaDigest: DigestBytes([]byte("fixture schema")),
		Quarantine: []QuarantinedRecord{{Source: "jobs", Key: "job-1", Digest: DigestBytes([]byte("fixture job")), Classification: "restored_job"}}}
	for _, ledger := range []RestoreLedger{RestoreSecurity, RestoreFinance, RestoreLive, RestoreCertificate} {
		r.Ledgers = append(r.Ledgers, RestoreLedgerSnapshot{Ledger: ledger, Epoch: 7, Revision: 3, Operations: 2, Receipts: 4,
			ReservedOperations: 1, ReservedReceipts: 2, InventoryDigest: DigestBytes([]byte("fixture complete " + ledger))})
	}
	p := &restoreContractPorts{want: cloneRestoreAuthorization(RestoreAuthorization{Contract: r}).Contract}
	return v, objects, r, p, o, event
}

func TestRestoreContractFourLedgerFixture(t *testing.T) {
	v, _, r, ports, _, event := restoreContractFixture(t)
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(time.Minute))
	defer cancel()
	wantDeadline, _ := ctx.Deadline()
	ports.callback = func(call context.Context, a RestoreAuthorization) {
		deadline, ok := call.Deadline()
		if !ok || !deadline.Equal(wantDeadline) || !deadline.Before(event.Deadline) {
			t.Fatal("original minimum deadline not retained")
		}
		if !slices.Equal(a.Control.Event.Scopes, []Domain{Security, Finance, Live}) {
			t.Fatal("legacy signed scopes changed")
		}
	}
	if err := CheckRestoreContract(ctx, v, ports, ports, r); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ports.calls, []string{"registration", "checkpoint", "security", "finance", "live", "certificate", "registration"}) {
		t.Fatalf("incomplete proof checks: %v", ports.calls)
	}
	if r.Ledgers[3].ReservedOperations != 1 || r.Ledgers[3].ReservedReceipts != 2 || r.Phase != "restored_held" {
		t.Fatal("held obligations changed")
	}
}

func TestRestoreContractClosedShapes(t *testing.T) {
	mutations := map[string]func(*RestoreContract){
		"version":          func(r *RestoreContract) { r.Version++ },
		"active":           func(r *RestoreContract) { r.Phase = "active" },
		"unknown":          func(r *RestoreContract) { r.Phase = "future" },
		"operation":        func(r *RestoreContract) { r.OperationID = "" },
		"target":           func(r *RestoreContract) { r.Target = "production" },
		"hold":             func(r *RestoreContract) { r.Hold.Generation = 0 },
		"schema":           func(r *RestoreContract) { r.SchemaDigest = "bad" },
		"missing_ledger":   func(r *RestoreContract) { r.Ledgers = r.Ledgers[:3] },
		"duplicate_ledger": func(r *RestoreContract) { r.Ledgers[3] = r.Ledgers[2] },
		"unknown_ledger":   func(r *RestoreContract) { r.Ledgers[3].Ledger = "other" },
		"epoch":            func(r *RestoreContract) { r.Ledgers[3].Epoch++ },
		"revision":         func(r *RestoreContract) { r.Ledgers[3].Revision = 0 },
		"digest":           func(r *RestoreContract) { r.Ledgers[3].InventoryDigest = strings.Repeat("A", 64) },
		"negative":         func(r *RestoreContract) { r.Ledgers[3].Operations = -1 },
		"operations":       func(r *RestoreContract) { r.Ledgers[3].Operations = MaxActiveOperations + 1 },
		"receipt":          func(r *RestoreContract) { r.Ledgers[3].Receipts-- },
		"reservation":      func(r *RestoreContract) { r.Ledgers[3].ReservedOperations = MaxActiveOperations },
		"reserved_receipt": func(r *RestoreContract) { r.Ledgers[3].ReservedReceipts-- },
		"queue_nil":        func(r *RestoreContract) { r.Quarantine = nil },
		"queue_overflow":   func(r *RestoreContract) { r.Quarantine = make([]QuarantinedRecord, MaxRetentionObjects+1) },
		"queue_duplicate":  func(r *RestoreContract) { r.Quarantine = append(r.Quarantine, r.Quarantine[0]) },
		"queue_unknown":    func(r *RestoreContract) { r.Quarantine[0].Classification = "dispatchable" },
		"queue_key":        func(r *RestoreContract) { r.Quarantine[0].Key = strings.Repeat("x", 257) },
		"queue_digest":     func(r *RestoreContract) { r.Quarantine[0].Digest = "" },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			v, _, r, ports, _, _ := restoreContractFixture(t)
			bad := cloneRestoreAuthorization(RestoreAuthorization{Contract: r}).Contract
			mutate(&bad)
			if err := CheckRestoreContract(context.Background(), v, ports, ports, bad); !errors.Is(err, ErrHeld) || len(ports.calls) != 0 {
				t.Fatalf("shape refusal: %v, calls %v", err, ports.calls)
			}
			if err := CheckRestoreContract(context.Background(), v, ports, ports, r); err != nil {
				t.Fatalf("restored positive: %v", err)
			}
		})
	}
}

func TestRestoreContractEveryProofFaultAndSubstitution(t *testing.T) {
	for position := 1; position <= 7; position++ {
		t.Run(fmt.Sprint(position), func(t *testing.T) {
			v, _, r, ports, _, _ := restoreContractFixture(t)
			fault := errors.New("fixture evidence missing")
			ports.fault, ports.err = position, fault
			if err := CheckRestoreContract(context.Background(), v, ports, ports, r); !errors.Is(err, ErrHeld) || !errors.Is(err, fault) || len(ports.calls) != position {
				t.Fatalf("fault was not retained: %v, calls %v", err, ports.calls)
			}
			ports.fault, ports.calls = 0, nil
			if err := CheckRestoreContract(context.Background(), v, ports, ports, r); err != nil {
				t.Fatalf("restored positive: %v", err)
			}
		})
	}
	for _, name := range []string{"checkpoint", "schema", "certificate_inventory", "quarantine"} {
		t.Run(name, func(t *testing.T) {
			v, _, r, ports, _, _ := restoreContractFixture(t)
			switch name {
			case "checkpoint":
				r.Checkpoint.Digest = DigestBytes([]byte("substitution"))
			case "schema":
				r.SchemaDigest = DigestBytes([]byte("substitution"))
			case "certificate_inventory":
				r.Ledgers[3].InventoryDigest = DigestBytes([]byte("substitution"))
			case "quarantine":
				r.Quarantine[0].Digest = DigestBytes([]byte("substitution"))
			}
			if err := CheckRestoreContract(context.Background(), v, ports, ports, r); !errors.Is(err, ErrHeld) {
				t.Fatalf("substitution accepted: %v", err)
			}
		})
	}
}

func TestRestoreContractCopiesAndSignedHold(t *testing.T) {
	v, objects, r, ports, _, _ := restoreContractFixture(t)
	ports.callback = func(_ context.Context, a RestoreAuthorization) {
		a.Contract.Ledgers[0].InventoryDigest = "changed"
		a.Contract.Quarantine[0].Key = "changed"
		a.Control.Event.Scopes[0] = "changed"
		r.Ledgers[0].InventoryDigest = "caller changed after entry"
		r.Quarantine[0].Key = "caller changed after entry"
	}
	if err := CheckRestoreContract(context.Background(), v, ports, ports, r); err != nil {
		t.Fatal(err)
	}
	ports.callback = nil
	r = cloneRestoreAuthorization(RestoreAuthorization{Contract: ports.want}).Contract
	head := slices.Clone(objects.data[controlHeadKey])
	objects.data[controlHeadKey] = append(slices.Clone(head), ' ')
	if err := CheckRestoreContract(context.Background(), v, ports, ports, r); !errors.Is(err, ErrHeld) {
		t.Fatal("altered signed hold accepted")
	}
	objects.data[controlHeadKey] = head
	if err := CheckRestoreContract(context.Background(), v, ports, ports, r); err != nil {
		t.Fatalf("restored hold: %v", err)
	}
}

func TestRestoreContractWaitCancellationAndHeadChange(t *testing.T) {
	for _, mode := range []string{"cancel", "hold_change"} {
		t.Run(mode, func(t *testing.T) {
			v, objects, r, ports, _, _ := restoreContractFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ports.callback = func(_ context.Context, _ RestoreAuthorization) {
				if len(ports.calls) != 7 {
					return
				}
				if mode == "cancel" {
					cancel()
				} else {
					objects.data[controlHeadKey] = []byte("{}")
				}
			}
			if err := CheckRestoreContract(ctx, v, ports, ports, r); !errors.Is(err, ErrHeld) || len(ports.calls) != 7 {
				t.Fatalf("late refusal missed: %v", err)
			}
		})
	}
	v, _, r, ports, operator, event := restoreContractFixture(t)
	event.OperationID = "ed6079bb-ee98-4ab4-a98a-c433c7be1408"
	event.Generation, event.Previous = 2, r.Hold.Digest
	event.StartedAt = time.Now().UTC().Add(-OperationBudget + 150*time.Millisecond)
	event.Deadline = event.StartedAt.Add(OperationBudget)
	head, err := operator.Advance(context.Background(), event, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	r.OperationID, r.Hold = event.OperationID, head
	ports.want = cloneRestoreAuthorization(RestoreAuthorization{Contract: r}).Contract
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ports.callback = func(call context.Context, _ RestoreAuthorization) {
		deadline, ok := call.Deadline()
		if !ok || !deadline.Equal(event.Deadline) || !time.Now().Before(deadline) {
			t.Fatal("expiry boundary not reached live")
		}
		<-call.Done()
	}
	if err = CheckRestoreContract(ctx, v, ports, ports, r); !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, ErrHeld) || len(ports.calls) != 1 || ctx.Err() != nil {
		t.Fatalf("original hold expiry not retained: %v, calls %v", err, ports.calls)
	}
}

func TestRestoreContractBoundsAndMissingPorts(t *testing.T) {
	v, _, r, ports, _, _ := restoreContractFixture(t)
	for i := range r.Ledgers {
		r.Ledgers[i].Operations, r.Ledgers[i].Receipts, r.Ledgers[i].ReservedOperations, r.Ledgers[i].ReservedReceipts = 499, 998, 1, 2
	}
	r.Quarantine = make([]QuarantinedRecord, MaxRetentionObjects)
	for i := range r.Quarantine {
		r.Quarantine[i] = QuarantinedRecord{Source: "jobs", Key: fmt.Sprintf("%04d", i), Digest: DigestBytes([]byte(fmt.Sprint(i))), Classification: "unknown_effect"}
	}
	ports.want = cloneRestoreAuthorization(RestoreAuthorization{Contract: r}).Contract
	if err := CheckRestoreContract(context.Background(), v, ports, ports, r); err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{
		CheckRestoreContract(nil, v, ports, ports, r),
		CheckRestoreContract(context.Background(), nil, ports, ports, r),
		CheckRestoreContract(context.Background(), v, nil, ports, r),
		CheckRestoreContract(context.Background(), v, ports, nil, r),
	} {
		if !errors.Is(err, ErrHeld) {
			t.Fatalf("missing prerequisite accepted: %v", err)
		}
	}
}
