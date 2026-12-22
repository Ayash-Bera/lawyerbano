package db_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type registrationFixture struct {
	financeFixture
	store   *db.LiveStore
	journal *testEvidence
	sa      identity.Session
	class   string
	order   checkout.StoredOrder
}

func newRegistrationFixture(t *testing.T) registrationFixture {
	t.Helper()
	f, start := newRegistrationFixtureBeforeWindow(t)
	f.currentWindow(t, start)
	return f
}

func newRegistrationFixtureBeforeWindow(t *testing.T) (registrationFixture, time.Time) {
	t.Helper()
	f := newFinanceBaseFixture(t)
	sa, instructor := f.actor(t, "super_admin"), f.actor(t, "instructor")
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=false"); err != nil {
		t.Fatal("fixture recovery epoch", err)
	}
	now := time.Now().UTC()
	start := now.Truncate(time.Minute).Add(2 * time.Hour)
	change := func(c catalog.Change) string {
		t.Helper()
		c.OperationID = uuid.NewString()
		c.Reason = "Synthetic access fixture"
		if c.CourseID != "" {
			view, e := f.accounts.CatalogueCourse(f.ctx, sa, c.CourseID, false)
			if e != nil {
				t.Fatal(e)
			}
			c.ExpectedRevision = view.Revision
		}
		if c.BatchID != "" {
			view, e := f.accounts.CatalogueBatch(f.ctx, sa, c.BatchID)
			if e != nil {
				t.Fatal(e)
			}
			c.ExpectedRevision = view.Revision
		}
		o, e := f.accounts.CatalogueChange(f.ctx, sa, c)
		if e != nil {
			t.Fatal("fixture catalogue", c.Kind, e)
		}
		return o.ResourceID
	}
	course := change(catalog.Change{Kind: "course_create", Course: catalog.StaffCourse{Slug: "access-" + uuid.NewString(), Title: "Access fixture course", Summary: "Synthetic course", Description: "Synthetic course description", ContentApprovalRef: "synthetic-approved"}})
	batchInput := catalog.StaffBatch{Title: "Access fixture batch", StartsAt: start, SalesOpenAt: now.Add(-time.Hour), SalesCloseAt: start.Add(-time.Hour), ScheduleDisclosure: "Synthetic timetable", ScheduleApprovalRef: "synthetic-approved"}
	batch := change(catalog.Change{Kind: "batch_create", CourseID: course, Batch: batchInput})
	price := change(catalog.Change{Kind: "price_create", CourseID: course, BatchID: batch, Price: catalog.PriceVersion{TotalPaise: 11800, Currency: "INR", TaxInclusive: true, TaxApprovalRef: "synthetic-approved"}})
	policy := change(catalog.Change{Kind: "policy_create", CourseID: course, Policy: catalog.PolicyVersion{Terms: "Synthetic fixture terms", ApprovalRef: "synthetic-approved"}})
	end := start.Add(24 * time.Hour)
	change(catalog.Change{Kind: "assignment_create", CourseID: course, Assignment: catalog.InstructorAssignment{AccountID: instructor.Account.ID, Scope: models.Scope{Kind: "course", ID: course}, StartsAt: start.Add(-3 * time.Hour), ExpiresAt: &end}})
	batchInput.PriceVersionID, batchInput.PolicyVersionID = &price, &policy
	change(catalog.Change{Kind: "batch_edit", CourseID: course, BatchID: batch, Batch: batchInput})
	change(catalog.Change{Kind: "course_publication", CourseID: course, Published: true})
	change(catalog.Change{Kind: "batch_publication", CourseID: course, BatchID: batch, Published: true})
	f.request = checkout.QuoteRequest{BatchID: batch, PriceVersionID: price, PolicyVersionID: policy}
	j := &testEvidence{records: map[string]string{}}
	s := db.NewLiveStore(f.pool, f.accounts, f.store, j, db.LiveOptions{ProviderAccountID: "synthetic-provider-account"})
	host := func(account, user string) string {
		t.Helper()
		id, request := uuid.NewString(), uuid.NewString()
		if _, e := s.ChangeHost(f.ctx, sa, request, id, scheduling.HostChange{AccountID: account, ProviderUserID: user, Label: "Synthetic host", Enabled: true, Reason: "Synthetic approved fixture"}); e != nil {
			t.Fatal("fixture host mapping", e)
		}
		yes, capacity := true, 100
		facts := live.HostFacts{UserID: user, AccountID: "synthetic-provider-account", Email: user + "@example.test", Active: true, Licensed: true, Capacity: &capacity, CloudRecording: &yes, AutomaticCloudRecording: &yes, ParticipantNotice: &yes, HostConfirmation: &yes, VoiceNotice: &yes, ObservedAt: time.Now().UTC()}
		if e := s.RecordHostFacts(f.ctx, request, facts); e != nil {
			t.Fatal("fixture host facts", e)
		}
		if _, e := s.SetHostReadiness(f.ctx, sa, uuid.NewString(), id, scheduling.HostReadiness{ExpectedRevision: 1, PurchasedCapacity: 80, StorageAvailable: true, ObservedAt: time.Now().UTC(), ApprovalReference: "synthetic-approved", Reason: "Synthetic capacity fixture"}); e != nil {
			t.Fatal("fixture host readiness", e)
		}
		return id
	}
	owner := host(sa.Account.ID, "access-owner")
	host(instructor.Account.ID, "access-instructor")
	class := uuid.NewString()
	c := scheduling.Change{OperationID: class, Kind: "create", BatchID: batch, Reason: "Synthetic schedule fixture", Proposal: scheduling.Proposal{Title: "Current access class", StartsAt: start, EndsAt: start.Add(time.Hour), HostAccountID: owner, InstructorID: instructor.Account.ID}}
	if _, err := s.ScheduleChange(f.ctx, sa, c); err != nil {
		t.Fatal("fixture schedule reservation", err)
	}
	w, won, err := s.ClaimScheduleDispatch(f.ctx, class)
	if err != nil || !won {
		t.Fatal("schedule fixture permission", won, err)
	}
	no, approval, cloud := false, 1, "cloud"
	observed := time.Now().UTC()
	if err = s.RecordScheduleResult(f.ctx, class, scheduling.Result{Outcome: "scheduled", ObservedAt: observed, Meeting: live.MeetingSnapshot{ID: "98765432101", OwnerID: w.ProviderOwnerID, Topic: w.Proposal.Title, Correlation: w.CorrelationID, Status: "waiting", Timezone: "UTC", Type: 2, StartsAt: start, DurationMinutes: 60, ObservedAt: observed, Settings: live.MeetingSettings{UsePMI: &no, JoinBeforeHost: &no, ApprovalType: &approval, AutoRecording: &cloud, AlternativeHosts: []string{w.ProviderInstructorEmail}, RegistrantNotifications: &no, RegistrantConfirmation: &no, AlternativeHostNotifications: &no}}}); err != nil {
		t.Fatal("fixture schedule result", err)
	}
	f.quotes, err = db.NewDefaultQuoteRepository(f.store, s)
	if err != nil {
		t.Fatal(err)
	}
	order := f.captured(t)
	out := registrationFixture{financeFixture: f, store: s, journal: j, sa: sa, class: class, order: order}
	return out, start
}

func (f registrationFixture) currentWindow(t *testing.T, start time.Time) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Minute)
	to := now.Add(time.Minute)
	replace := func(raw []byte) []byte {
		raw = bytes.ReplaceAll(raw, []byte(start.Add(time.Hour).Format(time.RFC3339Nano)), []byte(to.Add(time.Hour).Format(time.RFC3339Nano)))
		return bytes.ReplaceAll(raw, []byte(start.Format(time.RFC3339Nano)), []byte(to.Format(time.RFC3339Nano)))
	}
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	tables := []string{"live_operations", "schedule_requests", "class_revisions", "schedule_dispatches", "schedule_results", "schedule_reservations", "schedule_result_heads", "classes"}
	for _, table := range tables {
		if _, err = tx.Exec(f.ctx, "ALTER TABLE app."+table+" DISABLE TRIGGER USER"); err != nil {
			t.Fatal(err)
		}
	}
	type operation struct {
		ID, Kind, Actor, ResourceKind, ResourceID string
		Epoch                                     int64
		Intent, Result                            []byte
	}
	rows, err := tx.Query(f.ctx, "SELECT id,kind,actor_id,resource_kind,resource_id,epoch,intent_body,result_body FROM app.live_operations WHERE resource_kind='class' AND resource_id=$1 ORDER BY id", f.class)
	if err != nil {
		t.Fatal(err)
	}
	var ops []operation
	for rows.Next() {
		var o operation
		if err = rows.Scan(&o.ID, &o.Kind, &o.Actor, &o.ResourceKind, &o.ResourceID, &o.Epoch, &o.Intent, &o.Result); err != nil {
			t.Fatal(err)
		}
		ops = append(ops, o)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, o := range ops {
		var in struct {
			Epoch        int64           `json:"epoch"`
			OperationID  string          `json:"operation_id"`
			Kind         string          `json:"kind"`
			ActorID      string          `json:"actor_id"`
			ResourceKind string          `json:"resource_kind"`
			ResourceID   string          `json:"resource_id"`
			Hash         string          `json:"request_sha256"`
			Authority    live.Authority  `json:"authority"`
			Request      json.RawMessage `json:"request"`
		}
		if err = json.Unmarshal(o.Intent, &in); err != nil {
			t.Fatal(err)
		}
		in.Request = replace(in.Request)
		oldID := o.ID
		if o.Kind == "schedule_result" {
			var result struct {
				RequestID string
				Result    scheduling.Result
			}
			if err = json.Unmarshal(in.Request, &result); err != nil {
				t.Fatal(err)
			}
			raw, e := json.Marshal(result)
			if e != nil {
				t.Fatal(e)
			}
			hash := sha256.Sum256(raw)
			o.ID = uuid.NewSHA1(uuid.NameSpaceOID, append([]byte("scheduling:result:v1|"+result.RequestID+"|"), hash[:]...)).String()
			in.OperationID = o.ID
		}
		digest := sha256.Sum256(append([]byte(o.Kind+"|"+o.Actor+"|"+o.ResourceKind+"|"+o.ResourceID+"|"), in.Request...))
		in.Hash = hex.EncodeToString(digest[:])
		o.Intent, err = json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		o.Result = replace(o.Result)
		if oldID != o.ID {
			_, err = tx.Exec(f.ctx, "INSERT INTO app.live_operations(id,kind,actor_id,resource_kind,resource_id,epoch,request_hash,intent_body,result_body,state,confirmed_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,'confirmed',clock_timestamp()); UPDATE app.classes SET result_id=NULL WHERE result_id=$10; UPDATE app.schedule_results SET operation_id=$1 WHERE operation_id=$10; UPDATE app.schedule_result_heads SET operation_id=$1 WHERE operation_id=$10; UPDATE app.classes SET result_id=$1 WHERE id=$5; DELETE FROM app.live_operations WHERE id=$10", pgx.QueryExecModeSimpleProtocol, o.ID, o.Kind, o.Actor, o.ResourceKind, o.ResourceID, o.Epoch, digest[:], o.Intent, o.Result, oldID)
			delete(f.journal.records, oldID+"intent")
			delete(f.journal.records, oldID+"applied")
		} else {
			_, err = tx.Exec(f.ctx, "UPDATE app.live_operations SET request_hash=$2,intent_body=$3,result_body=$4 WHERE id=$1", o.ID, digest[:], o.Intent, o.Result)
		}
		if err != nil {
			t.Fatal(err)
		}
		hash := sha256.Sum256(o.Intent)
		receipt, err := json.Marshal(struct {
			Epoch  int64           `json:"epoch"`
			Hash   string          `json:"intent_sha256"`
			Result json.RawMessage `json:"result"`
		}{o.Epoch, hex.EncodeToString(hash[:]), o.Result})
		if err != nil {
			t.Fatal(err)
		}
		f.journal.records[o.ID+"intent"], f.journal.records[o.ID+"applied"] = string(o.Intent), string(receipt)
	}
	for _, table := range []string{"schedule_requests", "class_revisions", "schedule_dispatches", "schedule_results"} {
		if _, err = tx.Exec(f.ctx, "UPDATE app."+table+" SET body=convert_to(replace(replace(convert_from(body,'UTF8'),$1,$2),$3,$4),'UTF8')", start.Add(time.Hour).Format(time.RFC3339Nano), to.Add(time.Hour).Format(time.RFC3339Nano), start.Format(time.RFC3339Nano), to.Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = tx.Exec(f.ctx, "UPDATE app.schedule_reservations SET starts_at=starts_at+($2::timestamptz-$3::timestamptz),ends_at=ends_at+($2::timestamptz-$3::timestamptz) WHERE class_id=$1", f.class, to, start); err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		if _, err = tx.Exec(f.ctx, "ALTER TABLE app."+table+" ENABLE TRIGGER USER"); err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	if err = f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal("synthetic schedule receipts", err)
	}
}

func TestDisposableLiveRegistrationPurchasedStudent(t *testing.T) {
	f := newRegistrationFixture(t)
	name := strings.Repeat("𐐀", 200)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET name=$2 WHERE id=$1", f.session.Account.ID, name); err != nil {
		t.Fatal(err)
	}
	permit := uuid.NewString()
	if _, err := f.store.IssuePermit(f.ctx, f.session, permit, f.class, live.PermitRequest{ExpectedRevision: 1, Purpose: "join"}); err != nil {
		t.Fatal("purchased student permit", err)
	}
	if _, err := f.store.ConsumePermit(f.ctx, f.session, permit); !errors.Is(err, live.ErrRegistrationPending) {
		t.Fatal("registration before consumption", err)
	}
	request, err := f.store.PrepareRegistration(f.ctx, permit)
	if err != nil || request == "" {
		t.Fatal("prepare", request, err)
	}
	w, err := f.store.LoadRegistrationWork(f.ctx, request)
	if err != nil || w.FirstName != "Learner" || w.LastName != "" || w.AccountID != f.session.Account.ID || w.Action != "create" {
		t.Fatal("frozen label/binding", err)
	}
	claimed, won, err := f.store.ClaimRegistrationDispatch(f.ctx, request)
	if err != nil || !won || !claimed.Dispatched {
		t.Fatal("create dispatch", won, err)
	}
	if _, again, err := f.store.ClaimRegistrationDispatch(f.ctx, request); err != nil || again {
		t.Fatal("duplicate permission", again, err)
	}
	if err = f.store.RecordRegistrationResult(f.ctx, request, live.RegistrationResult{Outcome: "pending", RegistrantID: "reg-student", Email: w.Email, Status: "pending", ObservedAt: time.Now().UTC()}); err != nil {
		t.Fatal("pending result", err)
	}
	approve, err := f.store.PrepareRegistration(f.ctx, permit)
	if err != nil || approve == "" || approve == request {
		t.Fatal("separate approval", approve, err)
	}
	w, won, err = f.store.ClaimRegistrationDispatch(f.ctx, approve)
	if err != nil || !won || w.Action != "approve" || w.RegistrantID != "reg-student" {
		t.Fatal("approve binding", won, err)
	}
	if err = f.store.RecordRegistrationResult(f.ctx, approve, live.RegistrationResult{Outcome: "approved", RegistrantID: "reg-student", Email: w.Email, Status: "approved", ObservedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if next, err := f.store.PrepareRegistration(f.ctx, permit); err != nil || next != "" {
		t.Fatal("already approved", next, err)
	}
	work, err := f.store.ConsumePermit(f.ctx, f.session, permit)
	if err != nil || work.DisplayName != name || work.RegistrantID != "reg-student" || work.ProviderUserID != "" {
		t.Fatal("purchased credentials", err)
	}
	if reload, err := f.store.LoadConsumedPermit(f.ctx, f.session, permit); err != nil || reload.DisplayName != name || reload.RegistrantID != work.RegistrantID {
		t.Fatal("consumed reload", err)
	}
}

func (f registrationFixture) createRegistration(t *testing.T) (string, live.RegistrationWork) {
	t.Helper()
	id := uuid.NewString()
	if _, err := f.store.ChangeRegistration(f.ctx, f.session, id, f.class, db.RegistrationChange{ExpectedRevision: 1, Action: "create"}); err != nil {
		t.Fatal(err)
	}
	w, err := f.store.LoadRegistrationWork(f.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return id, w
}
func TestDisposableLiveRegistrationUncertainty(t *testing.T) {
	f := newRegistrationFixture(t)
	id, w := f.createRegistration(t)
	if _, won, err := f.store.ClaimRegistrationDispatch(f.ctx, id); err != nil || !won {
		t.Fatal(won, err)
	}
	result := live.RegistrationResult{Outcome: "unknown", ReasonCode: "provider_uncertain", ObservedAt: time.Now().UTC()}
	if err := f.store.RecordRegistrationResult(f.ctx, id, result); err != nil {
		t.Fatal(err)
	}
	if err := f.store.RecordRegistrationResult(f.ctx, id, result); err != nil {
		t.Fatal("exact result replay", err)
	}
	if _, err := f.store.ChangeRegistration(f.ctx, f.session, uuid.NewString(), f.class, db.RegistrationChange{ExpectedRevision: 1, Action: "create"}); err == nil {
		t.Fatal("uncertainty minted fresh create")
	}
	reconcile := uuid.NewString()
	if _, err := f.store.ChangeRegistration(f.ctx, f.session, reconcile, f.class, db.RegistrationChange{ExpectedRevision: 1, Action: "reconcile", OriginalRequestID: id}); err != nil {
		t.Fatal(err)
	}
	current, won, err := f.store.ClaimRegistrationDispatch(f.ctx, reconcile)
	if err != nil || won || !current.Reconciliation || !current.Dispatched || current.MutationOperationID != w.MutationOperationID {
		t.Fatal("read-only reconciliation", won, err)
	}
	if err = f.store.RecordRegistrationResult(f.ctx, reconcile, live.RegistrationResult{Outcome: "approved", RegistrantID: "reg-recovered", Email: w.Email, Status: "approved", ObservedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_registration_dispatches").Scan(&count); err != nil || count != 1 {
		t.Fatal("one provider permission", count, err)
	}
}

func TestDisposableLiveRegistrationDeniedObservation(t *testing.T) {
	for _, reconcile := range []bool{false, true} {
		t.Run(map[bool]string{false: "create", true: "reconcile_create"}[reconcile], func(t *testing.T) {
			f := newRegistrationFixture(t)
			id, w := f.createRegistration(t)
			if _, won, err := f.store.ClaimRegistrationDispatch(f.ctx, id); err != nil || !won {
				t.Fatal(won, err)
			}
			if reconcile {
				if err := f.store.RecordRegistrationResult(f.ctx, id, live.RegistrationResult{Outcome: "unknown", ReasonCode: "provider_uncertain", ObservedAt: time.Now().UTC()}); err != nil {
					t.Fatal(err)
				}
				next := uuid.NewString()
				if _, err := f.store.ChangeRegistration(f.ctx, f.session, next, f.class, db.RegistrationChange{ExpectedRevision: 1, Action: "reconcile", OriginalRequestID: id}); err != nil {
					t.Fatal(err)
				}
				if current, won, err := f.store.ClaimRegistrationDispatch(f.ctx, next); err != nil || won || !current.Reconciliation || current.MutationOperationID != id {
					t.Fatal("read-only denied lookup", won, err)
				}
				id = next
			}
			denied := live.RegistrationResult{Outcome: "canceled", RegistrantID: "reg-denied", Email: w.Email, Status: "denied", ObservedAt: time.Now().UTC()}
			if err := f.store.RecordRegistrationResult(f.ctx, id, denied); err != nil {
				t.Fatal("retain terminal provider denial", err)
			}
			if err := f.store.RecordRegistrationResult(f.ctx, id, denied); err != nil {
				t.Fatal("exact denied result replay", err)
			}
			changed := denied
			changed.Outcome, changed.Status = "approved", "approved"
			if err := f.store.RecordRegistrationResult(f.ctx, id, changed); err == nil {
				t.Fatal("denied result overwritten")
			}
			permit := uuid.NewString()
			if _, err := f.store.IssuePermit(f.ctx, f.session, permit, f.class, live.PermitRequest{ExpectedRevision: 1, Purpose: "join"}); err != nil {
				t.Fatal(err)
			}
			if work, err := f.store.ConsumePermit(f.ctx, f.session, permit); !errors.Is(err, live.ErrRegistrationPending) || work.PermitID != "" {
				t.Fatal("denial created an approved mapping", err)
			}
			var permissions, consumptions int
			if err := f.owner.QueryRow(f.ctx, "SELECT (SELECT count(*) FROM app.live_registration_dispatches),(SELECT count(*) FROM app.live_permit_consumptions)").Scan(&permissions, &consumptions); err != nil || permissions != 1 || consumptions != 0 {
				t.Fatal("denial granted access or mutation", permissions, consumptions, err)
			}
		})
	}
}
func TestDisposableLiveRegistrationDispatchRecovery(t *testing.T) {
	for _, stage := range []string{"intent", "applied"} {
		t.Run(stage, func(t *testing.T) {
			f := newRegistrationFixture(t)
			id, _ := f.createRegistration(t)
			f.journal.failStage = stage
			if w, won, err := f.store.ClaimRegistrationDispatch(f.ctx, id); !errors.Is(err, checkout.ErrPending) || won || w.OperationID != "" {
				t.Fatal("pending dispatch", won, err)
			}
			f.journal.failStage = ""
			w, won, err := f.store.ClaimRegistrationDispatch(f.ctx, id)
			if err != nil || won != (stage == "intent") || !w.Dispatched {
				t.Fatal("permission recovery", won, err)
			}
			if _, again, err := f.store.ClaimRegistrationDispatch(f.ctx, id); err != nil || again {
				t.Fatal("replayed permission", again, err)
			}
		})
	}
}
func TestDisposableLiveRegistrationCancelBlockedTarget(t *testing.T) {
	f := newRegistrationFixture(t)
	id, w := f.createRegistration(t)
	if _, won, err := f.store.ClaimRegistrationDispatch(f.ctx, id); err != nil || !won {
		t.Fatal(won, err)
	}
	if err := f.store.RecordRegistrationResult(f.ctx, id, live.RegistrationResult{Outcome: "approved", RegistrantID: "reg-cancel", Email: w.Email, Status: "approved", ObservedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	otherSA := f.actor(t, "super_admin")
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", f.session.Account.ID); err != nil {
		t.Fatal(err)
	}
	cancelID := uuid.NewString()
	if _, err := f.store.ChangeRegistration(f.ctx, otherSA, cancelID, f.class, db.RegistrationChange{ExpectedRevision: 1, Action: "cancel", OriginalRequestID: id}); err != nil {
		t.Fatal("independent current SA cancellation", err)
	}
	cancel, won, err := f.store.ClaimRegistrationDispatch(f.ctx, cancelID)
	if err != nil || !won || cancel.AccountID != otherSA.Account.ID || cancel.Authority.AccountID != otherSA.Account.ID || cancel.SessionID != otherSA.ID || cancel.RegistrantID != "reg-cancel" || cancel.Email != w.Email {
		t.Fatal("cancel requester and target", won, err)
	}
	if err = f.store.RecordRegistrationResult(f.ctx, cancelID, live.RegistrationResult{Outcome: "canceled", RegistrantID: cancel.RegistrantID, Email: cancel.Email, Status: "absent", ObservedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
}
func TestDisposableLiveRegistrationCurrentAuthority(t *testing.T) {
	for _, change := range []string{"refresh", "blocked", "reset", "provider", "role", "expired_browser", "late_reset"} {
		t.Run(change, func(t *testing.T) {
			f := newRegistrationFixture(t)
			id, _ := f.createRegistration(t)
			state := identity.SecurityState{Exists: true}
			key := f.session.Key
			switch change {
			case "blocked":
				state.Blocked = true
			case "reset":
				state.PasswordReset = "new-reset"
			case "provider":
				key.Subject = "auth0|" + uuid.NewString()
			}
			if _, err := f.accounts.EnsureSecurity(f.ctx, key, time.Now().UTC(), 0, func(context.Context) (identity.SecurityState, error) { return state, nil }); err != nil {
				t.Fatal(err)
			}
			var err error
			switch change {
			case "provider":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.accounts SET provider_subject=$2 WHERE id=$1", f.session.Account.ID, key.Subject)
			case "role":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.accounts SET role='admin' WHERE id=$1", f.session.Account.ID)
			case "expired_browser":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET access_expires_at=clock_timestamp()-interval '1 second' WHERE id=$1", f.session.ID)
			case "late_reset":
				f.journal.hook = func(e recovery.Evidence) {
					if e.Kind == "registration_dispatch" && e.Stage == "intent" {
						if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_security SET password_reset='late-reset' WHERE issuer=$1 AND subject=$2", f.session.Key.Issuer, f.session.Key.Subject); err != nil {
							t.Error(err)
						}
					}
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			w, won, err := f.store.ClaimRegistrationDispatch(f.ctx, id)
			if change == "refresh" {
				if err != nil || !won || w.OperationID != id {
					t.Fatal("unchanged semantic authority", won, err)
				}
			} else if err == nil || won || w.OperationID != "" {
				t.Fatal("lost authority released permission", won, err)
			}
		})
	}
}

func TestDisposableLiveRegistrationCancelReconciliation(t *testing.T) {
	f := newRegistrationFixture(t)
	id, w := f.createRegistration(t)
	if _, won, err := f.store.ClaimRegistrationDispatch(f.ctx, id); err != nil || !won {
		t.Fatal(won, err)
	}
	if err := f.store.RecordRegistrationResult(f.ctx, id, live.RegistrationResult{Outcome: "approved", RegistrantID: "reg-cancel-reconcile", Email: w.Email, Status: "approved", ObservedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	sa := f.actor(t, "super_admin")
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", f.session.Account.ID); err != nil {
		t.Fatal(err)
	}
	cancelID := uuid.NewString()
	if _, err := f.store.ChangeRegistration(f.ctx, sa, cancelID, f.class, db.RegistrationChange{ExpectedRevision: 1, Action: "cancel", OriginalRequestID: id}); err != nil {
		t.Fatal(err)
	}
	if _, won, err := f.store.ClaimRegistrationDispatch(f.ctx, cancelID); err != nil || !won {
		t.Fatal(won, err)
	}
	if err := f.store.RecordRegistrationResult(f.ctx, cancelID, live.RegistrationResult{Outcome: "unknown", ReasonCode: "provider_uncertain", ObservedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	reconcile := uuid.NewString()
	if _, err := f.store.ChangeRegistration(f.ctx, sa, reconcile, f.class, db.RegistrationChange{ExpectedRevision: 1, Action: "reconcile", OriginalRequestID: cancelID}); err != nil {
		t.Fatal("current SA may reconcile cancellation of blocked target", err)
	}
	current, won, err := f.store.ClaimRegistrationDispatch(f.ctx, reconcile)
	if err != nil || won || current.Action != "cancel" || !current.Reconciliation || current.MutationOperationID != cancelID || current.AccountID != sa.Account.ID || current.RegistrantID != "reg-cancel-reconcile" {
		t.Fatal("read-only cancel recovery", won, err)
	}
	if err = f.store.RecordRegistrationResult(f.ctx, reconcile, live.RegistrationResult{Outcome: "canceled", RegistrantID: current.RegistrantID, Email: current.Email, Status: "absent", ObservedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_registration_dispatches").Scan(&count); err != nil || count != 2 {
		t.Fatal("create and cancel permissions only", count, err)
	}
}

func TestDisposableLiveRegistrationInheritedDelivery(t *testing.T) {
	for _, stage := range []string{"intent", "applied"} {
		t.Run(stage, func(t *testing.T) {
			f := newRegistrationFixture(t)
			id, _ := f.createRegistration(t)
			event := payments.VerifiedWebhook{AccountID: "acc_test", Type: "payment.captured", BodySHA256: sha256.Sum256([]byte("synthetic registration delivery"))}
			if _, err := f.financeFixture.store.Intake(f.ctx, "evt_registration_delivery", event); err != nil {
				t.Fatal(err)
			}
			queue := db.NewStore(f.pool, nil)
			message, err := queue.Next(f.ctx)
			if err != nil || message == nil {
				t.Fatal(message, err)
			}
			ctx, err := f.financeFixture.store.BeginPaymentDelivery(f.ctx, *message)
			if err != nil {
				t.Fatal(err)
			}
			f.journal.hook = func(e recovery.Evidence) {
				if e.Kind == "registration_dispatch" && e.Stage == stage {
					if _, err := f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET vt=clock_timestamp()-interval '1 second' WHERE msg_id=$1", message.ID); err != nil {
						t.Error(err)
					}
				}
			}
			if work, won, err := f.store.ClaimRegistrationDispatch(ctx, id); err == nil || won || work.OperationID != "" {
				t.Fatal("expired delivery released permission", won, err)
			}
			f.journal.hook = nil
			var count int
			if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_registration_dispatches").Scan(&count); err != nil || count != map[string]int{"intent": 0, "applied": 1}[stage] {
				t.Fatal("dispatch commit boundary", count, err)
			}
			replacement, err := queue.Next(f.ctx)
			if err != nil || replacement == nil || replacement.ID != message.ID || replacement.ReadCount <= message.ReadCount {
				t.Fatal("replacement delivery", replacement, err)
			}
			fresh, err := f.financeFixture.store.BeginPaymentDelivery(f.ctx, *replacement)
			if err != nil {
				t.Fatal(err)
			}
			if work, won, err := f.store.ClaimRegistrationDispatch(fresh, id); err != nil || won != (stage == "intent") || !work.Dispatched {
				t.Fatal("one permission through replacement delivery", won, err)
			}
		})
	}
}

func TestDisposableLiveRegistrationAuthorityAfterWait(t *testing.T) {
	for _, expire := range []bool{false, true} {
		t.Run(map[bool]string{false: "unchanged", true: "expired_browser"}[expire], func(t *testing.T) {
			f := newRegistrationFixture(t)
			id, _ := f.createRegistration(t)
			locker, err := pgx.Connect(f.ctx, f.owner.Config().ConnString())
			if err != nil {
				t.Fatal(err)
			}
			defer locker.Close(f.ctx)
			tx, err := locker.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(f.ctx)
			if _, err = tx.Exec(f.ctx, "SELECT order_id FROM app.purchase_enrollments WHERE student_id=$1 AND batch_id=$2 FOR UPDATE", f.session.Account.ID, f.request.BatchID); err != nil {
				t.Fatal(err)
			}
			type outcome struct {
				work live.RegistrationWork
				err  error
			}
			done := make(chan outcome, 1)
			ctx, stop := context.WithCancel(f.ctx)
			joined := false
			defer func() {
				stop()
				_ = tx.Rollback(f.ctx)
				if !joined {
					<-done
				}
			}()
			go func() { w, e := f.store.LoadRegistrationWork(ctx, id); done <- outcome{w, e} }()
			deadline := time.Now().Add(3 * time.Second)
			for {
				var waiting bool
				if err = f.owner.QueryRow(f.ctx, "SELECT EXISTS(SELECT 1 FROM pg_locks WHERE locktype='transactionid' AND NOT granted AND $1=ANY(pg_blocking_pids(pid)))", locker.PgConn().PID()).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("registration read did not wait on enrollment")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if expire {
				if _, err = tx.Exec(f.ctx, "UPDATE app.identity_sessions SET access_expires_at=clock_timestamp()-interval '1 second' WHERE id=$1", f.session.ID); err != nil {
					t.Fatal(err)
				}
			}
			if err = tx.Commit(f.ctx); err != nil {
				t.Fatal(err)
			}
			result := <-done
			joined = true
			if expire {
				if result.err == nil || result.work.OperationID != "" {
					t.Fatal("expired browser released work after observed wait", result.err)
				}
			} else if result.err != nil || result.work.OperationID != id {
				t.Fatal("unchanged enrollment wait", result.err)
			}
		})
	}
}

func TestDisposableLiveRegistrationImmutableBinding(t *testing.T) {
	f := newRegistrationFixture(t)
	id, w := f.createRegistration(t)
	if _, won, err := f.store.ClaimRegistrationDispatch(f.ctx, id); err != nil || !won {
		t.Fatal(won, err)
	}
	pending := live.RegistrationResult{Outcome: "pending", RegistrantID: "reg-first", Email: w.Email, Status: "pending", ObservedAt: time.Now().UTC()}
	if err := f.store.RecordRegistrationResult(f.ctx, id, pending); err != nil {
		t.Fatal(err)
	}
	other := pending
	other.RegistrantID = "reg-second"
	if err := f.store.RecordRegistrationResult(f.ctx, id, other); err == nil {
		t.Fatal("different immutable result accepted")
	}
	reconcile := uuid.NewString()
	if _, err := f.store.ChangeRegistration(f.ctx, f.session, reconcile, f.class, db.RegistrationChange{ExpectedRevision: 1, Action: "reconcile", OriginalRequestID: id}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.RecordRegistrationResult(f.ctx, reconcile, live.RegistrationResult{Outcome: "approved", RegistrantID: "reg-second", Email: w.Email, Status: "approved", ObservedAt: time.Now().UTC()}); err == nil {
		t.Fatal("first registrant replaced")
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.live_registration_heads SET request_id=$2 WHERE request_id=$1", reconcile, id); err != nil {
		t.Fatal(err)
	}
	if w, err := f.store.LoadRegistrationWork(f.ctx, id); err == nil || w.OperationID != "" {
		t.Fatal("rolled-back head accepted", err)
	}
	var count int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_registration_bindings WHERE registrant_id='reg-first'").Scan(&count); err != nil || count != 1 {
		t.Fatal("first binding retained", count, err)
	}
}

func TestDisposableLiveRegistrationPredecessorAfterIntent(t *testing.T) {
	f := newRegistrationFixture(t)
	id, w := f.createRegistration(t)
	if _, won, err := f.store.ClaimRegistrationDispatch(f.ctx, id); err != nil || !won {
		t.Fatal(won, err)
	}
	if err := f.store.RecordRegistrationResult(f.ctx, id, live.RegistrationResult{Outcome: "pending", RegistrantID: "reg-prior", Email: w.Email, Status: "pending", ObservedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	next := uuid.NewString()
	f.journal.hook = func(e recovery.Evidence) {
		if e.OperationID != next || e.Stage != "intent" {
			return
		}
		tx, err := f.owner.Begin(f.ctx)
		if err != nil {
			t.Error(err)
			return
		}
		defer tx.Rollback(f.ctx)
		for _, sql := range []string{
			"ALTER TABLE app.live_registration_result_heads DISABLE TRIGGER immutable_access_history",
			"UPDATE app.live_registration_result_heads SET operation_id=request_id",
			"ALTER TABLE app.live_registration_result_heads ENABLE TRIGGER immutable_access_history",
		} {
			if _, err = tx.Exec(f.ctx, sql); err != nil {
				t.Error(err)
				return
			}
		}
		if err = tx.Commit(f.ctx); err != nil {
			t.Error(err)
		}
	}
	if op, err := f.store.ChangeRegistration(f.ctx, f.session, next, f.class, db.RegistrationChange{ExpectedRevision: 1, Action: "approve", OriginalRequestID: id}); err == nil || op.OperationID != "" {
		t.Fatal("changed predecessor proof accepted", op.OperationID, err)
	}
}

func TestDisposableLiveRegistrationRequestAbort(t *testing.T) {
	f := newRegistrationFixture(t)
	id := uuid.NewString()
	in := db.RegistrationChange{ExpectedRevision: 1, Action: "create"}
	f.journal.failStage = "intent"
	if _, err := f.store.ChangeRegistration(f.ctx, f.session, id, f.class, in); !errors.Is(err, checkout.ErrPending) {
		t.Fatal(err)
	}
	f.journal.failStage = ""
	next := uuid.NewString()
	in.OriginalRequestID = id
	if _, err := f.store.ChangeRegistration(f.ctx, f.session, next, f.class, in); err == nil {
		t.Fatal("unresolved predecessor replaced")
	}
	f.abortRegistrationOperation(t, id)
	if _, err := f.store.ChangeRegistration(f.ctx, f.session, next, f.class, in); err != nil {
		t.Fatal("confirmed pre-dispatch abort successor", err)
	}
	w, won, err := f.store.ClaimRegistrationDispatch(f.ctx, next)
	if err != nil || !won || w.MutationOperationID != id {
		t.Fatal("original mutation identity", won, err)
	}
}

func (f registrationFixture) abortRegistrationOperation(t *testing.T, id string) {
	t.Helper()
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	if _, err = tx.Exec(f.ctx, "ALTER TABLE app.live_operations DISABLE TRIGGER live_operation_immutable"); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(f.ctx, "UPDATE app.live_operations SET created_at=clock_timestamp()-interval '3 minutes' WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(f.ctx, "ALTER TABLE app.live_operations ENABLE TRIGGER live_operation_immutable"); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	if err = f.store.ReconcileLive(f.ctx); err != nil {
		t.Fatal(err)
	}
}
func TestDisposableLiveRegistrationPermissionAbort(t *testing.T) {
	f := newRegistrationFixture(t)
	id, w := f.createRegistration(t)
	f.journal.failStage = "intent"
	if _, won, err := f.store.ClaimRegistrationDispatch(f.ctx, id); !errors.Is(err, checkout.ErrPending) || won {
		t.Fatal(won, err)
	}
	f.journal.failStage = ""
	var dispatch string
	if err := f.owner.QueryRow(f.ctx, "SELECT id FROM app.live_operations WHERE kind='registration_dispatch' AND resource_id=$1", id).Scan(&dispatch); err != nil {
		t.Fatal(err)
	}
	next := uuid.NewString()
	in := db.RegistrationChange{ExpectedRevision: 1, Action: "create", OriginalRequestID: id}
	if _, err := f.store.ChangeRegistration(f.ctx, f.session, next, f.class, in); err == nil {
		t.Fatal("unresolved permission replaced")
	}
	f.abortRegistrationOperation(t, dispatch)
	if _, err := f.store.ChangeRegistration(f.ctx, f.session, next, f.class, in); err != nil {
		t.Fatal("confirmed pre-dispatch abort", err)
	}
	current, won, err := f.store.ClaimRegistrationDispatch(f.ctx, next)
	if err != nil || !won || current.MutationOperationID != w.MutationOperationID {
		t.Fatal("safe successor permission", won, err)
	}
}

func TestDisposableLiveRegistrationPrepareAbort(t *testing.T) {
	f := newRegistrationFixture(t)
	id, original := f.createRegistration(t)
	f.journal.failStage = "intent"
	if _, won, err := f.store.ClaimRegistrationDispatch(f.ctx, id); !errors.Is(err, checkout.ErrPending) || won {
		t.Fatal(won, err)
	}
	f.journal.failStage = ""
	var dispatch string
	if err := f.owner.QueryRow(f.ctx, "SELECT id FROM app.live_operations WHERE kind='registration_dispatch' AND resource_id=$1", id).Scan(&dispatch); err != nil {
		t.Fatal(err)
	}
	f.abortRegistrationOperation(t, dispatch)
	permit := uuid.NewString()
	if _, err := f.store.IssuePermit(f.ctx, f.session, permit, f.class, live.PermitRequest{ExpectedRevision: 1, Purpose: "join"}); err != nil {
		t.Fatal(err)
	}
	next, err := f.store.PrepareRegistration(f.ctx, permit)
	if err != nil || next == "" || next == id {
		t.Fatal("fresh explicit permit recovery", next, err)
	}
	if repeated, err := f.store.PrepareRegistration(f.ctx, permit); err != nil || repeated != next {
		t.Fatal("stable preparation generation", repeated, err)
	}
	w, won, err := f.store.ClaimRegistrationDispatch(f.ctx, next)
	if err != nil || !won || w.MutationOperationID != original.MutationOperationID {
		t.Fatal("prepared successor permission", won, err)
	}
}

func (f registrationFixture) expirePermit(t *testing.T, id string) {
	t.Helper()
	var issued, expires, now time.Time
	var body, intent, result, oldHash []byte
	var epoch int64
	if err := f.owner.QueryRow(f.ctx, "SELECT p.issued_at,p.expires_at,p.body,o.intent_body,o.result_body,o.request_hash,o.epoch,clock_timestamp() FROM app.live_permit_requests p JOIN app.live_operations o ON o.id=p.operation_id WHERE p.operation_id=$1", id).Scan(&issued, &expires, &body, &intent, &result, &oldHash, &epoch, &now); err != nil {
		t.Fatal(err)
	}
	priorIssued, priorExpires := now.Add(-61*time.Second), now.Add(-time.Second)
	replace := func(raw []byte) []byte {
		raw = bytes.ReplaceAll(raw, []byte(expires.UTC().Format(time.RFC3339Nano)), []byte(priorExpires.UTC().Format(time.RFC3339Nano)))
		return bytes.ReplaceAll(raw, []byte(issued.UTC().Format(time.RFC3339Nano)), []byte(priorIssued.UTC().Format(time.RFC3339Nano)))
	}
	body, intent, result = replace(body), replace(intent), replace(result)
	digest := sha256.Sum256(append([]byte("permit_issue|"+f.session.Account.ID+"|permit|"+id+"|"), body...))
	intent = bytes.ReplaceAll(intent, []byte(hex.EncodeToString(oldHash)), []byte(hex.EncodeToString(digest[:])))
	intentHash := sha256.Sum256(intent)
	receipt, err := json.Marshal(struct {
		Epoch  int64           `json:"epoch"`
		Hash   string          `json:"intent_sha256"`
		Result json.RawMessage `json:"result"`
	}{epoch, hex.EncodeToString(intentHash[:]), result})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	for _, table := range []string{"live_permit_requests", "live_operations"} {
		if _, err = tx.Exec(f.ctx, "ALTER TABLE app."+table+" DISABLE TRIGGER USER"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = tx.Exec(f.ctx, "UPDATE app.live_permit_requests SET issued_at=$2,expires_at=$3,body=$4 WHERE operation_id=$1", id, priorIssued, priorExpires, body); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(f.ctx, "UPDATE app.live_operations SET request_hash=$2,intent_body=$3,result_body=$4 WHERE id=$1", id, digest[:], intent, result); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"live_permit_requests", "live_operations"} {
		if _, err = tx.Exec(f.ctx, "ALTER TABLE app."+table+" ENABLE TRIGGER USER"); err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	// Matching synthetic historical receipts avoid a real minute-long fixture wait.
	f.journal.records[id+"intent"], f.journal.records[id+"applied"] = string(intent), string(receipt)
	if err = f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal("historical permit evidence", err)
	}
}

func TestDisposableLiveRegistrationResultAbortPreparation(t *testing.T) {
	f := newRegistrationFixture(t)
	permit := uuid.NewString()
	if _, err := f.store.IssuePermit(f.ctx, f.session, permit, f.class, live.PermitRequest{ExpectedRevision: 1, Purpose: "join"}); err != nil {
		t.Fatal(err)
	}
	id, err := f.store.PrepareRegistration(f.ctx, permit)
	if err != nil {
		t.Fatal(err)
	}
	w, won, err := f.store.ClaimRegistrationDispatch(f.ctx, id)
	if err != nil || !won {
		t.Fatal(won, err)
	}
	f.journal.failStage = "intent"
	result := live.RegistrationResult{Outcome: "approved", RegistrantID: "reg-aborted-result", Email: w.Email, Status: "approved", ObservedAt: time.Now().UTC()}
	if err = f.store.RecordRegistrationResult(f.ctx, id, result); !errors.Is(err, checkout.ErrPending) {
		t.Fatal(err)
	}
	f.journal.failStage = ""
	if next, err := f.store.PrepareRegistration(f.ctx, permit); err == nil || next != "" {
		t.Fatal("unresolved result replaced", next, err)
	}
	var aborted string
	if err = f.owner.QueryRow(f.ctx, "SELECT operation_id FROM app.live_registration_result_heads WHERE request_id=$1", id).Scan(&aborted); err != nil {
		t.Fatal(err)
	}
	f.abortRegistrationOperation(t, aborted)
	if next, err := f.store.PrepareRegistration(f.ctx, permit); err == nil || next != "" {
		t.Error("same permit reused aborted result request", next, err)
	}
	f.expirePermit(t, permit)
	freshPermit := uuid.NewString()
	if _, err = f.store.IssuePermit(f.ctx, f.session, freshPermit, f.class, live.PermitRequest{ExpectedRevision: 1, Purpose: "join"}); err != nil {
		t.Fatal(err)
	}
	next, err := f.store.PrepareRegistration(f.ctx, freshPermit)
	if err != nil || next == "" || next == id {
		t.Fatal("fresh same-session permit needs a result successor", next, err)
	}
	current, won, err := f.store.ClaimRegistrationDispatch(f.ctx, next)
	if err != nil || won || !current.Reconciliation || current.MutationOperationID != w.MutationOperationID {
		t.Fatal("read-only result successor", won, err)
	}
	result.ObservedAt = time.Now().UTC()
	if err = f.store.RecordRegistrationResult(f.ctx, next, result); err != nil {
		t.Fatal("successor readback", err)
	}
	var head string
	var permissions int
	if err = f.owner.QueryRow(f.ctx, "SELECT operation_id,(SELECT count(*) FROM app.live_registration_dispatches) FROM app.live_registration_result_heads WHERE request_id=$1", id).Scan(&head, &permissions); err != nil || head != aborted || permissions != 1 {
		t.Fatal("immutable abort and single dispatch", head, permissions, err)
	}
}

func TestDisposableLiveRegistrationUnresolvedResult(t *testing.T) {
	for _, stage := range []string{"intent", "applied"} {
		t.Run(stage, func(t *testing.T) {
			f := newRegistrationFixture(t)
			id, w := f.createRegistration(t)
			if _, won, err := f.store.ClaimRegistrationDispatch(f.ctx, id); err != nil || !won {
				t.Fatal(won, err)
			}
			f.journal.failStage = stage
			result := live.RegistrationResult{Outcome: "approved", RegistrantID: "reg-unresolved", Email: w.Email, Status: "approved", ObservedAt: time.Now().UTC()}
			if err := f.store.RecordRegistrationResult(f.ctx, id, result); !errors.Is(err, checkout.ErrPending) {
				t.Fatal(err)
			}
			if _, err := f.store.ChangeRegistration(f.ctx, f.session, uuid.NewString(), f.class, db.RegistrationChange{ExpectedRevision: 1, Action: "reconcile", OriginalRequestID: id}); err == nil {
				t.Fatal("unresolved result replaced")
			}
			f.journal.failStage = ""
			if err := f.store.RecordRegistrationResult(f.ctx, id, result); err != nil {
				t.Fatal("exact unresolved result recovery", err)
			}
		})
	}
}

func TestDisposableLiveRegistrationPreparationCannotRetryAbort(t *testing.T) {
	for _, phase := range []string{"request", "dispatch"} {
		t.Run(phase, func(t *testing.T) {
			f := newRegistrationFixture(t)
			permit := uuid.NewString()
			if _, err := f.store.IssuePermit(f.ctx, f.session, permit, f.class, live.PermitRequest{ExpectedRevision: 1, Purpose: "join"}); err != nil {
				t.Fatal(err)
			}
			if phase == "request" {
				f.journal.failStage = "intent"
			}
			id, err := f.store.PrepareRegistration(f.ctx, permit)
			if phase == "request" {
				if !errors.Is(err, checkout.ErrPending) || id != "" {
					t.Fatal("pending preparation", err)
				}
				if err = f.owner.QueryRow(f.ctx, "SELECT request_id FROM app.live_registration_permits WHERE permit_id=$1", permit).Scan(&id); err != nil {
					t.Fatal(err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			aborted := id
			if phase == "dispatch" {
				f.journal.failStage = "intent"
				if _, won, err := f.store.ClaimRegistrationDispatch(f.ctx, id); !errors.Is(err, checkout.ErrPending) || won {
					t.Fatal(won, err)
				}
				if err = f.owner.QueryRow(f.ctx, "SELECT id FROM app.live_operations WHERE kind='registration_dispatch' AND resource_id=$1", id).Scan(&aborted); err != nil {
					t.Fatal(err)
				}
			}
			f.journal.failStage = ""
			f.abortRegistrationOperation(t, aborted)
			if next, err := f.store.PrepareRegistration(f.ctx, permit); err == nil || next != "" {
				t.Fatal("same permit minted abort successor", next, err)
			}
			var count int
			if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_registration_requests").Scan(&count); err != nil || count != 1 {
				t.Fatal("timer created another generation", count, err)
			}
		})
	}
}

func TestDisposableLiveRegistrationConcurrentDispatch(t *testing.T) {
	f := newRegistrationFixture(t)
	id, _ := f.createRegistration(t)
	type outcome struct {
		won bool
		err error
	}
	results := make(chan outcome, 4)
	var group sync.WaitGroup
	for range 4 {
		group.Add(1)
		go func() {
			defer group.Done()
			_, won, err := f.store.ClaimRegistrationDispatch(f.ctx, id)
			results <- outcome{won, err}
		}()
	}
	group.Wait()
	close(results)
	wins := 0
	for result := range results {
		if result.err != nil && !errors.Is(result.err, live.ErrRecovery) && !errors.Is(result.err, live.ErrConflict) {
			t.Fatal(result.err)
		}
		if result.won {
			wins++
		}
	}
	var count int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_registration_dispatches WHERE request_id=$1", id).Scan(&count); err != nil || count != 1 || wins != 1 {
		t.Fatal("concurrent dispatch permission", count, wins, err)
	}
}

func TestDisposableLiveRegistrationCurrentPurchase(t *testing.T) {
	for _, change := range []string{"refund_retain", "refund_revoke", "dispute", "receipt"} {
		t.Run(change, func(t *testing.T) {
			f := newRegistrationFixture(t)
			id, w := f.createRegistration(t)
			if _, won, err := f.store.ClaimRegistrationDispatch(f.ctx, id); err != nil || !won {
				t.Fatal(won, err)
			}
			if err := f.store.RecordRegistrationResult(f.ctx, id, live.RegistrationResult{Outcome: "approved", RegistrantID: "reg-purchase", Email: w.Email, Status: "approved", ObservedAt: time.Now().UTC()}); err != nil {
				t.Fatal(err)
			}
			permit := uuid.NewString()
			if _, err := f.store.IssuePermit(f.ctx, f.session, permit, f.class, live.PermitRequest{ExpectedRevision: 1, Purpose: "join"}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.ConsumePermit(f.ctx, f.session, permit); err != nil {
				t.Fatal(err)
			}
			p := f.financeFixture.store
			switch change {
			case "refund_retain", "refund_revoke":
				refundID, claim, amount := uuid.NewString(), uuid.NewString(), int64(5000)
				treatment := payments.RefundRetain
				if change == "refund_revoke" {
					treatment = payments.RefundRevoke
				}
				if _, err := p.RequestRefund(f.ctx, f.session, f.order.Order.ID, refundID, finance.RequestRefund{Reason: "Synthetic entitlement test"}); err != nil {
					t.Fatal(err)
				}
				if _, err := p.DecideRefund(f.ctx, f.sa, refundID, uuid.NewString(), finance.DecideRefund{ExpectedRevision: 1, Decision: "approve", Reason: "Explicit synthetic access treatment", AmountPaise: &amount, AccessTreatment: &treatment}); err != nil {
					t.Fatal(err)
				}
				if _, err := p.ClaimRefundDispatch(f.ctx, f.sa, refundID, claim, finance.RevisionRequest{ExpectedRevision: 2}); err != nil {
					t.Fatal(err)
				}
				d, err := p.AuthorizeRefundDispatch(f.ctx, f.sa, refundID, claim)
				if err != nil {
					t.Fatal(err)
				}
				result := payments.RefundDetails{Refund: payments.ProviderRefund{ID: "rfnd_access", PaymentID: d.Request.PaymentID, Status: "processed", Total: d.Request.Total}, Receipt: refundID, MerchantContext: d.MerchantContext}
				if err = p.RecordRefundSubmission(f.ctx, refundID, claim, result); err != nil {
					t.Fatal(err)
				}
				observation := capturedObservation(f.order)
				observation.Refunds = []payments.ProviderRefund{result.Refund}
				observation.Payment.AmountRefundedPaise, observation.ProcessedRefundPaise = amount, amount
				if err = p.Observe(f.ctx, f.order.Order.ID, observation); err != nil {
					t.Fatal(err)
				}
			case "dispute":
				collection := reportCollection()
				collection.Disputes[0].PaymentID = "pay_local"
				collection.Disputes[0].Total = payments.Money{AmountPaise: f.order.Order.Quote.TotalPaise, Currency: "INR"}
				if err := p.RecordReconciliation(f.ctx, requestReport(t, f.financeFixture, f.sa), collection); err != nil {
					t.Fatal(err)
				}
				page, err := p.Disputes(f.ctx, f.sa, 10, "")
				if err != nil || len(page.Disputes) != 1 {
					t.Fatal("current dispute", err)
				}
				if _, err = p.ChangeDisputeAccess(f.ctx, f.sa, page.Disputes[0].ID, uuid.NewString(), finance.DisputeAccessRequest{ExpectedRevision: 1, Decision: "suspend", Reason: "Synthetic current access hold"}); err != nil {
					t.Fatal(err)
				}
			case "receipt":
				f.financeFixture.journal.mu.Lock()
				for key := range f.financeFixture.journal.records {
					delete(f.financeFixture.journal.records, key)
					break
				}
				f.financeFixture.journal.mu.Unlock()
			}
			got, err := f.store.LoadConsumedPermit(f.ctx, f.session, permit)
			if change == "refund_retain" {
				if err != nil || got.RegistrantID != "reg-purchase" {
					t.Fatal("explicit retained access", err)
				}
			} else if err == nil || got.PermitID != "" {
				t.Fatal("invalid purchase evidence released work", err)
			}
		})
	}
}
