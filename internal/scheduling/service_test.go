package scheduling

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
)

const scheduleRequest = "10000000-0000-4000-8000-000000000001"

type scheduleRepo struct {
	w                            Work
	claim                        bool
	loads, claims, records       int
	results                      []Result
	contexts                     []context.Context
	onLoad                       func(*scheduleRepo)
	onClaim                      func(*scheduleRepo)
	loadErr, claimErr, recordErr error
}

func (r *scheduleRepo) LoadScheduleWork(ctx context.Context, _ string) (Work, error) {
	r.contexts = append(r.contexts, ctx)
	r.loads++
	if r.onLoad != nil {
		r.onLoad(r)
	}
	return r.w, r.loadErr
}
func (r *scheduleRepo) ClaimScheduleDispatch(ctx context.Context, _ string) (Work, bool, error) {
	r.contexts = append(r.contexts, ctx)
	r.claims++
	if r.claim {
		r.w.Dispatched = true
	}
	if r.onClaim != nil {
		r.onClaim(r)
	}
	return r.w, r.claim, r.claimErr
}
func (r *scheduleRepo) RecordScheduleResult(ctx context.Context, _ string, result Result) error {
	r.contexts = append(r.contexts, ctx)
	r.records++
	r.results = append(r.results, result)
	return r.recordErr
}

type scheduleProvider struct {
	meeting                                           live.MeetingSnapshot
	pages                                             []live.MeetingPage
	calls                                             []string
	contexts                                          []context.Context
	specs                                             []live.MeetingSpec
	tokens                                            []string
	after                                             func(string)
	createErr, updateErr, deleteErr, readErr, listErr error
	deleted                                           bool
	readByID                                          map[string]live.MeetingSnapshot
}

func (p *scheduleProvider) call(ctx context.Context, name string) {
	p.contexts = append(p.contexts, ctx)
	p.calls = append(p.calls, name)
	if p.after != nil {
		p.after(name)
	}
}
func (p *scheduleProvider) CreateMeeting(ctx context.Context, s live.MeetingSpec) (live.MeetingSnapshot, error) {
	p.specs = append(p.specs, s)
	p.call(ctx, "create")
	return p.meeting, p.createErr
}
func (p *scheduleProvider) UpdateMeeting(ctx context.Context, _ string, s live.MeetingSpec) error {
	p.specs = append(p.specs, s)
	p.call(ctx, "update")
	return p.updateErr
}
func (p *scheduleProvider) DeleteMeeting(ctx context.Context, _ string) error {
	p.call(ctx, "delete")
	p.deleted = p.deleteErr == nil
	return p.deleteErr
}
func (p *scheduleProvider) ReadMeeting(ctx context.Context, id string) (live.MeetingSnapshot, error) {
	p.call(ctx, "read")
	if p.deleted && p.readErr == nil {
		return live.MeetingSnapshot{}, &live.ProviderError{HTTPStatus: 404}
	}
	if m, ok := p.readByID[id]; ok {
		return m, p.readErr
	}
	return p.meeting, p.readErr
}
func (p *scheduleProvider) ListMeetings(ctx context.Context, _ string, token string) (live.MeetingPage, error) {
	p.tokens = append(p.tokens, token)
	p.call(ctx, "list")
	if p.listErr != nil {
		return live.MeetingPage{}, p.listErr
	}
	if len(p.pages) == 0 {
		return live.MeetingPage{Meetings: []live.MeetingSnapshot{}, Terminal: true}, nil
	}
	page := p.pages[0]
	p.pages = p.pages[1:]
	return page, nil
}

func scheduleFixture() (*scheduleRepo, *scheduleProvider, *time.Time) {
	now := time.Date(2030, 1, 2, 8, 0, 0, 0, time.UTC)
	sub := "10000000-0000-4000-8000-000000000004"
	w := Work{OperationID: scheduleRequest, MutationOperationID: scheduleRequest, ClassID: "10000000-0000-4000-8000-000000000002", ClassRevision: 3, Kind: "create",
		Authority:       live.Authority{AccountID: "10000000-0000-4000-8000-000000000005", Issuer: "https://identity.example/", Subject: "auth0|operator"},
		Proposal:        Proposal{Title: "Contract law", StartsAt: now.Add(2 * time.Hour), EndsAt: now.Add(4 * time.Hour), HostAccountID: "10000000-0000-4000-8000-000000000006", InstructorID: "10000000-0000-4000-8000-000000000003", SubstituteID: &sub},
		ProviderOwnerID: "owner-1", ProviderInstructorID: "teacher-1", ProviderSubstituteID: "sub-1", ProviderAccountID: "account-1", CorrelationID: "lb:original-request", ProviderInstructorEmail: "teacher@example.com", ProviderSubstituteEmail: "sub@example.com"}
	no, approval, recording := false, 1, "cloud"
	m := live.MeetingSnapshot{ID: "98765432101", UUID: "occurrence-one=", OwnerID: w.ProviderOwnerID, Topic: w.Proposal.Title, Correlation: w.CorrelationID, Status: "waiting", Timezone: "UTC", Type: 2, StartsAt: w.Proposal.StartsAt, DurationMinutes: 120, ObservedAt: now, Password: "private-password",
		Settings: live.MeetingSettings{UsePMI: &no, JoinBeforeHost: &no, ApprovalType: &approval, AutoRecording: &recording, AlternativeHosts: []string{"TEACHER@example.com", "sub-1"}, RegistrantNotifications: &no, RegistrantConfirmation: &no, AlternativeHostNotifications: &no}}
	return &scheduleRepo{w: w, claim: true}, &scheduleProvider{meeting: m}, &now
}

func TestScheduleWinningClaimUsesIDsAndIndependentReadback(t *testing.T) {
	for _, kind := range []string{"create", "replace", "reschedule", "substitute"} {
		t.Run(kind, func(t *testing.T) {
			r, p, now := scheduleFixture()
			r.w.Kind = kind
			if kind == "reschedule" || kind == "substitute" {
				r.w.ProviderMeetingID = p.meeting.ID
			}
			if kind == "substitute" {
				r.w.EffectiveFrom = r.w.Proposal.StartsAt
				r.w.EffectiveUntil = r.w.Proposal.EndsAt
			}
			ctx := context.WithValue(context.Background(), struct{}{}, "context-marker")
			if err := NewService(r, p, func() time.Time { return *now }).Process(ctx, scheduleRequest); err != nil {
				t.Fatal(err)
			}
			mutation := "create"
			if kind == "reschedule" || kind == "substitute" {
				mutation = "update"
			}
			if !reflect.DeepEqual(p.calls, []string{mutation, "read"}) || r.claims != 1 || r.records != 1 || r.results[0].Outcome != "scheduled" || r.results[0].ReasonCode != "" {
				t.Fatalf("wrong result/calls: %+v %v", r.results, p.calls)
			}
			if !reflect.DeepEqual(p.specs[0].AlternativeHosts, []string{"teacher-1", "sub-1"}) || p.specs[0].Correlation != r.w.CorrelationID {
				t.Fatal("provider spec not frozen to trusted IDs")
			}
			for _, got := range append(r.contexts, p.contexts...) {
				if got != ctx {
					t.Fatal("caller context replaced")
				}
			}
		})
	}
}

func TestScheduleRecoveryNeverRepeatsMutation(t *testing.T) {
	for _, mode := range []string{"dispatched", "reconciliation", "lost_claim"} {
		t.Run(mode, func(t *testing.T) {
			r, p, now := scheduleFixture()
			r.claim = false
			switch mode {
			case "dispatched":
				r.w.Dispatched = true
			case "reconciliation":
				r.w.Reconciliation = true
				r.w.MutationOperationID = "10000000-0000-4000-8000-000000000007"
			}
			p.pages = []live.MeetingPage{{Meetings: []live.MeetingSnapshot{p.meeting}, Terminal: true}}
			if err := NewService(r, p, func() time.Time { return *now }).Process(context.Background(), scheduleRequest); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(p.calls, []string{"list", "read"}) || r.records != 1 || r.results[0].Outcome != "scheduled" {
				t.Fatalf("recovery mutated or skipped readback: %v", p.calls)
			}
		})
	}
}

func TestScheduleResultRetainsReadbackObservation(t *testing.T) {
	for _, mode := range []string{"create", "reschedule", "reconciliation"} {
		t.Run(mode, func(t *testing.T) {
			r, p, now := scheduleFixture()
			if mode == "reschedule" {
				r.w.Kind, r.w.ProviderMeetingID = "reschedule", p.meeting.ID
			}
			if mode == "reconciliation" {
				r.w.Reconciliation, r.w.Dispatched = true, true
				r.w.ProviderMeetingID = p.meeting.ID
			}
			observed := p.meeting.ObservedAt
			p.after = func(call string) {
				if call == "read" {
					*now = now.Add(time.Second)
				}
			}
			if err := NewService(r, p, func() time.Time { return *now }).Process(context.Background(), scheduleRequest); err != nil {
				t.Fatal(err)
			}
			if r.records != 1 || r.results[0].Outcome != "scheduled" || !r.results[0].ObservedAt.Equal(observed) || !r.results[0].Meeting.ObservedAt.Equal(observed) {
				t.Fatal("scheduled result replaced readback observation", r.results)
			}
			want := []string{"create", "read"}
			if mode == "reschedule" {
				want = []string{"update", "read"}
			}
			if mode == "reconciliation" {
				want = []string{"read"}
			}
			if !reflect.DeepEqual(p.calls, want) {
				t.Fatal("unexpected provider calls", p.calls)
			}
		})
	}
}

func TestScheduleSubstituteUsesReservationWindow(t *testing.T) {
	for _, tc := range []struct {
		name, kind       string
		from, until      time.Duration
		reconcile, valid bool
	}{
		{"preparation start", "substitute", -PrepareWindow, 0, false, true},
		{"class start", "substitute", 0, 0, false, true},
		{"read-only preparation", "substitute", -PrepareWindow, 0, true, true},
		{"cancel retained interval", "cancel", -PrepareWindow, 0, false, true},
		{"before preparation", "substitute", -PrepareWindow - time.Minute, 0, false, false},
		{"after reservation", "substitute", -PrepareWindow, time.Minute, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, p, now := scheduleFixture()
			r.w.Kind, r.w.ProviderMeetingID = tc.kind, p.meeting.ID
			r.w.EffectiveFrom = r.w.Proposal.StartsAt.Add(tc.from)
			r.w.EffectiveUntil = r.w.Proposal.EndsAt.Add(tc.until)
			r.w.Reconciliation, r.w.Dispatched = tc.reconcile, tc.reconcile
			err := NewService(r, p, func() time.Time { return *now }).Process(context.Background(), scheduleRequest)
			if !tc.valid {
				if !errors.Is(err, live.ErrRecovery) || r.claims != 0 || r.records != 0 || len(p.calls) != 0 {
					t.Fatal("invalid reservation interval reached an effect")
				}
				return
			}
			if err != nil || r.records != 1 {
				t.Fatal("valid reservation interval refused", err)
			}
			want, outcome, claims := []string{"update", "read"}, "scheduled", 1
			if tc.reconcile {
				want, claims = []string{"read"}, 0
			}
			if tc.kind == "cancel" {
				want, outcome = []string{"read", "delete", "read"}, "canceled"
			}
			if !reflect.DeepEqual(p.calls, want) || r.claims != claims || r.results[0].Outcome != outcome {
				t.Fatal("reservation processing changed dispatch or readback")
			}
		})
	}
}

func TestScheduleCreateRecoverySearchBoundsAndAmbiguity(t *testing.T) {
	for _, name := range []string{"zero", "multiple", "repeat_token", "duplicate", "oversize", "unterminated", "unrelated", "two_pages"} {
		t.Run(name, func(t *testing.T) {
			r, p, now := scheduleFixture()
			r.w.Dispatched = true
			m := p.meeting
			switch name {
			case "zero":
			case "multiple":
				other := m
				other.ID = "98765432102"
				p.pages = []live.MeetingPage{{Meetings: []live.MeetingSnapshot{m, other}, Terminal: true}}
				p.readByID = map[string]live.MeetingSnapshot{m.ID: m, other.ID: other}
			case "duplicate":
				p.pages = []live.MeetingPage{{Meetings: []live.MeetingSnapshot{m}, NextPageToken: "page2"}, {Meetings: []live.MeetingSnapshot{m}, Terminal: true}}
			case "repeat_token":
				p.pages = []live.MeetingPage{{NextPageToken: "same"}, {NextPageToken: "same"}}
			case "oversize":
				p.pages = []live.MeetingPage{{Meetings: make([]live.MeetingSnapshot, 101), Terminal: true}}
			case "unterminated":
				for i := 0; i < 101; i++ {
					p.pages = append(p.pages, live.MeetingPage{NextPageToken: strings.Repeat("p", i+1)})
				}
			case "unrelated":
				m.Type = 3
				m.StartsAt = time.Time{}
				m.DurationMinutes = 0
				p.pages = []live.MeetingPage{{Meetings: []live.MeetingSnapshot{m}, Terminal: true}}
			case "two_pages":
				p.pages = []live.MeetingPage{{NextPageToken: "page2"}, {Meetings: []live.MeetingSnapshot{m}, Terminal: true}}
			}
			if err := NewService(r, p, func() time.Time { return *now }).Process(context.Background(), scheduleRequest); err != nil {
				t.Fatal(err)
			}
			if r.records != 1 || r.claims != 0 {
				t.Fatal("recovery did not record exactly once")
			}
			want := "unknown"
			if name == "two_pages" {
				want = "scheduled"
			}
			if r.results[0].Outcome != want {
				t.Fatalf("unexpected recovery outcome %+v", r.results[0])
			}
			if name == "multiple" && r.results[0].ReasonCode != "multiple_matches" {
				t.Fatal("multiple verified candidates not classified")
			}
			for _, call := range p.calls {
				if call == "create" || call == "update" || call == "delete" {
					t.Fatal("recovery mutated provider")
				}
			}
			if len(p.tokens) > 100 {
				t.Fatal("search exceeded page budget")
			}
		})
	}
}

func TestScheduleReadbackRejectsConflictsAndUnknownSettings(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*live.MeetingSnapshot)
	}{
		{"owner", func(m *live.MeetingSnapshot) { m.OwnerID = "foreign" }},
		{"type", func(m *live.MeetingSnapshot) { m.Type = 8 }},
		{"topic", func(m *live.MeetingSnapshot) { m.Topic = "Changed" }},
		{"correlation", func(m *live.MeetingSnapshot) { m.Correlation = "other" }},
		{"clock", func(m *live.MeetingSnapshot) { m.StartsAt = m.StartsAt.Add(time.Minute) }},
		{"timezone", func(m *live.MeetingSnapshot) { m.Timezone = "Asia/Kolkata" }},
		{"duration", func(m *live.MeetingSnapshot) { m.DurationMinutes++ }},
		{"stale", func(m *live.MeetingSnapshot) {
			m.ObservedAt = m.ObservedAt.Add(-HostEvidenceLifetime - time.Nanosecond)
		}},
		{"future", func(m *live.MeetingSnapshot) { m.ObservedAt = m.ObservedAt.Add(time.Nanosecond) }},
		{"settings_missing", func(m *live.MeetingSnapshot) { m.Settings.UsePMI = nil }},
		{"recording_missing", func(m *live.MeetingSnapshot) { m.Settings.AutoRecording = nil }},
		{"notification", func(m *live.MeetingSnapshot) { yes := true; m.Settings.RegistrantNotifications = &yes }},
		{"alternative_extra", func(m *live.MeetingSnapshot) {
			m.Settings.AlternativeHosts = append(m.Settings.AlternativeHosts, "foreign")
		}},
		{"alternative_duplicate_identity", func(m *live.MeetingSnapshot) {
			m.Settings.AlternativeHosts = []string{"teacher-1", "TEACHER@example.com", "sub-1"}
		}},
		{"started", func(m *live.MeetingSnapshot) { m.Status = "started" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, p, now := scheduleFixture()
			tc.change(&p.meeting)
			if err := NewService(r, p, func() time.Time { return *now }).Process(context.Background(), scheduleRequest); err != nil {
				t.Fatal(err)
			}
			if r.records != 1 || r.results[0].Outcome == "scheduled" {
				t.Fatalf("unverified readback accepted: %s", tc.name)
			}
		})
	}
}

func TestScheduleCancellationNeedsFreshWaitingEvidenceAndPrePreparationClock(t *testing.T) {
	for _, mode := range []string{"before", "boundary", "after", "started", "finished", "unknown_status", "missing_status", "read_wait", "reload_wait", "absent_recovery_before", "absent_recovery_late"} {
		t.Run(mode, func(t *testing.T) {
			r, p, now := scheduleFixture()
			r.w.Kind = "cancel"
			r.w.ProviderMeetingID = p.meeting.ID
			cutoff := r.w.Proposal.StartsAt.Add(-PrepareWindow)
			switch mode {
			case "before":
				*now = cutoff.Add(-time.Nanosecond)
			case "boundary":
				*now = cutoff
			case "after":
				*now = cutoff.Add(time.Nanosecond)
			case "started", "finished":
				p.meeting.Status = mode
			case "unknown_status":
				p.meeting.Status = "future"
			case "missing_status":
				p.meeting.Status = ""
			case "read_wait":
				p.after = func(call string) {
					if call == "read" {
						*now = cutoff
					}
				}
			case "reload_wait":
				r.onLoad = func(r *scheduleRepo) {
					if len(p.calls) > 0 {
						*now = cutoff
					}
				}
			case "absent_recovery_before", "absent_recovery_late":
				r.w.Dispatched = true
				p.readErr = &live.ProviderError{HTTPStatus: 404}
				if mode == "absent_recovery_late" {
					*now = cutoff
				}
			}
			p.meeting.ObservedAt = *now
			if err := NewService(r, p, func() time.Time { return *now }).Process(context.Background(), scheduleRequest); err != nil {
				t.Fatal(err)
			}
			if r.records != 1 {
				t.Fatal("missing cancellation result")
			}
			if mode == "before" || mode == "absent_recovery_before" {
				got := r.results[0]
				if got.Outcome != "canceled" || got.ReasonCode != "provider_absent" || got.Meeting.ID != r.w.ProviderMeetingID || got.Meeting.OwnerID != r.w.ProviderOwnerID || got.Meeting.Status != "absent" || got.Meeting.Password != "" || !got.Meeting.ObservedAt.Equal(got.ObservedAt) {
					t.Fatalf("bad absence result %+v", got)
				}
			} else {
				if r.results[0].Outcome != "held" || p.deleted {
					t.Fatalf("unsafe delete or cancellation: %+v calls%v", r.results[0], p.calls)
				}
			}
		})
	}
}

func TestScheduleCurrentWorkFencesEveryProviderWait(t *testing.T) {
	for _, stage := range []string{"claim", "create", "read", "list", "delete", "final"} {
		t.Run(stage, func(t *testing.T) {
			r, p, now := scheduleFixture()
			if stage == "list" {
				r.w.Dispatched = true
				p.pages = []live.MeetingPage{{Meetings: []live.MeetingSnapshot{p.meeting}, Terminal: true}}
			}
			if stage == "delete" {
				r.w.Kind = "cancel"
				r.w.ProviderMeetingID = p.meeting.ID
			}
			if stage == "claim" {
				r.onClaim = func(r *scheduleRepo) { r.w.ClassRevision++ }
			}
			p.after = func(call string) {
				if call == stage {
					r.w.Authority.Subject = "changed"
				}
			}
			if stage == "final" {
				r.onLoad = func(r *scheduleRepo) {
					if len(p.calls) >= 2 {
						r.loadErr = identity.ErrForbidden
					}
				}
			}
			err := NewService(r, p, func() time.Time { return *now }).Process(context.Background(), scheduleRequest)
			if err == nil || r.records != 0 {
				t.Fatalf("stale work recorded: %v", err)
			}
			if stage == "claim" && len(p.calls) != 0 {
				t.Fatal("changed claim dispatched")
			}
		})
	}
}

func TestScheduleProviderAndRepositoryFailuresStaySafe(t *testing.T) {
	for _, stage := range []string{"load", "claim", "mutation_unknown", "read", "record", "child_canceled", "child_deadline", "parent_canceled"} {
		t.Run(stage, func(t *testing.T) {
			r, p, now := scheduleFixture()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			secret := errors.New("private-provider-marker")
			switch stage {
			case "load":
				r.loadErr = secret
			case "claim":
				r.claimErr = secret
			case "mutation_unknown":
				p.createErr = errors.Join(secret, &live.ProviderError{OutcomeUnknown: true})
			case "read":
				p.readErr = secret
			case "record":
				r.recordErr = secret
			case "child_canceled":
				p.createErr = errors.Join(secret, context.Canceled)
			case "child_deadline":
				p.createErr = errors.Join(secret, context.DeadlineExceeded)
			case "parent_canceled":
				p.after = func(string) { cancel() }
			}
			err := NewService(r, p, func() time.Time { return *now }).Process(ctx, scheduleRequest)
			if err != nil && strings.Contains(err.Error(), "private-provider-marker") {
				t.Fatal("raw diagnostic escaped")
			}
			if stage == "mutation_unknown" || stage == "read" {
				if err != nil || r.records != 1 || r.results[0].Outcome != "unknown" {
					t.Fatalf("provider failure not held: %v", err)
				}
			} else if err == nil {
				t.Fatal("failure swallowed")
			}
			if strings.HasPrefix(stage, "child_") || stage == "parent_canceled" {
				if r.records != 0 {
					t.Fatal("cancellation recorded result")
				}
			}
			mutations := 0
			for _, call := range p.calls {
				if call == "create" {
					mutations++
				}
			}
			if mutations > 1 {
				t.Fatal("mutation retried")
			}
		})
	}
}

func TestScheduleRejectsInvalidWorkAndConfigurationWithoutProviderCalls(t *testing.T) {
	for _, change := range []func(*Work){func(w *Work) { w.OperationID = "other" }, func(w *Work) { w.MutationOperationID = "" }, func(w *Work) { w.ClassRevision = 0 }, func(w *Work) { w.Kind = "end" }, func(w *Work) { w.Authority.AccountID = "" }, func(w *Work) { w.Proposal.StartsAt = w.Proposal.StartsAt.Add(time.Second) }, func(w *Work) { w.Proposal.EndsAt = w.Proposal.StartsAt.Add(9 * time.Hour) }, func(w *Work) { w.ProviderOwnerID = "../owner" }, func(w *Work) { w.CorrelationID = "" }, func(w *Work) { w.ProviderInstructorEmail = "invalid" }} {
		r, p, now := scheduleFixture()
		change(&r.w)
		if err := NewService(r, p, func() time.Time { return *now }).Process(context.Background(), scheduleRequest); !errors.Is(err, live.ErrRecovery) || len(p.calls) != 0 || r.claims != 0 || r.records != 0 {
			t.Fatalf("invalid work accepted: %v", err)
		}
	}
	r, p, now := scheduleFixture()
	for _, s := range []*Service{nil, NewService(nil, p, func() time.Time { return *now }), NewService(r, nil, func() time.Time { return *now }), NewService(r, p, nil)} {
		if err := s.Process(context.Background(), scheduleRequest); !errors.Is(err, live.ErrUnavailable) {
			t.Fatalf("nil config: %v", err)
		}
	}
	if err := NewService(r, p, func() time.Time { return *now }).Process(context.Background(), "bad-id"); !errors.Is(err, live.ErrValidation) {
		t.Fatal("invalid request ID accepted")
	}
}

func TestScheduleInvalidClockAfterAuthorityWaitCannotDispatch(t *testing.T) {
	for _, kind := range []string{"create", "cancel"} {
		t.Run(kind, func(t *testing.T) {
			r, p, now := scheduleFixture()
			r.w.Kind = kind
			if kind == "cancel" {
				r.w.ProviderMeetingID = p.meeting.ID
			}
			r.onLoad = func(r *scheduleRepo) {
				if (kind == "create" && r.loads == 2) || (kind == "cancel" && r.loads == 3) {
					*now = time.Time{}
				}
			}
			err := NewService(r, p, func() time.Time { return *now }).Process(context.Background(), scheduleRequest)
			if !errors.Is(err, live.ErrRecovery) || r.records != 0 {
				t.Fatalf("invalid decision clock accepted: %v", err)
			}
			for _, call := range p.calls {
				if call == "create" || call == "delete" {
					t.Fatal("invalid clock authorized mutation")
				}
			}
		})
	}
}

func TestScheduleFinalEvidenceFreshnessAndOwnerAlternativeMapping(t *testing.T) {
	for _, mode := range []string{"exact_lifetime", "ages_during_final_load", "owner_instructor", "owner_substitute"} {
		t.Run(mode, func(t *testing.T) {
			r, p, now := scheduleFixture()
			switch mode {
			case "exact_lifetime":
				p.meeting.ObservedAt = now.Add(-HostEvidenceLifetime)
			case "ages_during_final_load":
				r.onLoad = func(r *scheduleRepo) {
					if r.loads == 5 {
						*now = now.Add(HostEvidenceLifetime + time.Nanosecond)
					}
				}
			case "owner_instructor":
				r.w.ProviderInstructorID = r.w.ProviderOwnerID
				p.meeting.Settings.AlternativeHosts = []string{"SUB@example.com"}
			case "owner_substitute":
				r.w.ProviderSubstituteID = r.w.ProviderOwnerID
				p.meeting.Settings.AlternativeHosts = []string{"teacher-1"}
			}
			if err := NewService(r, p, func() time.Time { return *now }).Process(context.Background(), scheduleRequest); err != nil {
				t.Fatal(err)
			}
			if r.records != 1 {
				t.Fatal("missing final result")
			}
			want := "scheduled"
			if mode == "ages_during_final_load" {
				want = "unknown"
			}
			if r.results[0].Outcome != want {
				t.Fatalf("freshness/mapping mismatch: %+v", r.results[0])
			}
			for _, id := range p.specs[0].AlternativeHosts {
				if id == r.w.ProviderOwnerID {
					t.Fatal("owner submitted as alternative")
				}
			}
		})
	}
}

func TestScheduleDispatchedUpdateOnlyReadsExistingBinding(t *testing.T) {
	r, p, now := scheduleFixture()
	r.w.Kind = "reschedule"
	r.w.ProviderMeetingID = p.meeting.ID
	r.w.Dispatched = true
	if err := NewService(r, p, func() time.Time { return *now }).Process(context.Background(), scheduleRequest); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(p.calls, []string{"read"}) || r.claims != 0 || r.records != 1 || r.results[0].Outcome != "scheduled" {
		t.Fatalf("update replayed or not recovered: %v", p.calls)
	}
}

func TestScheduleDispatchRecoveryWinnerPreservesMutationAndReplay(t *testing.T) {
	const successor = "10000000-0000-4000-8000-000000000007"
	for _, tc := range []struct {
		kind    string
		initial []string
		replay  []string
		outcome string
	}{
		{"create", []string{"create", "read"}, []string{"list", "read"}, "scheduled"},
		{"reschedule", []string{"update", "read"}, []string{"read"}, "scheduled"},
		{"cancel", []string{"read", "delete", "read"}, []string{"read"}, "canceled"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			r, p, now := scheduleFixture()
			r.w.OperationID, r.w.DispatchRecovery, r.w.Kind = successor, true, tc.kind
			if tc.kind != "create" {
				r.w.ProviderMeetingID = p.meeting.ID
			}
			original := freezeWork(r.w)
			s := NewService(r, p, func() time.Time { return *now })
			if err := s.Process(context.Background(), successor); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(p.calls, tc.initial) || r.claims != 1 || r.records != 1 || r.results[0].Outcome != tc.outcome {
				t.Fatalf("successor did not dispatch original mutation once: calls=%v claims=%d results=%+v", p.calls, r.claims, r.results)
			}
			original.Dispatched = true
			if !reflect.DeepEqual(r.w, original) || r.w.MutationOperationID != scheduleRequest {
				t.Fatal("dispatch changed the original work identity or proposal")
			}
			if tc.kind != "cancel" {
				want := live.MeetingSpec{OwnerID: "owner-1", Topic: "Contract law", Correlation: "lb:original-request", StartsAt: time.Date(2030, 1, 2, 10, 0, 0, 0, time.UTC), DurationMinutes: 120, AlternativeHosts: []string{"teacher-1", "sub-1"}}
				if len(p.specs) != 1 || !reflect.DeepEqual(p.specs[0], want) {
					t.Fatalf("successor changed provider spec: %+v", p.specs)
				}
			}
			p.pages = []live.MeetingPage{{Meetings: []live.MeetingSnapshot{p.meeting}, Terminal: true}}
			if err := s.Process(context.Background(), successor); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(p.calls, append(tc.initial, tc.replay...)) || r.claims != 1 || r.records != 2 || r.results[1].Outcome != tc.outcome {
				t.Fatalf("successor replay repeated mutation: calls=%v claims=%d results=%+v", p.calls, r.claims, r.results)
			}
		})
	}
}

func TestScheduleDispatchRecoveryFlagDoesNotGrantDispatch(t *testing.T) {
	for _, kind := range []string{"create", "reschedule", "cancel"} {
		for _, mode := range []string{"dispatched", "lost_claim", "lost_claim_dispatched"} {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				r, p, now := scheduleFixture()
				r.w.OperationID = "10000000-0000-4000-8000-000000000007"
				r.w.DispatchRecovery, r.w.Kind = true, kind
				if kind != "create" {
					r.w.ProviderMeetingID = p.meeting.ID
				}
				r.claim = false
				r.w.Dispatched = mode == "dispatched"
				if mode == "lost_claim_dispatched" {
					r.onClaim = func(r *scheduleRepo) { r.w.Dispatched = true }
				}
				p.pages = []live.MeetingPage{{Meetings: []live.MeetingSnapshot{p.meeting}, Terminal: true}}
				if err := NewService(r, p, func() time.Time { return *now }).Process(context.Background(), r.w.OperationID); err != nil {
					t.Fatal(err)
				}
				wantCalls := []string{"read"}
				if kind == "create" {
					wantCalls = []string{"list", "read"}
				}
				wantClaims := 1
				if mode == "dispatched" {
					wantClaims = 0
				}
				if !reflect.DeepEqual(p.calls, wantCalls) || r.claims != wantClaims || r.records != 1 {
					t.Fatalf("flag authorized mutation without winning claim: calls=%v claims=%d records=%d", p.calls, r.claims, r.records)
				}
			})
		}
	}
}

func TestScheduleDispatchRecoveryRejectsInvalidProvenance(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		recovery, reconcile, sameID bool
	}{
		{"unflagged_successor", false, false, false},
		{"flagged_original", true, false, true},
		{"flagged_reconciliation", true, true, false},
		{"flagged_original_reconciliation", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, p, now := scheduleFixture()
			r.w.DispatchRecovery, r.w.Reconciliation = tc.recovery, tc.reconcile
			if !tc.sameID {
				r.w.OperationID = "10000000-0000-4000-8000-000000000007"
			}
			err := NewService(r, p, func() time.Time { return *now }).Process(context.Background(), r.w.OperationID)
			if !errors.Is(err, live.ErrRecovery) || r.claims != 0 || len(p.calls) != 0 || r.records != 0 {
				t.Fatalf("invalid recovery provenance accepted: err=%v claims=%d calls=%v records=%d", err, r.claims, p.calls, r.records)
			}
		})
	}
}

func TestScheduleDispatchRecoveryFlagCannotChangeAcrossWait(t *testing.T) {
	for _, stage := range []string{"claim", "before_mutation", "create", "read", "final"} {
		t.Run(stage, func(t *testing.T) {
			r, p, now := scheduleFixture()
			r.w.OperationID = "10000000-0000-4000-8000-000000000007"
			r.w.DispatchRecovery = true
			switch stage {
			case "claim":
				r.onClaim = func(r *scheduleRepo) { r.w.DispatchRecovery = false }
			case "before_mutation", "final":
				r.onLoad = func(r *scheduleRepo) {
					if (stage == "before_mutation" && r.loads == 2) || (stage == "final" && r.loads == 5) {
						r.w.DispatchRecovery = false
					}
				}
			default:
				p.after = func(call string) {
					if call == stage {
						r.w.DispatchRecovery = false
					}
				}
			}
			err := NewService(r, p, func() time.Time { return *now }).Process(context.Background(), r.w.OperationID)
			if !errors.Is(err, live.ErrConflict) || r.records != 0 {
				t.Fatalf("changed recovery provenance escaped fence: err=%v records=%d", err, r.records)
			}
			if (stage == "claim" || stage == "before_mutation") && len(p.calls) != 0 {
				t.Fatalf("changed flag authorized dispatch: %v", p.calls)
			}
		})
	}
}
