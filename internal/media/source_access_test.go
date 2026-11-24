package media

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

type sourceGrantDouble struct {
	material SourceGrantMaterial
	now      func() time.Time
	issue    func() error
	confirm  func() (time.Time, error)
	open     func(context.Context, int64, int64) (io.ReadCloser, error)
	loads    []string
	opened   int
}

func (d *sourceGrantDouble) IssueSourceGrant(context.Context, SourceAccessRequest) (SourceGrantMaterial, error) {
	if d.issue != nil {
		if err := d.issue(); err != nil {
			return SourceGrantMaterial{}, err
		}
	}
	return d.material, nil
}
func (d *sourceGrantDouble) LoadSourceGrant(_ context.Context, hash string) (SourceGrant, error) {
	d.loads = append(d.loads, hash)
	return d.material.Grant, nil
}
func (d *sourceGrantDouble) ConfirmSourceGrant(context.Context, SourceGrant) (time.Time, error) {
	if d.confirm != nil {
		return d.confirm()
	}
	return d.now(), nil
}
func (d *sourceGrantDouble) InspectSourceGrant(context.Context, SourceGrant) (time.Time, error) {
	return d.now(), nil
}
func (d *sourceGrantDouble) ReadSourceGrantRange(ctx context.Context, _ SourceGrant, offset, length int64) (io.ReadCloser, error) {
	d.opened++
	if d.open != nil {
		return d.open(ctx, offset, length)
	}
	return io.NopCloser(strings.NewReader(strings.Repeat("x", int(length)))), nil
}

func sourceGatewayFixture(t *testing.T) (*SourceGateway, *sourceGrantDouble, *time.Time) {
	t.Helper()
	clock := time.Now().UTC()
	r := streamTestRequest(t)
	r.Source.Object.Receipt.ObservedAt = clock.Add(-time.Minute)
	r.Source.Object.VerifiedAt = clock.Add(-time.Second)
	request := SourceAccessRequest{Object: r.Source.Object, AccountID: r.AccountID, CopyOperationID: r.OperationID, Binding: r.Binding, ExpiresAt: clock.Add(10 * time.Minute)}
	token := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{42}, 32))
	hash, _ := sourceTokenHash(token)
	e, _, _ := encodeFixture()
	d := &sourceGrantDouble{now: func() time.Time { return clock }}
	d.material = SourceGrantMaterial{Grant: SourceGrant{Version: 1, ID: recordingID, OperationID: operationID, TokenSHA256: hash, ClaimSHA256: strings.Repeat("a", 64),
		CopyStepID: partID, CopyStepSHA256: strings.Repeat("b", 64), Source: e.Source, Access: request, RecoveryEpoch: 1,
		IssuedAt: clock, CopyStartedAt: clock, CopyDeadline: clock.Add(15 * time.Minute)}, Token: token}
	s, err := NewSourceGateway(SourceGatewayConfig{Available: true, Origin: "https://source.example.test"}, d, d.now)
	if err != nil || !validSourceGrant(d.material.Grant, clock) {
		t.Fatal("invalid gateway fixture")
	}
	return s, d, &clock
}

func TestSourceGrantIssuanceUsesOriginalMaterialAndCurrentProof(t *testing.T) {
	s, d, clock := sourceGatewayFixture(t)
	request := d.material.Grant.Access
	for i := 0; i < 2; i++ {
		grant, err := s.Issue(context.Background(), request)
		if err != nil || grant.URL != s.config.Origin+SourceGatewayPath+d.material.Token || grant.Object != request.Object || grant.ExpiresAt != request.ExpiresAt {
			t.Fatal("original grant changed")
		}
	}
	d.issue = func() error { *clock = clock.Add(time.Second); return nil }
	d.confirm = func() (time.Time, error) { return d.material.Grant.IssuedAt, nil }
	if grant, err := s.Issue(context.Background(), request); err == nil || grant != (PrivateSourceURL{}) {
		t.Fatal("stale post-issue proof accepted")
	}
	d.confirm = nil
	d.issue = func() error { return fmt.Errorf("provider secret %s", d.material.Token) }
	_, err := s.Issue(context.Background(), request)
	if !errors.Is(err, ErrUnavailable) || strings.Contains(err.Error(), d.material.Token) {
		t.Fatal("provider error exposed grant material")
	}
	encoded, _ := json.Marshal(d.material)
	if strings.Contains(string(encoded), d.material.Token) || strings.Contains(fmt.Sprintf("%+v %#v", d.material, d.material), d.material.Token) {
		t.Fatal("grant material escaped redaction")
	}
}

func TestSourceGrantRejectsChangedBindingOrOriginalDeadline(t *testing.T) {
	for _, kind := range []string{"hash", "source", "step", "write", "epoch", "expiry", "disabled", "pending", "canceled"} {
		t.Run(kind, func(t *testing.T) {
			s, d, clock := sourceGatewayFixture(t)
			request := d.material.Grant.Access
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch kind {
			case "hash":
				d.material.Grant.TokenSHA256 = strings.Repeat("0", 64)
			case "source":
				d.material.Grant.Access.Object.Receipt.Version = "changed"
			case "step":
				d.material.Grant.CopyDeadline = clock.Add(16 * time.Minute)
			case "write":
				d.material.Grant.Source.WriteOperationID = ""
			case "epoch":
				d.material.Grant.RecoveryEpoch = 0
			case "expiry":
				d.material.Grant.IssuedAt = clock.Add(-6 * time.Minute)
				d.material.Grant.CopyStartedAt = d.material.Grant.IssuedAt
			case "disabled":
				s.config.Available = false
			case "pending":
				d.issue = func() error { return ErrPending }
			case "canceled":
				cancel()
			}
			if grant, err := s.Issue(ctx, request); err == nil || grant != (PrivateSourceURL{}) {
				t.Fatal("invalid original grant issued")
			}
		})
	}
}

func TestSourceGatewayRanges(t *testing.T) {
	for _, tc := range []struct {
		value          string
		offset, length int64
		partial        bool
	}{
		{"", 0, 100, false}, {"bytes=0-0", 0, 1, true}, {"bytes=10-19", 10, 10, true}, {"bytes=10-", 10, 90, true},
		{"bytes=-10", 90, 10, true}, {"bytes=-200", 0, 100, true}, {"bytes=99-999", 99, 1, true},
	} {
		got, err := ParseSourceRange(tc.value, 100)
		if err != nil || got != (SourceByteRange{tc.offset, tc.length, tc.partial}) {
			t.Fatalf("range %q rejected: %v", tc.value, err)
		}
	}
	for _, bad := range []string{"bytes=", "bytes=-", "bytes=-0", "bytes=100-", "bytes=4-2", "bytes=0-1,4-5", "bytes=01-2", "bytes=+1-2", "bytes=1- 2", "bytes=9223372036854775808-", "items=0-1"} {
		if _, err := ParseSourceRange(bad, 100); !errors.Is(err, ErrSourceRange) {
			t.Fatalf("range %q accepted", bad)
		}
	}
}

func TestSourceGatewayHeadAndExactSingleRange(t *testing.T) {
	s, d, _ := sourceGatewayFixture(t)
	head, err := s.Fetch(context.Background(), d.material.Token, "", true)
	if err != nil || head.Body != nil || head.Total != 1024 || d.opened != 0 {
		t.Fatal("HEAD opened bytes or lost original size")
	}
	body, err := s.Fetch(context.Background(), d.material.Token, "bytes=10-19", false)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(body.Body)
	closeErr := body.Body.Close()
	if err != nil || closeErr != nil || string(raw) != "xxxxxxxxxx" || body.Range != (SourceByteRange{10, 10, true}) || d.opened != 1 {
		t.Fatal("range bytes mismatch")
	}
	for _, hash := range d.loads {
		if hash != d.material.Grant.TokenSHA256 || hash == d.material.Token {
			t.Fatal("raw bearer reached repository lookup")
		}
	}
}

func TestSourceGatewayRejectsShortLongAndRevokedReads(t *testing.T) {
	for _, kind := range []string{"short", "long", "revoked", "expired", "late_open"} {
		t.Run(kind, func(t *testing.T) {
			s, d, clock := sourceGatewayFixture(t)
			d.open = func(_ context.Context, _, n int64) (io.ReadCloser, error) {
				if kind == "late_open" {
					*clock = d.material.Grant.Access.ExpiresAt
				}
				if kind == "short" {
					n--
				} else if kind == "long" {
					n++
				}
				return io.NopCloser(strings.NewReader(strings.Repeat("x", int(n)))), nil
			}
			body, err := s.Fetch(context.Background(), d.material.Token, "bytes=0-9", false)
			if kind == "late_open" {
				if err == nil || body.Body != nil {
					t.Fatal("expired storage open accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if kind == "revoked" {
				d.confirm = func() (time.Time, error) { return time.Time{}, ErrRecovery }
			} else if kind == "expired" {
				*clock = d.material.Grant.Access.ExpiresAt
			}
			raw, err := io.ReadAll(body.Body)
			_ = body.Body.Close()
			if err == nil || len(raw) != 0 {
				t.Fatal("unconfirmed bytes emitted")
			}
		})
	}
}

type blockedSourceRead struct {
	started chan struct{}
	closed  chan struct{}
	once    sync.Once
}

func (b *blockedSourceRead) Read([]byte) (int, error) {
	close(b.started)
	<-b.closed
	return 0, context.Canceled
}
func (b *blockedSourceRead) Close() error { b.once.Do(func() { close(b.closed) }); return nil }

func TestSourceGatewayCancellationClosesBlockedReadAndReleasesSlot(t *testing.T) {
	s, d, _ := sourceGatewayFixture(t)
	blocked := &blockedSourceRead{started: make(chan struct{}), closed: make(chan struct{})}
	d.open = func(context.Context, int64, int64) (io.ReadCloser, error) { return blocked, nil }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	response, err := s.Fetch(ctx, d.material.Token, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Fetch(context.Background(), d.material.Token, "", true); !errors.Is(err, ErrCapacity) {
		t.Fatal("concurrent transfer exceeded capacity")
	}
	done := make(chan error, 1)
	go func() { _, err := response.Body.Read(make([]byte, 4)); done <- err }()
	<-blocked.started
	cancel()
	select {
	case err = <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal("blocked read lost cancellation")
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation did not close blocked read")
	}
	_ = response.Body.Close()
	if _, err = s.Fetch(context.Background(), d.material.Token, "", true); err != nil {
		t.Fatal("canceled transfer kept capacity")
	}
}

type sourceReadEffect struct {
	io.Reader
	effect func()
}

func (r sourceReadEffect) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.effect()
	return n, err
}

func TestSourceGatewayRechecksAfterStorageRead(t *testing.T) {
	for _, expired := range []bool{false, true} {
		s, d, clock := sourceGatewayFixture(t)
		d.open = func(context.Context, int64, int64) (io.ReadCloser, error) {
			return io.NopCloser(sourceReadEffect{strings.NewReader("abcdefghij"), func() {
				if expired {
					*clock = d.material.Grant.Access.ExpiresAt
				} else {
					d.confirm = func() (time.Time, error) { return time.Time{}, ErrRecovery }
				}
			}}), nil
		}
		response, err := s.Fetch(context.Background(), d.material.Token, "bytes=0-9", false)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err == nil || len(body) != 0 {
			t.Fatal("authority changed during read but bytes escaped")
		}
	}
}

type sourceZeroReader struct{ maximum int }

func (r *sourceZeroReader) Read(p []byte) (int, error) {
	r.maximum = max(r.maximum, len(p))
	clear(p)
	return len(p), nil
}

func TestSourceGatewaySegmentsStorageWithoutEnlargingBuffer(t *testing.T) {
	s, d, _ := sourceGatewayFixture(t)
	size := ReadbackReceiptBytes + 7
	d.material.Grant.Access.Object.Receipt.Size = size
	d.material.Grant.Access.Object.Receipt.Object.Size = size
	var ranges []SourceByteRange
	reader := &sourceZeroReader{}
	d.open = func(ctx context.Context, offset, length int64) (io.ReadCloser, error) {
		deadline, ok := ctx.Deadline()
		if !ok || deadline.After(d.material.Grant.Access.ExpiresAt) {
			t.Fatal("storage range lost original deadline")
		}
		ranges = append(ranges, SourceByteRange{Offset: offset, Length: length})
		return io.NopCloser(io.LimitReader(reader, length)), nil
	}
	response, err := s.Fetch(context.Background(), d.material.Token, "", false)
	if err != nil {
		t.Fatal(err)
	}
	n, err := io.CopyBuffer(io.Discard, response.Body, make([]byte, 2*SourceGatewayBufferBytes))
	_ = response.Body.Close()
	if err != nil || n != size || reader.maximum > SourceGatewayBufferBytes || len(ranges) != 2 || ranges[0] != (SourceByteRange{Length: ReadbackReceiptBytes}) || ranges[1] != (SourceByteRange{Offset: ReadbackReceiptBytes, Length: 7}) {
		t.Fatalf("storage segmentation or buffer changed: %d %v %v", n, err, ranges)
	}
}

func TestSourceGrantCanceledAndRollbackCannotReachAuthority(t *testing.T) {
	s, d, clock := sourceGatewayFixture(t)
	called := false
	d.issue = func() error { called = true; return nil }
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Issue(ctx, d.material.Grant.Access); !errors.Is(err, context.Canceled) || called {
		t.Fatal("canceled issuance reached repository")
	}
	*clock = clock.Add(time.Second)
	d.issue = func() error { *clock = clock.Add(-time.Second); return nil }
	if _, err := s.Issue(context.Background(), d.material.Grant.Access); !errors.Is(err, ErrConflict) {
		t.Fatal("clock rollback accepted an issuance result")
	}
}

func TestSourceGatewayRejectsNilDependenciesAndReaders(t *testing.T) {
	var typedRepository *sourceGrantDouble
	for _, repository := range []SourceGrantRepository{nil, typedRepository} {
		gateway, err := NewSourceGateway(SourceGatewayConfig{Available: true, Origin: "https://source.example.test"}, repository, time.Now)
		if !errors.Is(err, ErrValidation) || gateway != nil {
			t.Fatal("nil repository accepted")
		}
	}
	for _, kind := range []string{"nil_error", "nil_success", "canceled", "typed_nil"} {
		t.Run(kind, func(t *testing.T) {
			s, d, _ := sourceGatewayFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			d.open = func(context.Context, int64, int64) (io.ReadCloser, error) {
				switch kind {
				case "nil_error":
					return nil, ErrUnavailable
				case "canceled":
					cancel()
					return nil, context.Canceled
				case "typed_nil":
					var body *blockedSourceRead
					return body, nil
				default:
					return nil, nil
				}
			}
			response, err := s.Fetch(ctx, d.material.Token, "", false)
			want := ErrUnavailable
			if kind == "canceled" {
				want = context.Canceled
			}
			if !errors.Is(err, want) || response.Body != nil {
				t.Fatalf("nil reader returned body or wrong error: %v", err)
			}
			d.open = nil
			response, err = s.Fetch(context.Background(), d.material.Token, "bytes=0-3", false)
			if err != nil {
				t.Fatal("nil reader retained transfer slot", err)
			}
			raw, err := io.ReadAll(response.Body)
			closeErr := response.Body.Close()
			if err != nil || closeErr != nil || string(raw) != "xxxx" {
				t.Fatal("valid read after nil reader did not complete")
			}
		})
	}
}

type fragmentedSourceRead struct{ io.Reader }

func (r fragmentedSourceRead) Read(p []byte) (int, error) {
	return r.Reader.Read(p[:min(len(p), 2)])
}

func TestSourceGatewayAccumulatesFragmentedReads(t *testing.T) {
	s, d, _ := sourceGatewayFixture(t)
	d.open = func(context.Context, int64, int64) (io.ReadCloser, error) {
		return io.NopCloser(fragmentedSourceRead{strings.NewReader("0123456789")}), nil
	}
	response, err := s.Fetch(context.Background(), d.material.Token, "bytes=0-9", false)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(response.Body)
	closeErr := response.Body.Close()
	if err != nil || closeErr != nil || string(raw) != "0123456789" {
		t.Fatal("valid fragmented read refused")
	}
}
