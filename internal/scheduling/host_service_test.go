package scheduling

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
)

type hostRepo struct {
	check          HostCheck
	loads, records int
	saved          live.HostFacts
	contexts       []context.Context
	onLoad         func(*hostRepo)
	err, recordErr error
}

func (r *hostRepo) LoadHostCheck(ctx context.Context, _ string) (HostCheck, error) {
	r.contexts = append(r.contexts, ctx)
	r.loads++
	if r.onLoad != nil {
		r.onLoad(r)
	}
	return r.check, r.err
}
func (r *hostRepo) RecordHostFacts(ctx context.Context, _ string, f live.HostFacts) error {
	r.contexts = append(r.contexts, ctx)
	r.records++
	r.saved = f
	return r.recordErr
}

type hostProvider struct {
	facts live.HostFacts
	calls int
	ctx   context.Context
	err   error
	after func()
}

func (p *hostProvider) ReadHost(ctx context.Context, id string) (live.HostFacts, error) {
	p.calls++
	p.ctx = ctx
	if p.after != nil {
		p.after()
	}
	return p.facts, p.err
}
func hostFixture() (*hostRepo, *hostProvider) {
	r, _, _ := scheduleFixture()
	return &hostRepo{check: HostCheck{OperationID: scheduleRequest, HostID: r.w.Proposal.HostAccountID, HostRevision: 1, ProviderAccountID: r.w.ProviderAccountID, ProviderUserID: r.w.ProviderOwnerID, Authority: r.w.Authority}}, &hostProvider{facts: live.HostFacts{AccountID: r.w.ProviderAccountID, UserID: r.w.ProviderOwnerID, Email: "host@example.com", ObservedAt: time.Now().UTC()}}
}

func TestHostServiceRecordsActualDisabledAndNullableFacts(t *testing.T) {
	r, p := hostFixture()
	ctx := context.WithValue(context.Background(), struct{}{}, "host-context")
	if err := NewHostService(r, p).Process(ctx, scheduleRequest); err != nil {
		t.Fatal(err)
	}
	if p.calls != 1 || r.loads != 2 || r.records != 1 || r.saved.Active || r.saved.Licensed || r.saved.Capacity != nil || r.saved.CloudRecording != nil || r.saved.ParticipantNotice != nil {
		t.Fatal("actual unknown facts replaced by positive defaults")
	}
	for _, got := range append(r.contexts, p.ctx) {
		if got != ctx {
			t.Fatal("host context replaced")
		}
	}
}
func TestHostServiceRejectsForeignStaleAndChangedEvidence(t *testing.T) {
	for _, mode := range []string{"account", "user", "stale", "future", "capacity", "email", "work_change", "authority", "child_cancel", "parent_cancel", "record_error"} {
		t.Run(mode, func(t *testing.T) {
			r, p := hostFixture()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch mode {
			case "account":
				p.facts.AccountID = "foreign"
			case "user":
				p.facts.UserID = "foreign"
			case "stale":
				p.facts.ObservedAt = p.facts.ObservedAt.Add(-HostEvidenceLifetime - time.Second)
			case "future":
				p.facts.ObservedAt = p.facts.ObservedAt.Add(time.Minute)
			case "capacity":
				n := -1
				p.facts.Capacity = &n
			case "email":
				p.facts.Email = "invalid"
			case "work_change":
				p.after = func() { r.check.HostRevision++ }
			case "authority":
				r.onLoad = func(r *hostRepo) {
					if r.loads == 2 {
						r.err = identity.ErrForbidden
					}
				}
			case "child_cancel":
				p.err = errors.Join(context.Canceled, errors.New("private-provider-marker"))
			case "parent_cancel":
				p.after = cancel
			case "record_error":
				r.recordErr = errors.New("private-provider-marker")
			}
			err := NewHostService(r, p).Process(ctx, scheduleRequest)
			if err == nil || strings.Contains(err.Error(), "private-provider-marker") {
				t.Fatalf("unsafe host result: %v", err)
			}
			if mode != "record_error" && r.records != 0 {
				t.Fatal("invalid host evidence recorded")
			}
		})
	}
}
func TestHostServiceRejectsMalformedWorkAndNilConfiguration(t *testing.T) {
	r, p := hostFixture()
	r.check.HostRevision = 0
	if err := NewHostService(r, p).Process(context.Background(), scheduleRequest); !errors.Is(err, live.ErrRecovery) || p.calls != 0 {
		t.Fatalf("invalid host work: %v", err)
	}
	for _, s := range []*HostService{nil, NewHostService(nil, p), NewHostService(r, nil)} {
		if err := s.Process(context.Background(), scheduleRequest); !errors.Is(err, live.ErrUnavailable) {
			t.Fatalf("nil host config: %v", err)
		}
	}
}
