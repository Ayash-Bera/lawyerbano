package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func certificateCapacityBrowserCommand(actor string, change certificates.Change, generation uint64) *recovery.CertificateCommandRequestV2 {
	body := map[string]any{"expected_revision": change.ExpectedRevision}
	channel := recovery.CertificateFamily
	if change.Kind == "finalize" {
		channel = recovery.CertificateFinalize
		body["curriculum_sha256"], body["completion_date"] = change.CurriculumSHA256, change.CompletionDate
	} else {
		body["reason"], body["source_ref"] = change.Reason, change.SourceRef
		if change.Kind == "correct_name" {
			body["name"] = change.Name
		}
	}
	raw := string(certificateJSON(body))
	return &recovery.CertificateCommandRequestV2{Version: 2, ActorID: actor, Channel: channel, OperationID: change.Key, BatchID: change.BatchID, FamilyID: change.FamilyID, Kind: change.Kind, ChannelGeneration: int64(generation), RequestSHA256: certificateHash([]byte(raw)), RequestBody: raw}
}

func certificateCommandIntentFixture(t *testing.T, kind string) certificateOperation {
	t.Helper()
	input := certificateGraphFixture(1)
	if kind != "finalize" {
		input.FinalizationID = "60000000-0000-4000-8000-000000000001"
		input.Change = certificates.Change{Key: input.Change.Key, Kind: kind, BatchID: input.Change.BatchID, FamilyID: certificateTaskID(input.Enrollments[0].ID, "family", certificates.CertificateType), ExpectedRevision: 3, Reason: "TEST ONLY", SourceRef: "TEST ONLY"}
		if kind == "correct_name" {
			input.Change.Name = "TEST ONLY name"
		}
	}
	g, err := buildCertificateCapacityGraph(input)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 2, 0, 0, 0, 123000, time.UTC)
	var candidate any = certificates.FinalizationSnapshot{ID: input.Change.Key, BatchID: input.Change.BatchID, ActorID: input.ActorID, AuthorityRevision: 1, Revision: input.Change.ExpectedRevision + 1, CurriculumSHA256: input.Change.CurriculumSHA256, CompletionDate: input.Change.CompletionDate}
	resource := input.Change.Key
	if kind != "finalize" {
		status := "valid"
		if kind == "reissue" {
			status = "revoked"
		}
		candidate = certificateCorrection{FamilyID: input.Change.FamilyID, IssueID: input.Change.BatchID, FinalizationID: input.FinalizationID, StudentID: input.Enrollments[0].StudentID, Revision: input.Change.ExpectedRevision, Status: status}
		resource = input.Change.FamilyID
	}
	in := certificateIntent{Epoch: 1, ID: input.Change.Key, Kind: kind, ActorID: input.ActorID, BatchID: input.Change.BatchID, Authority: live.Authority{AccountID: input.ActorID, Issuer: "TEST ONLY", Subject: "TEST ONLY"}, Request: certificateJSON(input.Change), Candidate: certificateJSON(candidate), CreatedAt: now, AdmittedAt: now, AdmissionUntil: now.Add(certificates.AdmissionLifetime), PreparedUntil: now.Add(certificates.PreparedLifetime), CapacityGraph: &g}
	in.Command = certificateCapacityBrowserCommand(input.ActorID, input.Change, input.ChannelGeneration)
	in.RequestSHA256 = certificateHash(in.Request)
	o := certificateOperation{ID: in.ID, Kind: kind, ActorID: in.ActorID, BatchID: in.BatchID, Epoch: in.Epoch, State: "confirmed", Hash: hashBytes(in.Request), Intent: certificateJSON(in), CreatedAt: now, AdmittedAt: now, AdmissionUntil: in.AdmissionUntil, PreparedUntil: in.PreparedUntil}
	o.Result = certificateJSON(certificateResult{Receipt: certificates.Receipt{OperationID: o.ID, ResourceID: resource, Revision: input.Change.ExpectedRevision + 1, State: "confirmed"}, Data: in.Candidate})
	return o
}

func TestCertificateCapacityOriginalIntent(t *testing.T) {
	for _, kind := range []string{"finalize", "revoke", "reissue", "correct_name"} {
		t.Run(kind, func(t *testing.T) {
			o := certificateCommandIntentFixture(t, kind)
			in, err := decodeCertificateCommandIntent(o)
			if err != nil {
				t.Fatal("original root", err)
			}
			g, err := decodeConfirmedCertificateCommandGraph(o)
			if err != nil || g.RootOperationID != o.ID || !bytes.Equal(certificateJSON(g), certificateJSON(in.CapacityGraph)) {
				t.Fatal("confirmed original", err)
			}
			for name, mutate := range map[string]func(*certificateOperation, *certificateIntent){
				"actor":         func(o *certificateOperation, _ *certificateIntent) { o.ActorID = o.BatchID },
				"source epoch":  func(o *certificateOperation, _ *certificateIntent) { o.Epoch++ },
				"request hash":  func(o *certificateOperation, _ *certificateIntent) { o.Hash = hashBytes([]byte("other")) },
				"original time": func(o *certificateOperation, _ *certificateIntent) { o.AdmittedAt = o.AdmittedAt.Add(time.Microsecond) },
				"unknown state": func(o *certificateOperation, _ *certificateIntent) { o.State = "unknown" },
				"graph actor":   func(_ *certificateOperation, i *certificateIntent) { i.CapacityGraph.ActorID = i.BatchID },
				"graph member": func(_ *certificateOperation, i *certificateIntent) {
					i.CapacityGraph.Enrollments[0].CaptureSHA256 = strings.Repeat("c", 64)
				},
				"graph credit": func(_ *certificateOperation, i *certificateIntent) { i.CapacityGraph.TotalOperations-- },
				"root task":    func(o *certificateOperation, i *certificateIntent) { o.TaskID = o.ID; i.TaskID = o.ID },
				"mixed": func(_ *certificateOperation, i *certificateIntent) {
					i.CapacityV2 = &certificateCommandCapacityReference{}
				},
				"no capacity":          func(_ *certificateOperation, i *certificateIntent) { i.CapacityGraph = nil },
				"no original command":  func(_ *certificateOperation, i *certificateIntent) { i.Command = nil },
				"original actor":       func(_ *certificateOperation, i *certificateIntent) { i.Command.ActorID = i.BatchID },
				"original key":         func(_ *certificateOperation, i *certificateIntent) { i.Command.OperationID = i.BatchID },
				"original batch":       func(_ *certificateOperation, i *certificateIntent) { i.Command.BatchID = i.ActorID },
				"original path family": func(_ *certificateOperation, i *certificateIntent) { i.Command.FamilyID = i.ID },
				"original generation":  func(_ *certificateOperation, i *certificateIntent) { i.Command.ChannelGeneration++ },
				"original raw body":    func(_ *certificateOperation, i *certificateIntent) { i.Command.RequestBody += " " },
				"different original body": func(_ *certificateOperation, i *certificateIntent) {
					i.Command.RequestBody = `{"expected_revision":5}`
					i.Command.RequestSHA256 = certificateHash([]byte(i.Command.RequestBody))
				},
				"candidate": func(_ *certificateOperation, i *certificateIntent) { i.Candidate = []byte(`{}`) },
			} {
				t.Run(name, func(t *testing.T) {
					changed := certificateCommandIntentFixture(t, kind)
					var intent certificateIntent
					if certificateDecode(changed.Intent, &intent) != nil {
						t.Fatal("fixture")
					}
					mutate(&changed, &intent)
					changed.Intent = certificateJSON(intent)
					if _, err := decodeCertificateCommandIntent(changed); err == nil {
						t.Fatal("changed original accepted")
					}
					if _, err := decodeConfirmedCertificateCommandGraph(o); err != nil {
						t.Fatal("restored original", err)
					}
				})
			}
			for _, state := range []string{"prepared", "applied"} {
				pending := o
				pending.State = state
				if state == "prepared" {
					pending.Result = nil
				}
				if _, err := decodeCertificateCommandIntent(pending); err != nil {
					t.Fatal("retained pending root", err)
				}
				if _, err := decodeConfirmedCertificateCommandGraph(pending); err == nil {
					t.Fatal("pending root supplies accepted graph")
				}
			}
			rejected := o
			var rejectedResult certificateResult
			if certificateDecode(o.Result, &rejectedResult) != nil {
				t.Fatal("original result")
			}
			rejectedResult.Error = "operation_aborted"
			rejectedResult.Receipt.State = "rejected"
			rejected.Result = certificateJSON(rejectedResult)
			if _, err := decodeCertificateCommandIntent(rejected); err != nil {
				t.Fatal("retained original rejection", err)
			}
			if _, err := decodeConfirmedCertificateCommandGraph(rejected); err == nil {
				t.Fatal("rejected original supplies accepted graph")
			}
			for _, field := range []string{"resource", "revision"} {
				changed := rejected
				result := rejectedResult
				if field == "resource" {
					result.Receipt.ResourceID = o.ActorID
				} else {
					result.Receipt.Revision++
				}
				changed.Result = certificateJSON(result)
				if _, err := decodeCertificateCommandIntent(changed); err == nil {
					t.Fatal("unassociated rejection", field)
				}
				if _, err := decodeCertificateCommandIntent(rejected); err != nil {
					t.Fatal("restored original rejection", err)
				}
			}
			for _, field := range []string{"operation", "resource", "revision", "error", "data", "state"} {
				changed := o
				var result certificateResult
				if certificateDecode(o.Result, &result) != nil {
					t.Fatal("result")
				}
				switch field {
				case "operation":
					result.Receipt.OperationID = o.BatchID
				case "resource":
					result.Receipt.ResourceID = o.ActorID
				case "revision":
					result.Receipt.Revision++
				case "error":
					result.Error = "operation_aborted"
				case "data":
					result.Data = []byte(`{}`)
				case "state":
					result.Receipt.State = "rejected"
				}
				changed.Result = certificateJSON(result)
				if _, err := decodeConfirmedCertificateCommandGraph(changed); err == nil {
					t.Fatal("unassociated accepted result", field)
				}
			}
			if _, err := decodeConfirmedCertificateCommandGraph(o); err != nil {
				t.Fatal("restored accepted original", err)
			}
		})
	}
}

func TestCertificateCapacityCanonicalAndLegacyBytes(t *testing.T) {
	o := certificateCommandIntentFixture(t, "finalize")
	var in certificateIntent
	if certificateDecode(o.Intent, &in) != nil {
		t.Fatal("fixture")
	}
	in.CapacityGraph = nil
	in.Command = nil
	legacy := certificateJSON(in)
	// This explicit previous schema detects accidental additions to old serialized intents.
	previous := struct {
		Epoch          int64           `json:"epoch"`
		ID             string          `json:"operation_id"`
		Kind           string          `json:"kind"`
		ActorID        string          `json:"actor_id"`
		BatchID        string          `json:"batch_id"`
		TaskID         string          `json:"task_id,omitempty"`
		RequestSHA256  string          `json:"request_sha256"`
		Authority      live.Authority  `json:"authority"`
		Request        json.RawMessage `json:"request"`
		Candidate      json.RawMessage `json:"candidate"`
		CreatedAt      time.Time       `json:"created_at"`
		AdmittedAt     time.Time       `json:"admitted_at"`
		AdmissionUntil time.Time       `json:"admission_until"`
		PreparedUntil  time.Time       `json:"prepared_until"`
	}{in.Epoch, in.ID, in.Kind, in.ActorID, in.BatchID, in.TaskID, in.RequestSHA256, in.Authority, in.Request, in.Candidate, in.CreatedAt, in.AdmittedAt, in.AdmissionUntil, in.PreparedUntil}
	if !bytes.Equal(legacy, certificateJSON(previous)) || !bytes.Equal(hashBytes(in.Request), o.Hash) {
		t.Fatal("legacy bytes or original request digest changed")
	}
	old := o
	old.Intent = legacy
	if err := certificateLegacyHistory(certificateHistory{Operations: []certificateOperation{old}}); err != nil {
		t.Fatal("legacy refused", err)
	}
	for name, raw := range map[string][]byte{
		"unknown":         append(append([]byte{}, o.Intent[:len(o.Intent)-1]...), []byte(`,"unknown":1}`)...),
		"duplicate":       append(append([]byte{}, o.Intent[:len(o.Intent)-1]...), []byte(`,"epoch":1}`)...),
		"trailing":        append(append([]byte{}, o.Intent...), []byte(` {}`)...),
		"whitespace":      append([]byte(" "), o.Intent...),
		"null graph":      append(append([]byte{}, legacy[:len(legacy)-1]...), []byte(`,"capacity_graph":null}`)...),
		"null reference":  append(append([]byte{}, legacy[:len(legacy)-1]...), []byte(`,"capacity_v2":null}`)...),
		"null command":    append(append([]byte{}, legacy[:len(legacy)-1]...), []byte(`,"command":null}`)...),
		"null case alias": append(append([]byte{}, legacy[:len(legacy)-1]...), []byte(`,"CAPACITY_GRAPH":null}`)...),
	} {
		changed := o
		changed.Intent = raw
		if _, err := decodeCertificateCommandIntent(changed); err == nil {
			t.Fatal("noncanonical accepted", name)
		}
		if strings.HasPrefix(name, "null") && certificateLegacyHistory(certificateHistory{Operations: []certificateOperation{changed}}) == nil {
			t.Fatal("explicit null bypassed legacy exclusion", name)
		}
	}
	if certificateDecode(o.Intent, &in) != nil {
		t.Fatal("original")
	}
	in.Candidate = certificateJSON(strings.Repeat("x", certificates.MaxSnapshotBytes))
	large := o
	large.Intent = certificateJSON(in)
	if len(large.Intent) <= certificates.MaxSnapshotBytes {
		t.Fatal("oversize control did not reach full intent bound")
	}
	if _, err := decodeCertificateCommandIntent(large); err == nil {
		t.Fatal("standalone graph bound substituted for full intent bound")
	}
	if _, err := decodeCertificateCommandIntent(o); err != nil {
		t.Fatal("restored original", err)
	}
}

func TestCertificateCapacityReferenceClosedComponents(t *testing.T) {
	root := certificateCommandIntentFixture(t, "finalize")
	for _, tc := range []struct {
		component, kind string
		task            bool
	}{{"domain", "evaluate", true}, {"domain", "render_reserve", true}, {"domain", "render", true}, {"domain_completion", "command_close", false}, {"arrival_fence", "command_fence", false}} {
		o := root
		var in certificateIntent
		if certificateDecode(o.Intent, &in) != nil {
			t.Fatal("fixture")
		}
		o.ID = uuid.NewString()
		o.Kind = tc.kind
		o.State = "prepared"
		o.Result = nil
		if tc.task {
			o.TaskID = uuid.NewString()
		}
		in.ID, in.Kind, in.TaskID = o.ID, o.Kind, o.TaskID
		in.CapacityGraph = nil
		in.Command = nil
		in.CapacityV2 = &certificateCommandCapacityReference{Version: 2, RootID: root.ID, RootIntentSHA256: certificateHash(root.Intent), RootReceiptSHA256: certificateHash(certificateReceipt(root)), Component: tc.component, NodeID: o.ID}
		in.Request = []byte(`{"fixture":"TEST ONLY syntax, no charge authority"}`)
		in.RequestSHA256 = certificateHash(in.Request)
		o.Hash = hashBytes(in.Request)
		o.Intent = certificateJSON(in)
		if ref, err := decodeCertificateCommandCapacityUse(o); err != nil || ref != *in.CapacityV2 {
			t.Fatal("closed reference", tc, err)
		}
		if certificateLegacyHistory(certificateHistory{Operations: []certificateOperation{o}}) == nil {
			t.Fatal("reference accepted by legacy proof")
		}
		for _, mutate := range []func(*certificateCommandCapacityReference){
			func(r *certificateCommandCapacityReference) { r.Version = 1 }, func(r *certificateCommandCapacityReference) { r.RootID = o.ID }, func(r *certificateCommandCapacityReference) { r.NodeID = root.ID },
			func(r *certificateCommandCapacityReference) { r.RootIntentSHA256 = "" }, func(r *certificateCommandCapacityReference) { r.RootReceiptSHA256 = strings.Repeat("A", 64) }, func(r *certificateCommandCapacityReference) { r.Component = "credit" },
		} {
			changed := *in.CapacityV2
			mutate(&changed)
			if checkCertificateCapacityReference(o, changed) == nil {
				t.Fatal("altered reference accepted", tc)
			}
		}
		wrong := o
		wrong.Kind = "finalize"
		if checkCertificateCapacityReference(wrong, *in.CapacityV2) == nil {
			t.Fatal("wrong kind accepted", tc)
		}
		if _, err := decodeCertificateCommandCapacityUse(o); err != nil {
			t.Fatal("restored reference", err)
		}
	}
}

func TestDisposableCertificateCapacityIntentLegacyRefusal(t *testing.T) {
	f := newCertificateLifecycleFixture(t)
	s, c := f.cert, f.finalization
	first, err := s.Change(f.ctx, f.session, c)
	if err != nil {
		t.Fatal("real legacy finalization", err)
	}
	if _, err = s.proof(f.ctx, "", ""); err != nil {
		t.Fatal("legacy proof positive", err)
	}
	original, err := scanCertificateOperation(f.owner.QueryRow(f.ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", c.Key))
	if err != nil {
		t.Fatal(err)
	}
	var in certificateIntent
	if certificateDecode(original.Intent, &in) != nil {
		t.Fatal("original intent")
	}
	// This relational fixture isolates proof admission; it creates no domain projection or allocator proof.
	newChange := c
	newChange.Key = uuid.NewString()
	enrollment, err := withCertificateTx(f.ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (certificates.Enrollment, error) {
		return certificatePurchaseAt(ctx, tx, f.order, c.BatchID)
	})
	if err != nil {
		t.Fatal("original enrollment", err)
	}
	g, err := buildCertificateCapacityGraph(certificateCapacityInput{Change: newChange, ActorID: original.ActorID, SourceEpoch: original.Epoch, ChannelGeneration: 1, Enrollments: []certificates.Enrollment{enrollment}, FinalizationID: newChange.Key})
	if err != nil {
		t.Fatal(err)
	}
	var candidate certificates.FinalizationSnapshot
	if certificateDecode(in.Candidate, &candidate) != nil {
		t.Fatal("candidate")
	}
	candidate.ID = newChange.Key
	in.ID = newChange.Key
	in.Request = certificateJSON(newChange)
	in.RequestSHA256 = certificateHash(in.Request)
	in.Candidate = certificateJSON(candidate)
	in.CapacityGraph = &g
	in.Command = certificateCapacityBrowserCommand(original.ActorID, newChange, 1)
	root := original
	root.ID = in.ID
	root.Intent = certificateJSON(in)
	root.Hash = hashBytes(in.Request)
	root.Result = certificateJSON(certificateResult{Receipt: certificates.Receipt{OperationID: root.ID, ResourceID: root.ID, Revision: 1, State: "confirmed"}, Data: in.Candidate})
	if _, err = decodeConfirmedCertificateCommandGraph(root); err != nil {
		t.Fatal("relational original association", err)
	}
	_, err = f.owner.Exec(f.ctx, `INSERT INTO app.certificate_operations(id,kind,actor_id,batch_id,request_hash,intent,source_epoch,state,result,created_at,admitted_at,admission_until,prepared_until) VALUES($1,$2,$3,$4,$5,$6,$7,'confirmed',$8,$9,$10,$11,$12)`, root.ID, root.Kind, root.ActorID, root.BatchID, root.Hash, root.Intent, root.Epoch, root.Result, root.CreatedAt, root.AdmittedAt, root.AdmissionUntil, root.PreparedUntil)
	if err != nil {
		t.Fatal("insert relational original", err)
	}
	for _, e := range []recovery.Evidence{{OperationID: root.ID, Kind: "certificate_" + root.Kind, Stage: "intent", Body: root.Intent}, {OperationID: root.ID, Kind: "certificate_" + root.Kind, Stage: "applied", Body: certificateReceipt(root)}} {
		if err = s.journal.Record(f.ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	history, err := withCertificateTx(f.ctx, s.pool, certificateHistoryAt)
	if err != nil || len(history.Operations) != 2 {
		t.Fatal("actual retained history", err)
	}
	var records []recovery.Evidence
	for _, o := range history.Operations {
		records = append(records, recovery.Evidence{OperationID: o.ID, Kind: "certificate_" + o.Kind, Stage: "intent", Body: o.Intent}, recovery.Evidence{OperationID: o.ID, Kind: "certificate_" + o.Kind, Stage: "applied", Body: certificateReceipt(o)})
	}
	if err = s.journal.Verify(f.ctx, history.Epoch, records); err != nil {
		t.Fatal("complete independent fixture receipts", err)
	}
	journal := s.journal.(*liveTestJournal)
	called := 0
	journal.verify = func() { called++ }
	journal.record = func(recovery.Evidence) { called++ }
	before := certificateJSON(history)
	var message int64
	if err = f.owner.QueryRow(f.ctx, "SELECT msg_id FROM app.certificate_tasks WHERE id=$1", c.Key).Scan(&message); err != nil {
		t.Fatal(err)
	}
	queueState := func() []byte {
		t.Helper()
		var raw []byte
		if err := f.owner.QueryRow(f.ctx, `SELECT jsonb_build_object(
 'queue',(SELECT to_jsonb(q) FROM pgmq.q_lawyerbano_jobs q WHERE msg_id=$1),
 'archive',(SELECT to_jsonb(a) FROM pgmq.a_lawyerbano_jobs a WHERE msg_id=$1),
 'failures',(SELECT jsonb_agg(to_jsonb(f) ORDER BY read_count) FROM app.job_failures f WHERE msg_id=$1),
 'task',(SELECT to_jsonb(t) FROM app.certificate_tasks t WHERE msg_id=$1))`, message).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	queueBefore := queueState()
	if _, err = s.proof(f.ctx, root.ID, ""); !errors.Is(err, certificates.ErrRecovery) {
		t.Fatal("graph reached legacy proof", err)
	}
	if replay, err := s.Change(f.ctx, f.session, c); !errors.Is(err, certificates.ErrRecovery) || replay.OperationID != "" {
		t.Fatal("graph occupancy bypassed by legacy replay", replay, err)
	}
	if _, err = s.Next(f.ctx); !errors.Is(err, certificates.ErrRecovery) {
		t.Fatal("legacy queue polled with graph occupancy", err)
	}
	if err = s.abortCertificatePreparation(f.ctx, root.ID); !errors.Is(err, certificates.ErrRecovery) {
		t.Fatal("legacy reconciliation accepted graph", err)
	}
	if called != 0 {
		t.Fatal("legacy path contacted certificate journal", called)
	}
	if !bytes.Equal(queueBefore, queueState()) {
		t.Fatal("refusal changed queue, archive, failure or task state")
	}
	after, err := withCertificateTx(f.ctx, s.pool, certificateHistoryAt)
	if err != nil || !bytes.Equal(before, certificateJSON(after)) {
		t.Fatal("refusal changed retained history", err)
	}
	var count int
	if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.certificate_finalizations WHERE batch_id=$1", c.BatchID).Scan(&count); err != nil || count != 1 || first.OperationID != c.Key {
		t.Fatal("relational fixture exposed another finalization", count, err)
	}
	_, err = withCertificateTx(f.ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (struct{}, error) {
		var read int
		err := tx.QueryRow(ctx, "SELECT q.read_ct FROM app.certificate_tasks t JOIN pgmq.q_lawyerbano_jobs q ON q.msg_id=t.msg_id WHERE t.id=$1", c.Key).Scan(&read)
		if err == nil && read != 0 {
			t.Fatal("held poll spent original delivery", read)
		}
		return struct{}{}, err
	})
	if err != nil {
		t.Fatal("original queue retained", err)
	}
}
