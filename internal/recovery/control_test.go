package recovery

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"
)

type recoveryObjects struct {
	data                                          map[string][]byte
	loseCreate, loseSwap, absentRead, corruptRead bool
	creates                                       int
}

func (s *recoveryObjects) Get(_ context.Context, key string, max int) ([]byte, string, error) {
	b, ok := s.data[key]
	if !ok || s.absentRead {
		return nil, "", ErrObjectMissing
	}
	if len(b) > max {
		return nil, "", ErrHeld
	}
	b = bytes.Clone(b)
	if s.corruptRead && len(b) > 0 {
		b[len(b)-1] ^= 1
	}
	return b, DigestBytes(b), nil
}
func (s *recoveryObjects) List(_ context.Context, prefix string, max int) ([]ObjectInfo, error) {
	var out []ObjectInfo
	for k, b := range s.data {
		if strings.HasPrefix(k, prefix) {
			out = append(out, ObjectInfo{Key: k, Bytes: int64(len(b))})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	if len(out) > max {
		return nil, ErrHeld
	}
	return out, nil
}
func (s *recoveryObjects) Create(_ context.Context, key string, b []byte) error {
	s.creates++
	if _, ok := s.data[key]; ok {
		return ErrConflict
	}
	s.data[key] = bytes.Clone(b)
	if s.loseCreate {
		return ErrUnavailable
	}
	return nil
}
func (s *recoveryObjects) CompareAndSwap(_ context.Context, key, etag string, b []byte) error {
	old, ok := s.data[key]
	if (ok && DigestBytes(old) != etag) || (!ok && etag != "") {
		return ErrConflict
	}
	s.data[key] = bytes.Clone(b)
	if s.loseSwap {
		return ErrUnavailable
	}
	return nil
}
func controlFixture(t *testing.T) (*ControlOperator, *ControlVerifier, *recoveryObjects, ControlEvent) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s := &recoveryObjects{data: map[string][]byte{}}
	b := Binding{Environment: "local-drill", Lineage: "b5070798-45ef-49ca-bac9-2247710ac749"}
	v, err := NewControlVerifier(s, b, map[string]ed25519.PublicKey{"operator-key": pub}, Head{})
	if err != nil {
		t.Fatal(err)
	}
	o, err := NewControlOperator(v, s, "operator-key", key, "local-operator")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
	e := ControlEvent{Version: 1, Binding: b, Generation: 1, OperationID: "3904b686-34fd-473b-8dfa-c7d10f858782", Target: "source-local", Mode: Maintenance, Reason: "scheduled_recovery", Scopes: []Domain{Security, Finance, Live}, StartedAt: now, Deadline: now.Add(OperationBudget)}
	return o, v, s, e
}
func TestRecoveryControlImmutableChainAndRollback(t *testing.T) {
	o, v, s, e := controlFixture(t)
	ctx := context.Background()
	if _, err := v.Current(ctx); !errors.Is(err, ErrHeld) {
		t.Fatalf("missing control: %v", err)
	}
	h, err := o.Advance(ctx, e, e.StartedAt)
	if err != nil {
		t.Fatal(err)
	}
	old := bytes.Clone(s.data[controlHeadKey])
	e.Generation = 2
	e.Previous = h.Digest
	e.OperationID = "5710f7f1-96dd-4cab-ad61-c41583c75a16"
	if _, err = o.Advance(ctx, e, e.StartedAt); err != nil {
		t.Fatal(err)
	}
	if got, err := v.Current(ctx); err != nil || got.Head.Generation != 2 {
		t.Fatalf("current: %+v %v", got, err)
	}
	s.data[controlHeadKey] = old
	if _, err = v.Current(ctx); !errors.Is(err, ErrHeld) {
		t.Fatalf("rollback accepted: %v", err)
	}
}
func TestRecoveryControlUncertainWritesReadSameKey(t *testing.T) {
	o, v, s, e := controlFixture(t)
	ctx := context.Background()
	s.loseCreate = true
	s.loseSwap = true
	h, err := o.Advance(ctx, e, e.StartedAt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = v.Current(ctx); err != nil {
		t.Fatal(err)
	}
	before := s.creates
	if got, err := o.Advance(ctx, e, e.StartedAt); err != nil || got != h {
		t.Fatalf("same operation replay: %+v %v", got, err)
	}
	if before != s.creates {
		t.Fatal("replay recreated immutable event")
	}
	e.Reason = "different_reason"
	if _, err = o.Advance(ctx, e, e.StartedAt); !errors.Is(err, ErrConflict) {
		t.Fatalf("operation identity changed: %v", err)
	}
}
func TestRecoveryControlTamperBindingsAndDeadline(t *testing.T) {
	for _, mutation := range []string{"event", "head", "foreign-lineage", "unknown-key", "expired", "extra-event"} {
		t.Run(mutation, func(t *testing.T) {
			o, v, s, e := controlFixture(t)
			ctx := context.Background()
			if mutation == "expired" {
				if _, err := o.Advance(ctx, e, e.Deadline); !errors.Is(err, ErrHeld) {
					t.Fatalf("renewed deadline: %v", err)
				}
				return
			}
			if _, err := o.Advance(ctx, e, e.StartedAt); err != nil {
				t.Fatal(err)
			}
			switch mutation {
			case "event":
				s.data[controlEventKey(1)][10] ^= 1
			case "head":
				s.data[controlHeadKey][10] ^= 1
			case "foreign-lineage":
				v.binding.Lineage = "854c10cc-e52e-449e-8025-373ac3a4bfe2"
			case "unknown-key":
				v.keys = map[string]ed25519.PublicKey{}
			case "extra-event":
				s.data[controlEventKey(2)] = []byte(`{}`)
			}
			if _, err := v.Current(ctx); !errors.Is(err, ErrHeld) {
				t.Fatalf("accepted %s: %v", mutation, err)
			}
		})
	}
}
func TestRecoveryControlNoSuccessWithoutReadback(t *testing.T) {
	o, _, s, e := controlFixture(t)
	s.absentRead = true
	if _, err := o.Advance(context.Background(), e, e.StartedAt); err == nil {
		t.Fatal("missing readback accepted")
	}
	if len(s.data) == 0 {
		t.Fatal("positive write control did not execute")
	}
	s.absentRead = false
	if _, err := o.Advance(context.Background(), e, e.StartedAt); err != nil {
		t.Fatal("same late-success event could not resume", err)
	}
}
func TestRecoveryCanonicalRejectsUnknownDuplicateAndNoncanonical(t *testing.T) {
	for _, raw := range []string{`{"generation":1,"generation":2}`, `{"unknown":true}`, `{} {}`, " { }"} {
		var h Head
		if DecodeCanonical([]byte(raw), &h, MaxControlBytes) == nil {
			t.Fatal("accepted", raw)
		}
	}
	if _, err := Canonical(struct {
		Version int `json:"version"`
	}{1}, 1); err == nil {
		t.Fatal("size not enforced")
	}
}
func TestRecoveryCapacityBoundaries(t *testing.T) {
	for _, tc := range []struct {
		ops, receipts, ro, rr int
		ok                    bool
	}{{500, 1000, 0, 0, true}, {499, 998, 1, 2, true}, {500, 1000, 1, 2, false}, {501, 1000, 0, 0, false}, {500, 1001, 0, 0, false}, {-1, 0, 0, 0, false}} {
		t.Run(fmt.Sprint(tc), func(t *testing.T) {
			c := SegmentCapacity{ActiveOperations: tc.ops, ActiveReceipts: tc.receipts, ReservedOperations: tc.ro, ReservedReceipts: tc.rr}
			if (c.Check() == nil) != tc.ok {
				t.Fatal(c)
			}
		})
	}
}
