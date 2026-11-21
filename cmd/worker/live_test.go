package main

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
)

const liveJobKey = "a0000000-0000-4000-8000-000000000001"
const liveRegistrationKey = "a0000000-0000-4000-8000-000000000002"

type liveTestContextKey string

type liveDeliveryStore struct {
	calls       []string
	message     jobs.Message
	beginCtx    context.Context
	deliveryCtx context.Context
	prepareKey  string
	processKey  string
	prepared    string
	begin       func(context.Context) (context.Context, error)
	prepare     func(context.Context) (string, error)
	process     func(context.Context) error
	complete    func(context.Context) error
}

func (s *liveDeliveryStore) BeginLiveDelivery(ctx context.Context, message jobs.Message) (context.Context, error) {
	s.calls = append(s.calls, "begin")
	s.message, s.beginCtx = message, ctx
	var err error
	s.deliveryCtx = context.WithValue(ctx, liveTestContextKey("delivery"), "bound")
	if s.begin != nil {
		s.deliveryCtx, err = s.begin(s.deliveryCtx)
	}
	return s.deliveryCtx, err
}

func (s *liveDeliveryStore) PrepareRegistration(ctx context.Context, key string) (string, error) {
	s.calls = append(s.calls, "prepare")
	s.prepareKey = key
	if ctx != s.deliveryCtx {
		return "", errors.New("delivery context replaced")
	}
	if s.prepare != nil {
		return s.prepare(ctx)
	}
	return s.prepared, nil
}

func (s *liveDeliveryStore) CompleteLiveDelivery(ctx context.Context) error {
	s.calls = append(s.calls, "complete")
	if ctx != s.deliveryCtx {
		return errors.New("delivery context replaced")
	}
	if s.complete != nil {
		return s.complete(ctx)
	}
	return nil
}

func liveWorkerFixture(t *testing.T) (*liveDeliveryStore, liveJobHandler) {
	t.Helper()
	s := &liveDeliveryStore{prepared: liveRegistrationKey}
	processor := func(name string) func(context.Context, string) error {
		return func(ctx context.Context, key string) error {
			s.calls = append(s.calls, name)
			s.processKey = key
			if ctx != s.deliveryCtx || ctx.Value(liveTestContextKey("delivery")) != "bound" {
				t.Fatal("domain call lost exact delivery context")
			}
			if s.process != nil {
				return s.process(ctx)
			}
			return nil
		}
	}
	return s, liveJobHandler{store: s, intake: true, scheduling: true, joining: true, discovery: true,
		event: processor("event"), host: processor("host"), schedule: processor("schedule"), registration: processor("registration"), recording: processor("recording"), prepareDiscovery: processor("discovery")}
}

func liveMessage(kind string) jobs.Message {
	return jobs.Message{ID: 17, ReadCount: 1, Kind: kind, OperationKey: liveJobKey}
}

func TestLiveWorkerRoutesOneDelivery(t *testing.T) {
	for _, tc := range []struct {
		kind, target string
		calls        []string
	}{
		{"live_webhook", liveJobKey, []string{"begin", "event", "complete"}},
		{"live_host", liveJobKey, []string{"begin", "host", "complete"}},
		{"live_schedule", liveJobKey, []string{"begin", "schedule", "complete"}},
		{"live_registration", liveJobKey, []string{"begin", "registration", "complete"}},
		{"live_permit_registration", liveRegistrationKey, []string{"begin", "prepare", "registration", "complete"}},
		{"live_recording", liveJobKey, []string{"begin", "recording", "complete"}},
		{"live_media_prepare", liveJobKey, []string{"begin", "discovery", "complete"}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			s, h := liveWorkerFixture(t)
			message := liveMessage(tc.kind)
			message.ReadCount = jobs.MaxDeliveries
			if err := h.Handle(context.Background(), message); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(s.calls, tc.calls) || s.processKey != tc.target || s.message != message {
				t.Fatalf("wrong delivery: calls=%v key=%s message=%+v", s.calls, s.processKey, s.message)
			}
			if tc.kind == "live_permit_registration" && s.prepareKey != liveJobKey {
				t.Fatal("permit key replaced before preparation")
			}
			if !errors.Is(s.beginCtx.Err(), context.Canceled) {
				t.Fatal("handler did not release its child context")
			}
		})
	}
}

func TestLiveWorkerClosedFlagsAndMissingDependencies(t *testing.T) {
	for _, kind := range []string{"live_webhook", "live_host", "live_schedule", "live_registration", "live_permit_registration", "live_recording"} {
		for flags := 0; flags < 8; flags++ {
			t.Run(fmt.Sprintf("%s/flags%d", kind, flags), func(t *testing.T) {
				s, h := liveWorkerFixture(t)
				h.intake, h.scheduling, h.joining = flags&1 != 0, flags&2 != 0, flags&4 != 0
				allowed := flags&1 != 0
				if kind != "live_webhook" && kind != "live_recording" {
					allowed = allowed && flags&2 != 0
				}
				if kind == "live_registration" || kind == "live_permit_registration" {
					allowed = allowed && flags&4 != 0
				}
				err := h.Handle(context.Background(), liveMessage(kind))
				if allowed && err != nil {
					t.Fatal(err)
				}
				if !allowed && (!errors.Is(err, live.ErrUnavailable) || len(s.calls) != 0) {
					t.Fatalf("closed flags executed: err=%v calls=%v", err, s.calls)
				}
			})
		}
		for _, missing := range []string{"store", "typed_nil_store", "function"} {
			t.Run(kind+"/"+missing, func(t *testing.T) {
				s, h := liveWorkerFixture(t)
				switch missing {
				case "store":
					h.store = nil
				case "typed_nil_store":
					h.store = (*liveDeliveryStore)(nil)
				case "function":
					h.event, h.host, h.schedule, h.registration, h.recording = nil, nil, nil, nil, nil
				}
				if err := h.Handle(context.Background(), liveMessage(kind)); !errors.Is(err, live.ErrUnavailable) || len(s.calls) != 0 {
					t.Fatalf("missing dependency executed: err=%v calls=%v", err, s.calls)
				}
			})
		}
	}
}

func TestLiveWorkerRejectsInvalidQueueContract(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*jobs.Message)
	}{
		{"zero_id", func(m *jobs.Message) { m.ID = 0 }},
		{"negative_id", func(m *jobs.Message) { m.ID = -1 }},
		{"zero_reads", func(m *jobs.Message) { m.ReadCount = 0 }},
		{"negative_reads", func(m *jobs.Message) { m.ReadCount = -1 }},
		{"exhausted", func(m *jobs.Message) { m.ReadCount = jobs.MaxDeliveries + 1 }},
		{"empty_key", func(m *jobs.Message) { m.OperationKey = "" }},
		{"nil_uuid", func(m *jobs.Message) { m.OperationKey = "00000000-0000-0000-0000-000000000000" }},
		{"uppercase", func(m *jobs.Message) { m.OperationKey = strings.ToUpper(liveJobKey) }},
		{"compact", func(m *jobs.Message) { m.OperationKey = strings.ReplaceAll(liveJobKey, "-", "") }},
		{"space", func(m *jobs.Message) { m.OperationKey += " " }},
		{"malformed", func(m *jobs.Message) { m.OperationKey = "invalid" }},
		{"unknown_kind", func(m *jobs.Message) { m.Kind = "live_other" }},
		{"empty_kind", func(m *jobs.Message) { m.Kind = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, h := liveWorkerFixture(t)
			m := liveMessage("live_schedule")
			tc.change(&m)
			if err := h.Handle(context.Background(), m); !errors.Is(err, jobs.ErrInvalidContract) || len(s.calls) != 0 {
				t.Fatalf("invalid message executed: err=%v calls=%v", err, s.calls)
			}
		})
	}
	s, h := liveWorkerFixture(t)
	if err := h.Handle(nil, liveMessage("live_schedule")); !errors.Is(err, jobs.ErrInvalidContract) || len(s.calls) != 0 {
		t.Fatal("nil caller context accepted")
	}
}

func TestLiveWorkerPreparationOutcomes(t *testing.T) {
	for _, key := range []string{"", "invalid", strings.ToUpper(liveRegistrationKey), "00000000-0000-0000-0000-000000000000"} {
		t.Run(key, func(t *testing.T) {
			s, h := liveWorkerFixture(t)
			s.prepared = key
			err := h.Handle(context.Background(), liveMessage("live_permit_registration"))
			want := []string{"begin", "prepare"}
			if key == "" {
				want = append(want, "complete")
				if err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, jobs.ErrInvalidContract) {
				t.Fatalf("invalid prepared operation accepted: %v", err)
			}
			if !reflect.DeepEqual(s.calls, want) || s.processKey != "" {
				t.Fatalf("unexpected prepared effect: %v", s.calls)
			}
		})
	}
}

func TestLiveWorkerBoundsAndPreservesDeliveryContext(t *testing.T) {
	for _, short := range []bool{false, true} {
		t.Run(fmt.Sprint(short), func(t *testing.T) {
			s, h := liveWorkerFixture(t)
			parent := context.WithValue(context.Background(), liveTestContextKey("caller"), "original")
			limit := time.Now().Add(20 * time.Second)
			if short {
				var cancel context.CancelFunc
				parent, cancel = context.WithTimeout(parent, time.Second)
				defer cancel()
				limit, _ = parent.Deadline()
			}
			s.begin = func(ctx context.Context) (context.Context, error) {
				deadline, ok := ctx.Deadline()
				if !ok || time.Until(deadline) > 20*time.Second || (short && !deadline.Equal(limit)) || ctx.Value(liveTestContextKey("caller")) != "original" {
					t.Fatal("caller deadline or value lost")
				}
				child, cancel := context.WithDeadline(ctx, deadline.Add(-time.Millisecond))
				t.Cleanup(cancel)
				return context.WithValue(child, liveTestContextKey("delivery"), "bound"), nil
			}
			if err := h.Handle(parent, liveMessage("live_host")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

type extendedLiveContext struct{ context.Context }

func (c extendedLiveContext) Deadline() (time.Time, bool) {
	deadline, ok := c.Context.Deadline()
	return deadline.Add(time.Second), ok
}

func TestLiveWorkerRejectsInvalidDeliveryContext(t *testing.T) {
	for _, mode := range []string{"nil", "unbounded", "extended", "detached"} {
		t.Run(mode, func(t *testing.T) {
			s, h := liveWorkerFixture(t)
			s.begin = func(ctx context.Context) (context.Context, error) {
				switch mode {
				case "nil":
					return nil, nil
				case "unbounded":
					return context.Background(), nil
				case "extended":
					return extendedLiveContext{ctx}, nil
				default:
					deadline, _ := ctx.Deadline()
					detached, cancel := context.WithDeadline(context.Background(), deadline)
					t.Cleanup(cancel)
					return detached, nil
				}
			}
			if err := h.Handle(context.Background(), liveMessage("live_schedule")); !errors.Is(err, live.ErrUnavailable) || !reflect.DeepEqual(s.calls, []string{"begin"}) {
				t.Fatalf("invalid delivery context executed: err=%v calls=%v", err, s.calls)
			}
		})
	}
}

func TestLiveWorkerCancellationStopsAtEachWait(t *testing.T) {
	for _, stage := range []string{"before", "begin", "prepare", "empty_prepare", "process", "complete"} {
		for _, cancelWho := range []string{"caller", "delivery"} {
			t.Run(stage+"/"+cancelWho, func(t *testing.T) {
				s, h := liveWorkerFixture(t)
				parent, cancelParent := context.WithCancel(context.Background())
				defer cancelParent()
				cancelWait := cancelParent
				s.begin = func(ctx context.Context) (context.Context, error) {
					child, cancelChild := context.WithCancel(ctx)
					t.Cleanup(cancelChild)
					if cancelWho == "delivery" {
						cancelWait = cancelChild
					}
					if stage == "begin" {
						cancelWait()
					}
					return child, nil
				}
				if stage == "before" {
					cancelParent()
				}
				s.prepare = func(context.Context) (string, error) {
					if stage == "prepare" || stage == "empty_prepare" {
						cancelWait()
					}
					if stage == "empty_prepare" {
						return "", nil
					}
					return liveRegistrationKey, nil
				}
				s.process = func(context.Context) error {
					if stage == "process" {
						cancelWait()
					}
					return nil
				}
				s.complete = func(context.Context) error { cancelWait(); return nil }
				err := h.Handle(parent, liveMessage("live_permit_registration"))
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("cancellation lost: %v", err)
				}
				want := map[string][]string{"before": nil, "begin": {"begin"}, "prepare": {"begin", "prepare"}, "empty_prepare": {"begin", "prepare"}, "process": {"begin", "prepare", "registration"}, "complete": {"begin", "prepare", "registration", "complete"}}[stage]
				if !reflect.DeepEqual(s.calls, want) {
					t.Fatalf("effect after cancellation: %v", s.calls)
				}
			})
		}
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	s, h := liveWorkerFixture(t)
	if err := h.Handle(ctx, liveMessage("live_host")); !errors.Is(err, context.DeadlineExceeded) || len(s.calls) != 0 {
		t.Fatal("expired parent executed")
	}
}

func TestLiveWorkerErrorsPreserveCauseWithoutRawTextOrRetry(t *testing.T) {
	for _, stage := range []string{"begin", "prepare", "process", "complete"} {
		t.Run(stage, func(t *testing.T) {
			s, h := liveWorkerFixture(t)
			cause := errors.New("private-delivery-marker")
			switch stage {
			case "begin":
				s.begin = func(ctx context.Context) (context.Context, error) { return ctx, cause }
			case "prepare":
				s.prepare = func(context.Context) (string, error) { return liveRegistrationKey, cause }
			case "process":
				s.process = func(context.Context) error { return cause }
			case "complete":
				s.complete = func(context.Context) error { return cause }
			}
			err := h.Handle(context.Background(), liveMessage("live_permit_registration"))
			if !errors.Is(err, cause) || strings.Contains(err.Error(), "private-delivery-marker") {
				t.Fatalf("unsafe error boundary: %v", err)
			}
			want := map[string][]string{"begin": {"begin"}, "prepare": {"begin", "prepare"}, "process": {"begin", "prepare", "registration"}, "complete": {"begin", "prepare", "registration", "complete"}}[stage]
			if !reflect.DeepEqual(s.calls, want) {
				t.Fatalf("failure retried or completed: %v", s.calls)
			}
		})
	}
}

func TestLiveWorkerExpiredDeliveryDoesNotProcess(t *testing.T) {
	s, h := liveWorkerFixture(t)
	s.begin = func(ctx context.Context) (context.Context, error) {
		expired, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
		defer cancel()
		return expired, nil
	}
	if err := h.Handle(context.Background(), liveMessage("live_permit_registration")); !errors.Is(err, context.DeadlineExceeded) || !reflect.DeepEqual(s.calls, []string{"begin"}) {
		t.Fatalf("expired delivery continued: err=%v calls=%v", err, s.calls)
	}
}
