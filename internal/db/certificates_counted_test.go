package db

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func certificateCountedTestHistory(t *testing.T, h certificateHistory) certificateHistory {
	t.Helper()
	h.Counted = &certificateCountedHistory{}
	for _, o := range h.Operations {
		in, err := decodeCertificateCommandIntent(o)
		if err != nil {
			t.Fatal(err)
		}
		root, component := o.ID, "domain"
		if in.CapacityV2 != nil {
			root, component = in.CapacityV2.RootID, in.CapacityV2.Component
		}
		h.Counted.Charges = append(h.Counted.Charges, certificateCountedCharge{OperationID: o.ID, RootID: root, NodeID: o.ID, Kind: o.Kind, Component: component, IntentHash: hashBytes(o.Intent), ReceiptSlots: 2})
		if in.CapacityGraph != nil {
			g := in.CapacityGraph
			h.Counted.Reservations = append(h.Counted.Reservations, certificateCountedReservation{RootID: o.ID, Epoch: o.Epoch, ActorID: o.ActorID, Channel: g.Channel, Generation: int64(g.ChannelGeneration), GraphHash: hashBytes(certificateJSON(g)), TotalOperations: g.TotalOperations, TotalReceipts: g.TotalReceipts, ReservedOperations: g.TotalOperations, ReservedReceipts: g.TotalReceipts, State: "open"})
			h.Counted.Channels = append(h.Counted.Channels, certificateCountedChannel{ActorID: o.ActorID, Channel: g.Channel, Generation: int64(g.ChannelGeneration), RootID: o.ID, State: "open"})
		}
	}
	for i := range h.Counted.Reservations {
		for _, charge := range h.Counted.Charges {
			if charge.RootID == h.Counted.Reservations[i].RootID {
				h.Counted.Reservations[i].ReservedOperations--
				h.Counted.Reservations[i].ReservedReceipts -= 2
			}
		}
	}
	return h
}

func TestCertificateCountedInventoryRejectsLostCredit(t *testing.T) {
	for _, kind := range []string{"finalize", "reissue", "correct_name"} {
		t.Run(kind, func(t *testing.T) {
			f := certificateCapacityNodeTestFixture(t, 1, kind)
			h := certificateCountedTestHistory(t, f.history)
			if err := validateCertificateCountedHistory(h); err != nil {
				t.Fatal("original counted inventory", err)
			}
			for _, change := range []func(*certificateCountedHistory){
				func(h *certificateCountedHistory) { h.Charges = h.Charges[:len(h.Charges)-1] },
				func(h *certificateCountedHistory) { h.Charges = append(h.Charges, h.Charges[0]) },
				func(h *certificateCountedHistory) {
					h.Reservations[0].ReservedOperations--
					h.Reservations[0].ReservedReceipts -= 2
				},
				func(h *certificateCountedHistory) { h.Channels[0].Generation++ },
				func(h *certificateCountedHistory) { h.Charges[0].IntentHash[0] ^= 1 },
			} {
				altered := certificateCountedTestHistory(t, f.history)
				change(altered.Counted)
				if err := validateCertificateCountedHistory(altered); err == nil {
					t.Fatal("altered counted inventory accepted")
				}
			}
		})
	}
}

func TestCertificateTerminalCannotReleaseMissingWork(t *testing.T) {
	f := certificateCapacityNodeTestFixture(t, 1, "finalize")
	h := certificateHistory{Epoch: 1, Operations: []certificateOperation{f.root}}
	if _, err := certificateTerminalInventory(h, f.root, f.root.CreatedAt); !errors.Is(err, certificates.ErrConflict) {
		t.Fatal("missing live descendants treated as unused", err)
	}
	inventory, err := certificateTerminalInventory(h, f.root, f.root.AdmissionUntil)
	if err != nil || len(inventory.Unused) != 4 {
		t.Fatal("expired sealed obligations", len(inventory.Unused), err)
	}
	for _, unused := range inventory.Unused {
		if unused.Reason != "admission_elapsed" || unused.SourceID != f.root.ID {
			t.Fatal("unproven unused reason", unused)
		}
	}
}

func TestCertificateCountedReservationKeepsObligationIdentity(t *testing.T) {
	f := certificateCapacityNodeTestFixture(t, 1, "finalize")
	h := certificateHistory{Epoch: 1, Operations: []certificateOperation{f.root}}
	for _, id := range certificateCountedGraphIDs(f.graph) {
		incoming := certificateCapacityGraph{RootOperationID: uuid.NewString(), Nodes: []certificateCapacityNode{{OriginalID: id}}}
		if err := certificateCountedGraphAvailable(h, incoming); !errors.Is(err, certificates.ErrConflict) {
			t.Fatal("reserved identity admitted by another graph", id, err)
		}
	}
	incoming := certificateCapacityGraph{RootOperationID: uuid.NewString(), Nodes: []certificateCapacityNode{{OriginalID: uuid.NewString()}}}
	if err := certificateCountedGraphAvailable(h, incoming); err != nil {
		t.Fatal("disjoint graph denied", err)
	}
}

func newCertificateCountedFixture(t *testing.T) (liveTestFixture, *CertificateStore, certificates.CommandRequest, *certificateAttendanceDouble) {
	t.Helper()
	f, s, c, a := newCertificateFinalizationFixture(t)
	pay := NewPaymentStore(s.pool, s.accounts, &liveTestJournal{records: map[string]string{}}, PaymentOptions{})
	s.payments, f.store.payments = pay, pay
	s.counted = true
	raw := certificateCapacityBrowserCommand(f.session.Account.ID, c, 1)
	return f, s, certificates.CommandRequest{Change: c, Generation: 1, Body: raw.RequestBody}, a
}

func TestDisposableCertificateCountedReplayAndTerminals(t *testing.T) {
	f, s, c, _ := newCertificateCountedFixture(t)
	if _, err := s.Change(f.ctx, f.session, c.Change); err == nil {
		t.Fatal("production counted path accepted unbound command")
	}
	ready, err := s.CheckCountedReadiness(f.ctx)
	if err != nil || ready.ValidateFor(s) != nil || ready.Epoch() != 1 {
		t.Fatal("empty counted readiness", err)
	}
	head, err := s.CommandHead(f.ctx, f.session, "certificate-finalize")
	if err != nil || head.Generation != 1 || head.State != "initial" {
		t.Fatal("initial head", head, err)
	}
	first, err := s.ChangeCommand(f.ctx, f.session, c)
	if err != nil {
		t.Fatal("counted finalize", err)
	}
	replay, err := s.ChangeCommand(f.ctx, f.session, c)
	if err != nil || replay != first {
		t.Fatal("same key replay", replay, err)
	}
	changed := c
	changed.Body += " "
	if _, err = s.ChangeCommand(f.ctx, f.session, changed); err == nil {
		t.Fatal("raw envelope changed on replay")
	}
	var operations, reserved, charges int
	if err = f.owner.QueryRow(f.ctx, `SELECT (SELECT count(*) FROM app.certificate_operations),reserved_operations,(SELECT count(*) FROM app.certificate_capacity_charges) FROM app.certificate_capacity_reservations WHERE root_operation_id=$1`, c.Change.Key).Scan(&operations, &reserved, &charges); err != nil || operations != 1 || reserved != 3 || charges != 1 {
		t.Fatal("root capacity", operations, reserved, charges, err)
	}
	if err = s.ReconcileCertificates(f.ctx); err != nil {
		t.Fatal("unfinished root reconciliation", err)
	}
	head, err = s.CommandHead(f.ctx, f.session, "certificate-finalize")
	if err != nil || head.State != "open" {
		t.Fatal("unfinished root closed", head, err)
	}
	message, err := s.Next(f.ctx)
	if err != nil || message == nil {
		t.Fatal("dedicated read", err)
	}
	if _, err = s.ClaimWork(f.ctx, *message); err != nil {
		t.Fatal("dedicated claim", err)
	}
	if err = s.EvaluateTask(f.ctx, *message); err != nil {
		t.Fatal("sealed empty page", err)
	}
	if err = s.Archive(f.ctx, *message); err != nil {
		t.Fatal("archive page", err)
	}
	for n := 0; n < 2; n++ {
		if err = s.ReconcileCertificates(f.ctx); err != nil {
			t.Fatal("terminal reconciliation", n, err)
		}
	}
	head, err = s.CommandHead(f.ctx, f.session, "certificate-finalize")
	if err != nil || head.State != "fenced" || head.Generation != 2 {
		t.Fatal("fenced next generation", head, err)
	}
	if err = f.owner.QueryRow(f.ctx, `SELECT (SELECT count(*) FROM app.certificate_operations),reserved_operations,(SELECT count(*) FROM app.certificate_capacity_charges) FROM app.certificate_capacity_reservations WHERE root_operation_id=$1`, c.Change.Key).Scan(&operations, &reserved, &charges); err != nil || operations != 4 || reserved != 0 || charges != 4 {
		t.Fatal("settled capacity", operations, reserved, charges, err)
	}
	if _, err = s.CheckCountedReadiness(f.ctx); err != nil {
		t.Fatal("settled readiness", err)
	}
}

func TestDisposableCertificateCountedCrashReplay(t *testing.T) {
	for _, stage := range []string{"intent", "applied"} {
		t.Run(stage, func(t *testing.T) {
			f, s, c, _ := newCertificateCountedFixture(t)
			j := s.journal.(*liveTestJournal)
			j.fail = stage
			if _, err := s.ChangeCommand(f.ctx, f.session, c); err == nil {
				t.Fatal("missing journal succeeded")
			}
			j.fail = ""
			if _, err := s.ChangeCommand(f.ctx, f.session, c); err != nil {
				t.Fatal("same command crash replay", err)
			}
			var n, remaining int
			if err := f.owner.QueryRow(f.ctx, `SELECT (SELECT count(*) FROM app.certificate_capacity_charges),reserved_operations FROM app.certificate_capacity_reservations WHERE root_operation_id=$1`, c.Change.Key).Scan(&n, &remaining); err != nil || n != 1 || remaining != 3 {
				t.Fatal("replay charged twice", n, remaining, err)
			}
		})
	}
}

func TestDisposableCertificateAppliedSettlementKeepsOriginal(t *testing.T) {
	f, s, c, _ := newCertificateCountedFixture(t)
	j := s.journal.(*liveTestJournal)
	j.fail = "applied"
	if _, err := s.ChangeCommand(f.ctx, f.session, c); err == nil {
		t.Fatal("missing receipt succeeded")
	}
	original := certificateHistoricalWindow(t, f.ctx, f.owner, j, c.Change.Key)
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	for _, sql := range []string{"ALTER TABLE app.certificate_capacity_charges DISABLE TRIGGER certificate_capacity_charge_immutable"} {
		if _, err = tx.Exec(f.ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = tx.Exec(f.ctx, "UPDATE app.certificate_capacity_charges SET intent_hash=$2 WHERE operation_id=$1", original.ID, hashBytes(original.Intent)); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(f.ctx, "ALTER TABLE app.certificate_capacity_charges ENABLE TRIGGER certificate_capacity_charge_immutable"); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	j.fail = ""
	if err = s.ReconcileCertificates(f.ctx); err != nil {
		t.Fatal("expired applied settlement", err)
	}
	current, err := scanCertificateOperation(f.owner.QueryRow(f.ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", original.ID))
	if err != nil || current.State != "confirmed" || !bytes.Equal(current.Intent, original.Intent) || !bytes.Equal(current.Result, original.Result) {
		t.Fatal("applied original changed", err)
	}
	if _, err = s.ChangeCommand(f.ctx, f.session, c); err != nil {
		t.Fatal("settled replay", err)
	}
}

func TestDisposableCertificateCountedPreparedAbortReleasesOnlyUnused(t *testing.T) {
	f, s, c, _ := newCertificateCountedFixture(t)
	j := s.journal.(*liveTestJournal)
	j.fail = "intent"
	if _, err := s.ChangeCommand(f.ctx, f.session, c); err == nil {
		t.Fatal("missing intent succeeded")
	}
	original := certificateHistoricalWindow(t, f.ctx, f.owner, j, c.Change.Key)
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err = tx.Exec(f.ctx, "ALTER TABLE app.certificate_capacity_charges DISABLE TRIGGER certificate_capacity_charge_immutable"); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(f.ctx, "UPDATE app.certificate_capacity_charges SET intent_hash=$2 WHERE operation_id=$1", original.ID, hashBytes(original.Intent)); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(f.ctx, "ALTER TABLE app.certificate_capacity_charges ENABLE TRIGGER certificate_capacity_charge_immutable"); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	j.fail = "applied"
	if err = s.ReconcileCertificates(f.ctx); err == nil {
		t.Fatal("unproved abort released reservation")
	}
	var state string
	var reserved int
	if err = f.owner.QueryRow(f.ctx, "SELECT state,reserved_operations FROM app.certificate_capacity_reservations WHERE root_operation_id=$1", original.ID).Scan(&state, &reserved); err != nil || state != "open" || reserved != 3 {
		t.Fatal("unfinished abort credit", state, reserved, err)
	}
	j.fail = ""
	for n := 0; n < 2; n++ {
		if err = s.ReconcileCertificates(f.ctx); err != nil {
			t.Fatal("abort terminal recovery", err)
		}
	}
	if _, err = s.ChangeCommand(f.ctx, f.session, c); !errors.Is(err, certificates.ErrExhausted) {
		t.Fatal("aborted root replay", err)
	}
	if err = f.owner.QueryRow(f.ctx, "SELECT state,reserved_operations FROM app.certificate_capacity_reservations WHERE root_operation_id=$1", original.ID).Scan(&state, &reserved); err != nil || state != "fenced" || reserved != 0 {
		t.Fatal("settled abort credit", state, reserved, err)
	}
	var tasks, charges int
	if err = f.owner.QueryRow(f.ctx, "SELECT (SELECT count(*) FROM app.certificate_tasks),(SELECT count(*) FROM app.certificate_capacity_charges)").Scan(&tasks, &charges); err != nil || tasks != 0 || charges != 3 {
		t.Fatal("abort materialized work or lost charges", tasks, charges, err)
	}
	if _, err = s.CheckCountedReadiness(f.ctx); err != nil {
		t.Fatal("settled abort readiness", err)
	}
}

func TestDisposableCertificateCountedReadinessRejectsSchemaDrift(t *testing.T) {
	f, s, _, _ := newCertificateCountedFixture(t)
	if _, err := s.CheckCountedReadiness(f.ctx); err != nil {
		t.Fatal("baseline readiness", err)
	}
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err = tx.Exec(f.ctx, "ALTER TABLE app.certificate_capacity_charges DISABLE ROW LEVEL SECURITY"); err != nil {
		t.Fatal(err)
	}
	if _, err = certificateCountedSchemaAt(f.ctx, tx); err == nil {
		t.Fatal("disabled RLS accepted")
	}
	if err = tx.Rollback(f.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = s.CheckCountedReadiness(f.ctx); err != nil {
		t.Fatal("restored readiness", err)
	}
	for _, change := range []string{
		"ALTER TABLE app.certificate_operations DISABLE TRIGGER certificate_operation_immutable",
		"ALTER TABLE app.certificate_tasks DISABLE TRIGGER certificate_task_identity",
		"ALTER TABLE app.certificate_capacity_charges DISABLE TRIGGER certificate_capacity_charge_immutable",
		"ALTER TABLE app.certificate_capacity_reservations DROP CONSTRAINT certificate_capacity_reservations_total_operations_check; ALTER TABLE app.certificate_capacity_reservations ADD CONSTRAINT certificate_capacity_reservations_total_operations_check CHECK(true)",
		"DROP TRIGGER certificate_capacity_charge_immutable ON app.certificate_capacity_charges; CREATE TRIGGER certificate_capacity_charge_immutable BEFORE UPDATE OR DELETE ON app.certificate_capacity_charges FOR EACH ROW EXECUTE FUNCTION app.protect_certificate_command_channel()",
		"ALTER POLICY certificate_backend ON app.certificate_capacity_charges TO PUBLIC",
		"GRANT UPDATE ON app.certificate_capacity_charges TO lawyerbano_runtime",
		"GRANT UPDATE(graph_hash) ON app.certificate_capacity_reservations TO lawyerbano_runtime",
		"GRANT SELECT ON app.certificate_capacity_charges TO PUBLIC",
		"CREATE OR REPLACE FUNCTION app.immutable_catalog_version() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $$ BEGIN RETURN NEW; END $$",
		"ALTER FUNCTION app.read_job() SET search_path=public",
		"GRANT EXECUTE ON FUNCTION app.read_job() TO PUBLIC",
		"REVOKE EXECUTE ON FUNCTION app.peek_certificate_job(bigint) FROM lawyerbano_runtime",
	} {
		tx, err = f.owner.Begin(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(f.ctx, change); err != nil {
			t.Fatal(err)
		}
		if _, err = certificateCountedSchemaAt(f.ctx, tx); err == nil {
			t.Fatal("weakened counted schema accepted", change)
		}
		if err = tx.Rollback(f.ctx); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=true"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.CheckCountedReadiness(f.ctx); err == nil {
		t.Fatal("held recovery accepted")
	}
}

func TestDisposableCertificateAppliedSettlementCurrentAuthority(t *testing.T) {
	f, s, c, a := newCertificateCountedFixture(t)
	j := s.journal.(*liveTestJournal)
	j.fail = "applied"
	if _, err := s.ChangeCommand(f.ctx, f.session, c); err == nil {
		t.Fatal("missing receipt succeeded")
	}
	j.fail = ""
	records := 0
	j.record = func(recovery.Evidence) { records++ }
	a.current = false
	if err := s.ReconcileCertificates(f.ctx); err == nil {
		t.Fatal("stale attendance permitted applied settlement")
	}
	a.current = true
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", f.session.Account.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileCertificates(f.ctx); err == nil {
		t.Fatal("blocked actor permitted applied settlement")
	}
	if records != 0 {
		t.Fatal("denied authority published journal evidence", records)
	}
	var state string
	if err := f.owner.QueryRow(f.ctx, "SELECT state FROM app.certificate_operations WHERE id=$1", c.Change.Key).Scan(&state); err != nil || state != "applied" {
		t.Fatal("denied settlement changed outcome", state, err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=false WHERE id=$1", f.session.Account.ID); err != nil {
		t.Fatal(err)
	}
	j.record = func(e recovery.Evidence) {
		records++
		if e.Stage == "intent" {
			a.current = false
		}
	}
	if err := s.ReconcileCertificates(f.ctx); err == nil || records != 1 {
		t.Fatal("authority loss between journal stages published receipt", records, err)
	}
	a.current = true
	j.record = func(recovery.Evidence) { records++ }
	if err := s.ReconcileCertificates(f.ctx); err != nil {
		t.Fatal("current applied settlement", err)
	}
	if records < 2 {
		t.Fatal("current settlement omitted original evidence", records)
	}
}

func TestDisposableCertificateCountedMissingTaskCannotRelease(t *testing.T) {
	f, s, c, _ := newCertificateCountedFixture(t)
	if _, err := s.ChangeCommand(f.ctx, f.session, c); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CheckCountedReadiness(f.ctx); err != nil {
		t.Fatal("active complete task inventory", err)
	}
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err = tx.Exec(f.ctx, "ALTER TABLE app.certificate_tasks DISABLE TRIGGER certificate_task_identity"); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(f.ctx, "DELETE FROM app.certificate_tasks WHERE id=$1", c.Change.Key); err != nil {
		t.Fatal(err)
	}
	h, err := certificateHistoryAt(f.ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.checkCertificateTaskInventoryAt(f.ctx, tx, h, h.Operations[0], false); !errors.Is(err, certificates.ErrRecovery) {
		t.Fatal("missing promised task accepted", err)
	}
	if err = s.checkCertificateTerminalTasksAt(f.ctx, tx, h, h.Operations[0]); !errors.Is(err, certificates.ErrRecovery) {
		t.Fatal("missing promised task released", err)
	}
	if err = tx.Rollback(f.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = s.CheckCountedReadiness(f.ctx); err != nil {
		t.Fatal("restored task projection", err)
	}
}

func TestDisposableCertificateCountedReadinessIncludesLegacyCapacity(t *testing.T) {
	f, s, c, _ := newCertificateFinalizationFixture(t)
	if _, err := s.Change(f.ctx, f.session, c); err != nil {
		t.Fatal(err)
	}
	pay := NewPaymentStore(s.pool, s.accounts, &liveTestJournal{records: map[string]string{}}, PaymentOptions{})
	s.payments = pay
	s.counted = true
	if _, err := s.proof(f.ctx, "", ""); err != nil {
		t.Fatal("retained legacy original", err)
	}
	if _, err := s.CheckCountedReadiness(f.ctx); err == nil {
		t.Fatal("legacy runnable task admitted without reservation")
	}
	err := withCertificateTxErr(f.ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		h, err := certificateHistoryAt(ctx, tx)
		if err != nil {
			return err
		}
		if len(h.Operations) != 1 || len(h.Counted.Charges) != 0 {
			return certificates.ErrRecovery
		}
		return validateCertificateCountedHistory(h)
	})
	if err != nil {
		t.Fatal("legacy counted occupied slot", err)
	}
}

func TestDisposableCertificateCountedLearnerLifecycle(t *testing.T) {
	for _, qualifying := range []bool{true, false} {
		name := "qualifying"
		if !qualifying {
			name = "ineligible"
		}
		t.Run(name, func(t *testing.T) {
			f := newCertificateLifecycleFixture(t)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			t.Cleanup(cancel)
			f.ctx = ctx
			f.cert.counted = true
			if !qualifying {
				ref := f.attendance.refs[f.order][0]
				ref.Status, ref.AttendedMS = attendance.Absent, 0
				f.attendance.refs[f.order] = []attendance.FinalAttendanceRef{ref}
			}
			change := func(c certificates.Change) certificates.Receipt {
				t.Helper()
				channel := "certificate-family"
				if c.Kind == "finalize" {
					channel = "certificate-finalize"
				}
				head, err := f.cert.CommandHead(f.ctx, f.session, channel)
				if err != nil {
					t.Fatal("command generation", err)
				}
				envelope := certificateCapacityBrowserCommand(f.session.Account.ID, c, uint64(head.Generation))
				request := certificates.CommandRequest{Change: c, Generation: head.Generation, Body: envelope.RequestBody}
				receipt, err := f.cert.ChangeCommand(f.ctx, f.session, request)
				if err != nil {
					t.Fatal("counted change", c.Kind, err)
				}
				if again, err := f.cert.ChangeCommand(f.ctx, f.session, request); err != nil || again != receipt {
					t.Fatal("counted replay", c.Kind, again, err)
				}
				return receipt
			}
			close := func(root string, wantOperations int) {
				t.Helper()
				for n := 0; n < 2; n++ {
					if err := f.cert.ReconcileCertificates(f.ctx); err != nil {
						t.Fatal("command terminal", err)
					}
				}
				var state string
				var reserved, charged int
				if err := f.owner.QueryRow(f.ctx, `SELECT state,reserved_operations,(SELECT count(*) FROM app.certificate_capacity_charges c WHERE c.root_operation_id=r.root_operation_id) FROM app.certificate_capacity_reservations r WHERE root_operation_id=$1`, root).Scan(&state, &reserved, &charged); err != nil || state != "fenced" || reserved != 0 || charged != wantOperations {
					t.Fatal("settled graph", state, reserved, charged, err)
				}
				if _, err := f.cert.CheckCountedReadiness(f.ctx); err != nil {
					t.Fatal("nonempty counted readiness", err)
				}
			}
			render := func(evaluation string) {
				t.Helper()
				var task string
				if err := f.owner.QueryRow(f.ctx, "SELECT id FROM app.certificate_tasks WHERE source_operation=$1 AND kind='certificate_render'", certificateTaskID(evaluation, "operation", "evaluate")).Scan(&task); err != nil {
					t.Fatal("allocated render task", err)
				}
				f.run(t, task)
			}
			change(f.finalization)
			f.run(t, f.finalization.Key)
			evaluation := certificateTaskID(f.finalization.Key, "enrollment", f.order)
			f.run(t, evaluation)
			if !qualifying {
				close(f.finalization.Key, 5)
				if f.renderer.calls != 0 || len(f.objects.bodies) != 0 {
					t.Fatal("ineligible branch rendered")
				}
				return
			}
			render(evaluation)
			close(f.finalization.Key, 7)
			page, err := f.cert.List(f.ctx, f.student, certificates.Query{Limit: 20})
			if err != nil || len(page.Items) != 1 || page.Items[0].Status != "valid" {
				t.Fatal("counted issue", page, err)
			}
			issued := page.Items[0]
			original := map[string][]byte{}
			for key, body := range f.objects.bodies {
				original[key] = bytes.Clone(body)
			}
			revoke := certificates.Change{Key: uuid.NewString(), Kind: "revoke", BatchID: f.batch, FamilyID: issued.FamilyID, ExpectedRevision: issued.ExpectedRevision, Reason: "TEST ONLY counted revoke", SourceRef: "TEST ONLY source"}
			receipt := change(revoke)
			close(revoke.Key, 3)
			for _, kind := range []string{"reissue", "correct_name"} {
				c := certificates.Change{Key: uuid.NewString(), Kind: kind, BatchID: f.batch, FamilyID: issued.FamilyID, ExpectedRevision: receipt.Revision, Reason: "TEST ONLY counted replacement", SourceRef: "TEST ONLY source"}
				if kind == "correct_name" {
					c.Name = "TEST ONLY Corrected Name"
				}
				change(c)
				evaluation = certificateTaskID(c.Key, "replacement", issued.FamilyID)
				f.run(t, evaluation)
				render(evaluation)
				close(c.Key, 6)
				page, err = f.cert.List(f.ctx, f.student, certificates.Query{Limit: 20})
				if err != nil {
					t.Fatal("replacement list", err)
				}
				valid := 0
				for _, cert := range page.Items {
					if cert.Status != "valid" {
						continue
					}
					valid++
					if kind == "correct_name" && cert.Name != c.Name {
						t.Fatal("corrected name missing", cert.Name)
					}
					receipt.Revision = cert.ExpectedRevision
				}
				if valid != 1 {
					t.Fatal("replacement authority", valid)
				}
			}
			for key, body := range original {
				if !bytes.Equal(body, f.objects.bodies[key]) {
					t.Fatal("original artifact mutated")
				}
			}
			if f.renderer.calls != 3 {
				t.Fatal("render count", f.renderer.calls)
			}
		})
	}
}
