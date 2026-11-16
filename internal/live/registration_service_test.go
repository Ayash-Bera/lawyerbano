package live

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

const serviceRequest = "095d022c-490c-4001-9c7c-33004c99fe78"

func registrationWork() RegistrationWork {
	w := serviceWork()
	return RegistrationWork{OperationID: serviceRequest, MutationOperationID: serviceRequest, ClassID: w.ClassID, AccountID: w.AccountID, SessionID: w.SessionID, ClassRevision: w.ClassRevision, Authority: w.Authority, ProviderAccountID: w.ProviderAccountID, MeetingID: w.MeetingID, Email: w.Email, FirstName: "Test", LastName: "Learner", Action: "create", ExpectedMeeting: w.ExpectedMeeting, AlternativeHostEmails: w.AlternativeHostEmails}
}

type registrationRepoFixture struct {
	mu                     sync.Mutex
	work                   RegistrationWork
	loads, claims          int
	winner                 bool
	loadErr, errorOnRecord error
	onLoad                 func(int, *RegistrationWork)
	onClaim                func(*RegistrationWork)
	results                []RegistrationResult
}

func (r *registrationRepoFixture) LoadRegistrationWork(_ context.Context, id string) (RegistrationWork, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.loads++
	if id != serviceRequest {
		return RegistrationWork{}, ErrValidation
	}
	if r.onLoad != nil {
		r.onLoad(r.loads, &r.work)
	}
	return r.work, r.loadErr
}
func (r *registrationRepoFixture) ClaimRegistrationDispatch(_ context.Context, id string) (RegistrationWork, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.claims++
	won := r.winner && !r.work.Dispatched
	r.work.Dispatched = true
	if r.onClaim != nil {
		r.onClaim(&r.work)
	}
	return r.work, won, nil
}
func (r *registrationRepoFixture) RecordRegistrationResult(_ context.Context, id string, result RegistrationResult) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if id != serviceRequest {
		return ErrValidation
	}
	r.results = append(r.results, result)
	return r.errorOnRecord
}

type registrationProviderFixture struct {
	mu                   sync.Mutex
	calls                []string
	meeting              MeetingSnapshot
	registrant           Registrant
	created              *Registrant
	mutationErr, readErr error
	page                 func(string, string) (RegistrantPage, error)
	after                func(string)
}

func registrationProvider() *registrationProviderFixture {
	return &registrationProviderFixture{meeting: serviceMeeting(), registrant: Registrant{MeetingID: "98765432101", ID: "reg-1", Email: "learner@example.com", FirstName: "Test", LastName: "Learner", Status: "pending", Token: "private-token", ObservedAt: serviceTime}}
}
func (p *registrationProviderFixture) called(name string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, name)
	if p.after != nil {
		p.after(name)
	}
}
func (p *registrationProviderFixture) ReadMeeting(_ context.Context, id string) (MeetingSnapshot, error) {
	p.called("meeting:" + id)
	return p.meeting, nil
}
func (p *registrationProviderFixture) CreateRegistrant(_ context.Context, spec RegistrationSpec) (Registrant, error) {
	p.called("create:" + spec.MeetingID + ":" + spec.Email + ":" + spec.FirstName + ":" + spec.LastName)
	if p.created != nil {
		return *p.created, p.mutationErr
	}
	return p.registrant, p.mutationErr
}
func (p *registrationProviderFixture) ReadRegistrant(_ context.Context, meeting, id string) (Registrant, error) {
	p.called("read:" + meeting + ":" + id)
	return p.registrant, p.readErr
}
func (p *registrationProviderFixture) SetRegistrantStatus(_ context.Context, meeting, id, email, status string) error {
	p.called("status:" + meeting + ":" + id + ":" + email + ":" + status)
	return p.mutationErr
}
func (p *registrationProviderFixture) ListRegistrants(_ context.Context, meeting, status, token string) (RegistrantPage, error) {
	p.called("list:" + meeting + ":" + status + ":" + token)
	if p.page != nil {
		return p.page(status, token)
	}
	items := []Registrant{}
	if status == p.registrant.Status {
		items = append(items, p.registrant)
	}
	return RegistrantPage{Registrants: items, Terminal: true}, nil
}

func TestRegistrationServiceCreatesOnceAndReadsCanonicalResult(t *testing.T) {
	r := &registrationRepoFixture{work: registrationWork(), winner: true}
	p := registrationProvider()
	s := NewRegistrationService(r, p, func() time.Time { return serviceTime })
	if err := s.Process(context.Background(), serviceRequest); err != nil {
		t.Fatal(err)
	}
	if r.claims != 1 || len(r.results) != 1 || r.results[0] != (RegistrationResult{Outcome: "pending", RegistrantID: "reg-1", Email: "learner@example.com", Status: "pending", ObservedAt: serviceTime}) {
		t.Fatalf("unexpected durable result: %#v", r.results)
	}
	if strings.Join(p.calls, "|") != "meeting:98765432101|create:98765432101:learner@example.com:Test:Learner|read:98765432101:reg-1" {
		t.Fatal("mutation/readback sequence")
	}
	if err := s.Process(context.Background(), serviceRequest); err != nil {
		t.Fatal(err)
	}
	if strings.Count(strings.Join(p.calls, "|"), "create:") != 1 || r.claims != 1 {
		t.Fatal("replayed mutation")
	}
	encoded, _ := json.Marshal(r.results)
	if strings.Contains(string(encoded), "private-") {
		t.Fatal("secret persisted")
	}
}

func TestRegistrationServiceLosingClaimOnlyReconciles(t *testing.T) {
	r := &registrationRepoFixture{work: registrationWork()}
	p := registrationProvider()
	if err := NewRegistrationService(r, p, func() time.Time { return serviceTime }).Process(context.Background(), serviceRequest); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(p.calls, "|"), "create:") || strings.Contains(strings.Join(p.calls, "|"), "status:") || len(r.results) != 1 || r.results[0].Outcome != "pending" {
		t.Fatal("loser mutated or failed reconciliation")
	}
}

func TestRegistrationServiceAlternativeReadbackIdentity(t *testing.T) {
	for name, test := range serviceAlternativeReadbacks() {
		t.Run(name, func(t *testing.T) {
			r := &registrationRepoFixture{work: registrationWork(), winner: true}
			r.work.ExpectedMeeting.AlternativeHosts = []string{"staff-2", "staff-3"}
			r.work.AlternativeHostEmails = []string{"staff@example.com", "other@example.com"}
			p := registrationProvider()
			p.meeting.Settings.AlternativeHosts = test.values
			if err := NewRegistrationService(r, p, func() time.Time { return serviceTime }).Process(context.Background(), serviceRequest); err != nil {
				t.Fatal(err)
			}
			if len(r.results) != 1 {
				t.Fatal("missing single durable result")
			}
			if !test.allowed {
				if r.results[0].Outcome != "held" || r.results[0].ReasonCode != "binding_conflict" || r.claims != 0 || len(p.calls) != 1 {
					t.Fatal("unbound alternatives dispatched registration")
				}
				return
			}
			if r.results[0] != (RegistrationResult{Outcome: "pending", RegistrantID: "reg-1", Email: "learner@example.com", Status: "pending", ObservedAt: serviceTime}) || r.claims != 1 {
				t.Fatal("bound alternatives denied registration")
			}
			if strings.Join(p.calls, "|") != "meeting:98765432101|create:98765432101:learner@example.com:Test:Learner|read:98765432101:reg-1" {
				t.Fatal("mutation/readback sequence changed")
			}
		})
	}
}

func TestRegistrationServiceUnknownMutationDoesNotRetry(t *testing.T) {
	r := &registrationRepoFixture{work: registrationWork(), winner: true}
	p := registrationProvider()
	p.mutationErr = &ProviderError{HTTPStatus: 409, OutcomeUnknown: true}
	if err := NewRegistrationService(r, p, func() time.Time { return serviceTime }).Process(context.Background(), serviceRequest); err != nil {
		t.Fatal(err)
	}
	if len(r.results) != 1 || r.results[0].Outcome != "unknown" || r.results[0].ReasonCode != "provider_uncertain" || strings.Count(strings.Join(p.calls, "|"), "create:") != 1 {
		t.Fatal("unknown write was treated as success or replayed")
	}
}

func TestRegistrationServiceSeparatesManualCreateAndApproval(t *testing.T) {
	for _, tc := range []struct {
		name, action, status, outcome string
		readErr                       error
	}{
		{"approve", "approve", "approved", "approved", nil},
		{"cancel", "cancel", "denied", "canceled", nil},
		{"absent", "cancel", "", "canceled", &ProviderError{HTTPStatus: 404}},
		{"approve_absent", "approve", "", "unknown", &ProviderError{HTTPStatus: 404}},
		{"uncertain_absent", "cancel", "", "unknown", &ProviderError{HTTPStatus: 404, OutcomeUnknown: true}},
		{"approve_pending", "approve", "pending", "unknown", nil},
		{"cancel_approved", "cancel", "approved", "unknown", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &registrationRepoFixture{work: registrationWork(), winner: true}
			r.work.Action = tc.action
			r.work.RegistrantID = "reg-1"
			p := registrationProvider()
			p.registrant.Status = tc.status
			p.readErr = tc.readErr
			err := NewRegistrationService(r, p, func() time.Time { return serviceTime }).Process(context.Background(), serviceRequest)
			if err != nil || len(r.results) != 1 || r.results[0].Outcome != tc.outcome {
				t.Fatalf("unexpected status result: %v %#v", err, r.results)
			}
			if strings.Count(strings.Join(p.calls, "|"), "status:") != 1 || !strings.HasSuffix(strings.Join(p.calls, "|"), "read:98765432101:reg-1") {
				t.Fatal("missing one-shot status readback")
			}
			if tc.name == "absent" && r.results[0].Status != "absent" {
				t.Fatal("404 lacked absent evidence")
			}
		})
	}
	for _, bad := range []string{"status", "name"} {
		t.Run("post_"+bad, func(t *testing.T) {
			r := &registrationRepoFixture{work: registrationWork(), winner: true}
			p := registrationProvider()
			created := p.registrant
			if bad == "status" {
				created.Status = "approved"
			} else {
				created.FirstName = "Other"
			}
			p.created = &created
			err := NewRegistrationService(r, p, func() time.Time { return serviceTime }).Process(context.Background(), serviceRequest)
			if err != nil || len(r.results) != 1 || r.results[0].Outcome != "held" || r.results[0].ReasonCode != "binding_conflict" || strings.Contains(strings.Join(p.calls, "|"), "read:") {
				t.Fatal("noncanonical manual creation accepted")
			}
		})
	}
	t.Run("optional_last_name", func(t *testing.T) {
		r := &registrationRepoFixture{work: registrationWork(), winner: true}
		r.work.LastName = ""
		p := registrationProvider()
		p.registrant.LastName = ""
		err := NewRegistrationService(r, p, func() time.Time { return serviceTime }).Process(context.Background(), serviceRequest)
		if err != nil || len(r.results) != 1 || r.results[0].Outcome != "pending" {
			t.Fatalf("valid absent last name: %v", err)
		}
	})
}

func TestRegistrationServiceRechecksEveryWaitAndNeverFabricatesAuthorityResults(t *testing.T) {
	for _, reconcile := range []bool{false, true} {
		last := 6
		if reconcile {
			last = 7
		}
		for stage := 2; stage <= last; stage++ {
			t.Run(fmt.Sprintf("%t/%d", reconcile, stage), func(t *testing.T) {
				r := &registrationRepoFixture{work: registrationWork(), winner: true}
				r.work.Reconciliation = reconcile
				p := registrationProvider()
				r.onLoad = func(n int, w *RegistrationWork) {
					if n == stage {
						w.Authority.PasswordReset = "changed"
					}
				}
				err := NewRegistrationService(r, p, func() time.Time { return serviceTime }).Process(context.Background(), serviceRequest)
				if err != ErrRecovery || len(r.results) != 0 {
					t.Fatalf("changed work produced result: %v", err)
				}
			})
		}
	}
	t.Run("claim_changes_original", func(t *testing.T) {
		r := &registrationRepoFixture{work: registrationWork(), winner: true}
		r.onClaim = func(w *RegistrationWork) { w.MutationOperationID = serviceClass }
		p := registrationProvider()
		err := NewRegistrationService(r, p, func() time.Time { return serviceTime }).Process(context.Background(), serviceRequest)
		if err != ErrRecovery || len(r.results) != 0 || strings.Contains(strings.Join(p.calls, "|"), "create:") {
			t.Fatal("claim replaced original mutation")
		}
	})
	for _, stage := range []string{"live_parent_deadline", "context_after_write", "unknown_diagnostic", "record_failure"} {
		t.Run(stage, func(t *testing.T) {
			r := &registrationRepoFixture{work: registrationWork(), winner: true}
			p := registrationProvider()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch stage {
			case "live_parent_deadline":
				p.mutationErr = fmt.Errorf("private-token: %w", context.DeadlineExceeded)
			case "context_after_write":
				p.after = func(call string) {
					if strings.HasPrefix(call, "create:") {
						cancel()
					}
				}
			case "unknown_diagnostic":
				p.mutationErr = errors.New("private-provider-diagnostic")
			case "record_failure":
				r.errorOnRecord = fmt.Errorf("private-token: %w", ErrRecovery)
			}
			err := NewRegistrationService(r, p, func() time.Time { return serviceTime }).Process(ctx, serviceRequest)
			if stage == "unknown_diagnostic" {
				if err != nil || len(r.results) != 1 || r.results[0].ReasonCode != "provider_unavailable" {
					t.Fatal("unsafe unknown result")
				}
			} else if err == nil || strings.Contains(err.Error(), "private") {
				t.Fatal("unsafe cancellation/recovery")
			}
			if stage == "live_parent_deadline" && (ctx.Err() != nil || err != context.DeadlineExceeded || len(r.results) != 0) {
				t.Fatal("child deadline fabricated result")
			}
			if stage == "context_after_write" && len(r.results) != 0 {
				t.Fatal("canceled write fabricated result")
			}
			if stage == "record_failure" && len(r.results) != 1 {
				t.Fatal("record retry")
			}
		})
	}
}

func TestRegistrationServiceBoundsUnknownCreateSearch(t *testing.T) {
	for _, mode := range []string{"zero", "multiple", "repeat", "duplicate", "contradictory", "limit", "foreign", "stored_conflict", "partial_error"} {
		t.Run(mode, func(t *testing.T) {
			r := &registrationRepoFixture{work: registrationWork()}
			r.work.Reconciliation = true
			r.work.MutationOperationID = servicePermit
			p := registrationProvider()
			pages := 0
			if mode == "stored_conflict" {
				r.work.RegistrantID = "old-reg"
			}
			p.page = func(status, token string) (RegistrantPage, error) {
				pages++
				v := p.registrant
				v.Status = status
				page := RegistrantPage{Registrants: []Registrant{}, Terminal: true}
				switch mode {
				case "zero":
					return page, nil
				case "multiple":
					if status == "pending" {
						other := v
						other.ID = "reg-2"
						page.Registrants = []Registrant{v, other}
					}
				case "repeat":
					page.NextPageToken = "repeat"
					page.Terminal = false
				case "duplicate":
					page.Registrants = []Registrant{v}
				case "contradictory":
					page.NextPageToken = "more"
				case "limit":
					page.NextPageToken = fmt.Sprint(pages)
					page.Terminal = false
				case "foreign":
					v.MeetingID = "98765432102"
					page.Registrants = []Registrant{v}
				case "stored_conflict":
					if status == "pending" {
						page.Registrants = []Registrant{v}
					}
				case "partial_error":
					if status == "pending" {
						return RegistrantPage{}, &ProviderError{HTTPStatus: 503}
					}
					page.Registrants = []Registrant{v}
				}
				return page, nil
			}
			err := NewRegistrationService(r, p, func() time.Time { return serviceTime }).Process(context.Background(), serviceRequest)
			if err != nil || len(r.results) != 1 {
				t.Fatalf("search result: %v %#v", err, r.results)
			}
			wantOutcome, wantReason := "unknown", "incomplete_search"
			switch mode {
			case "multiple":
				wantReason = "multiple_matches"
			case "limit":
				wantOutcome = "held"
				wantReason = "registration_limit"
			case "stored_conflict":
				wantOutcome = "held"
				wantReason = "binding_conflict"
			case "partial_error":
				wantReason = "provider_unavailable"
			}
			if r.results[0].Outcome != wantOutcome || r.results[0].ReasonCode != wantReason || r.claims != 0 || strings.Contains(strings.Join(p.calls, "|"), "create:") || strings.Contains(strings.Join(p.calls, "|"), "status:") || strings.Contains(strings.Join(p.calls, "|"), "read:") {
				t.Fatalf("unsafe reconciliation: %#v", r.results)
			}
			if mode == "limit" && pages != 100 {
				t.Fatalf("page budget=%d", pages)
			}
		})
	}
}

func TestRegistrationServiceConcurrentClaimsNeverRepeatMutation(t *testing.T) {
	r := &registrationRepoFixture{work: registrationWork(), winner: true}
	p := registrationProvider()
	s := NewRegistrationService(r, p, func() time.Time { return serviceTime })
	var wg sync.WaitGroup
	results := make(chan error, 12)
	for range 12 {
		wg.Add(1)
		go func() { defer wg.Done(); results <- s.Process(context.Background(), serviceRequest) }()
	}
	wg.Wait()
	close(results)
	for err := range results {
		if err != nil && err != ErrRecovery {
			t.Fatal(err)
		}
	}
	if strings.Count(strings.Join(p.calls, "|"), "create:") != 1 {
		t.Fatal("concurrent duplicate mutation")
	}
}

func TestRegistrationServiceClaimWaitCannotReuseStaleMeeting(t *testing.T) {
	r := &registrationRepoFixture{work: registrationWork(), winner: true}
	p := registrationProvider()
	now := serviceTime
	r.onClaim = func(*RegistrationWork) { now = serviceTime.Add(15*time.Minute + time.Second) }
	err := NewRegistrationService(r, p, func() time.Time { return now }).Process(context.Background(), serviceRequest)
	if err != nil || len(r.results) != 1 || r.results[0].Outcome != "held" || strings.Contains(strings.Join(p.calls, "|"), "create:") {
		t.Fatal("stale meeting authorized a mutation after claim wait")
	}
}

func TestRegistrationServiceRejectsMalformedWorkAndUnsafeMeetingBeforeClaim(t *testing.T) {
	for name, change := range map[string]func(*RegistrationWork){"operation": func(w *RegistrationWork) { w.OperationID = serviceClass },
		"original":    func(w *RegistrationWork) { w.MutationOperationID = "bad" },
		"class":       func(w *RegistrationWork) { w.ClassID = "bad" },
		"account":     func(w *RegistrationWork) { w.AccountID = "bad" },
		"session":     func(w *RegistrationWork) { w.SessionID = "bad" },
		"revision":    func(w *RegistrationWork) { w.ClassRevision = 0 },
		"authority":   func(w *RegistrationWork) { w.Authority.AccountID = serviceClass },
		"action":      func(w *RegistrationWork) { w.Action = "deny" },
		"registrant":  func(w *RegistrationWork) { w.Action = "approve" },
		"email":       func(w *RegistrationWork) { w.Email = "Learner@example.com" },
		"name":        func(w *RegistrationWork) { w.FirstName = strings.Repeat("ক", 65) },
		"alternative": func(w *RegistrationWork) { w.AlternativeHostEmails = nil }} {
		t.Run(name, func(t *testing.T) {
			r := &registrationRepoFixture{work: registrationWork(), winner: true}
			change(&r.work)
			p := registrationProvider()
			err := NewRegistrationService(r, p, func() time.Time { return serviceTime }).Process(context.Background(), serviceRequest)
			if err != ErrRecovery || r.claims != 0 || len(p.calls) != 0 || len(r.results) != 0 {
				t.Fatal("malformed work escaped recovery boundary")
			}
		})
	}
	for _, field := range []string{"binding", "settings", "clock", "alternative"} {
		t.Run(field, func(t *testing.T) {
			r := &registrationRepoFixture{work: registrationWork(), winner: true}
			p := registrationProvider()
			switch field {
			case "binding":
				p.meeting.OwnerID = "foreign"
			case "settings":
				p.meeting.Settings.JoinBeforeHost = servicePtr(true)
			case "clock":
				p.meeting.ObservedAt = serviceTime.Add(time.Second)
			case "alternative":
				p.meeting.Settings.AlternativeHosts = []string{"owner-1"}
			}
			err := NewRegistrationService(r, p, func() time.Time { return serviceTime }).Process(context.Background(), serviceRequest)
			if err != nil || r.claims != 0 || len(r.results) != 1 || r.results[0].ReasonCode != "binding_conflict" || len(p.calls) != 1 {
				t.Fatal("unsafe meeting authorized claim")
			}
		})
	}
}

func TestRegistrationServiceSearchExactlyHundredPagesCanComplete(t *testing.T) {
	r := &registrationRepoFixture{work: registrationWork()}
	r.work.Reconciliation = true
	p := registrationProvider()
	pages := 0
	p.page = func(status, token string) (RegistrantPage, error) {
		pages++
		if status == "approved" && pages < 98 {
			return RegistrantPage{Registrants: []Registrant{}, NextPageToken: fmt.Sprint(pages)}, nil
		}
		rows := []Registrant{}
		if status == "pending" {
			rows = append(rows, p.registrant)
		}
		return RegistrantPage{Registrants: rows, Terminal: true}, nil
	}
	err := NewRegistrationService(r, p, func() time.Time { return serviceTime }).Process(context.Background(), serviceRequest)
	if err != nil || pages != 100 || len(r.results) != 1 || r.results[0].Outcome != "pending" {
		t.Fatalf("complete bounded search rejected: %v pages=%d", err, pages)
	}
}

func TestRegistrationServiceRejectsInvalidRequestAndMissingDependencies(t *testing.T) {
	for _, mode := range []string{"id", "nil_context", "nil_service", "nil_repo", "nil_provider", "nil_clock"} {
		t.Run(mode, func(t *testing.T) {
			r := &registrationRepoFixture{work: registrationWork()}
			p := registrationProvider()
			s := NewRegistrationService(r, p, func() time.Time { return serviceTime })
			ctx := context.Background()
			id := serviceRequest
			want := ErrUnavailable
			switch mode {
			case "id":
				id = "bad"
				want = ErrValidation
			case "nil_context":
				ctx = nil
				want = ErrValidation
			case "nil_service":
				s = nil
			case "nil_repo":
				var missing *registrationRepoFixture
				s.repository = missing
			case "nil_provider":
				var missing *registrationProviderFixture
				s.provider = missing
			case "nil_clock":
				s.now = nil
			}
			if err := s.Process(ctx, id); err != want || r.loads != 0 {
				t.Fatal("unsafe process input")
			}
		})
	}
}

func TestRegistrationServicePreservesCanonicalObservationAndChecksFinalWait(t *testing.T) {
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprint(late), func(t *testing.T) {
			r := &registrationRepoFixture{work: registrationWork(), winner: true}
			r.work.Action = "approve"
			r.work.RegistrantID = "reg-1"
			p := registrationProvider()
			p.registrant.Status = "approved"
			p.registrant.ObservedAt = serviceTime.Add(-10 * time.Minute)
			now := serviceTime
			if late {
				r.onLoad = func(n int, _ *RegistrationWork) {
					if n == 6 {
						now = serviceTime.Add(6 * time.Minute)
					}
				}
			}
			err := NewRegistrationService(r, p, func() time.Time { return now }).Process(context.Background(), serviceRequest)
			if err != nil || len(r.results) != 1 {
				t.Fatalf("result: %v", err)
			}
			if late {
				if r.results[0].Outcome != "unknown" || r.results[0].ReasonCode != "readback_mismatch" {
					t.Fatal("stale final observation confirmed")
				}
			} else if r.results[0].Outcome != "approved" || !r.results[0].ObservedAt.Equal(p.registrant.ObservedAt) {
				t.Fatal("provider observation time replaced")
			}
		})
	}
}
