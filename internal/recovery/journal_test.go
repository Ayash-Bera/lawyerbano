package recovery

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

type memoryObjects struct {
	objects map[string][]byte
	putErr  error
	getErr  error
	lost    bool
	last    *s3.PutObjectInput
}

func (m *memoryObjects) ListObjectsV2(_ context.Context, in *s3.ListObjectsV2Input, _ ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	out := &s3.ListObjectsV2Output{}
	for k := range m.objects {
		if !strings.HasPrefix(k, *in.Prefix) {
			continue
		}
		key := k
		out.Contents = append(out.Contents, types.Object{Key: &key})
	}
	return out, nil
}

func TestFinancialJournalNamespace(t *testing.T) {
	m := &memoryObjects{objects: map[string][]byte{}}
	security := testJournal(t, m)
	finance := testJournal(t, m)
	finance.prefix = "finance/v1/"
	e := Evidence{OperationID: "a85d9161-56ac-48e4-9928-9092d31dcf9a", Stage: "intent", Kind: "quote", Body: []byte(`{"epoch":1}`)}
	if err := finance.Record(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(*m.last.Key, "finance/v1/") {
		t.Fatal("financial receipt escaped namespace")
	}
	if err := security.Verify(context.Background(), 1, nil); err != nil {
		t.Fatal("financial receipt polluted security history", err)
	}
	if err := finance.Verify(context.Background(), 1, nil); !errors.Is(err, ErrHeld) {
		t.Fatal("financial rollback accepted", err)
	}
	if err := finance.Verify(context.Background(), 1, []Evidence{e}); err != nil {
		t.Fatal(err)
	}
}

func TestLiveJournalNamespace(t *testing.T) {
	m := &memoryObjects{objects: map[string][]byte{}}
	security := testJournal(t, m)
	config := R2Config{AccountID: strings.Repeat("a", 32), AccessKeyID: "local", SecretAccessKey: "local", Bucket: "local-journal", KeyID: "local-key", EncryptionKey: bytes.Repeat([]byte{1}, 32)}
	live, err := NewLiveR2Journal(config)
	if err != nil {
		t.Fatal(err)
	}
	live.client = m
	e := Evidence{OperationID: "a85d9161-56ac-48e4-9928-9092d31dcf9a", Stage: "intent", Kind: "schedule", Body: []byte(`{"epoch":1}`)}
	if err := live.Record(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(*m.last.Key, "live/v1/") {
		t.Fatal("live namespace escaped")
	}
	if err := security.Verify(context.Background(), 1, nil); err != nil {
		t.Fatal("live receipt polluted security namespace", err)
	}
	if err := live.Verify(context.Background(), 1, []Evidence{e}); err != nil {
		t.Fatal(err)
	}
	if err := live.Verify(context.Background(), 1, nil); !errors.Is(err, ErrHeld) {
		t.Fatal("live rollback accepted", err)
	}
}

func TestRetainedJournalRejectsRolledBackLocalHistory(t *testing.T) {
	m := &memoryObjects{objects: map[string][]byte{}}
	j := testJournal(t, m)
	e := Evidence{OperationID: "a85d9161-56ac-48e4-9928-9092d31dcf9a", Stage: "applied", Kind: "role", Body: []byte(`{"epoch":1,"role":"admin"}`)}
	if err := j.Record(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if err := j.Verify(context.Background(), 1, nil); !errors.Is(err, ErrHeld) {
		t.Fatal("rolled-back local history accepted", err)
	}
	if err := j.Verify(context.Background(), 1, []Evidence{e}); err != nil {
		t.Fatal(err)
	}
	if err := j.Verify(context.Background(), 2, []Evidence{e}); !errors.Is(err, ErrHeld) {
		t.Fatal("wrong epoch accepted", err)
	}
}

func (m *memoryObjects) PutObject(_ context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	m.last = in
	if _, ok := m.objects[*in.Key]; ok {
		return nil, errors.New("ObjectLockedByBucketPolicy")
	}
	if m.putErr != nil && !m.lost {
		return nil, m.putErr
	}
	b, e := io.ReadAll(in.Body)
	if e != nil {
		return nil, e
	}
	m.objects[*in.Key] = b
	return &s3.PutObjectOutput{}, m.putErr
}
func (m *memoryObjects) GetObject(_ context.Context, in *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	if m.getErr != nil {
		return nil, m.getErr
	}
	b, ok := m.objects[*in.Key]
	if !ok {
		return nil, errors.New("not found")
	}
	return &s3.GetObjectOutput{Body: io.NopCloser(bytes.NewReader(b))}, nil
}
func testJournal(t *testing.T, m *memoryObjects) *ObjectJournal {
	t.Helper()
	j, e := newObjectJournal(m, "private-recovery", "key-v1", []byte(strings.Repeat("k", 32)))
	if e != nil {
		t.Fatal(e)
	}
	return j
}
func TestJournalImmutableEncryptedReceipt(t *testing.T) {
	m := &memoryObjects{objects: map[string][]byte{}}
	j := testJournal(t, m)
	r := Evidence{OperationID: "a85d9161-56ac-48e4-9928-9092d31dcf9a", Stage: "intent", Kind: "role", Body: []byte(`{"role":"admin"}`)}
	if err := j.Record(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	if m.last.IfNoneMatch == nil || *m.last.IfNoneMatch != "*" {
		t.Fatal("write was not create-only")
	}
	for _, b := range m.objects {
		if bytes.Contains(b, []byte("admin")) {
			t.Fatal("plaintext evidence leaked")
		}
	}
	if err := j.Record(context.Background(), r); err != nil {
		t.Fatal("locked duplicate must verify existing receipt", err)
	}
	r.Body = []byte(`{"role":"super_admin"}`)
	if err := j.Record(context.Background(), r); !errors.Is(err, ErrConflict) {
		t.Fatalf("mismatch: %v", err)
	}
}
func TestJournalAmbiguousWrite(t *testing.T) {
	for _, lost := range []bool{false, true} {
		t.Run(map[bool]string{false: "not observed", true: "persisted before timeout"}[lost], func(t *testing.T) {
			m := &memoryObjects{objects: map[string][]byte{}, putErr: context.DeadlineExceeded, lost: lost}
			j := testJournal(t, m)
			err := j.Record(context.Background(), Evidence{OperationID: "a85d9161-56ac-48e4-9928-9092d31dcf9a", Stage: "applied", Kind: "block", Body: []byte(`{"blocked":true}`)})
			if lost && err != nil {
				t.Fatal(err)
			}
			if !lost && !errors.Is(err, ErrUnavailable) {
				t.Fatalf("uncertain write was accepted: %v", err)
			}
		})
	}
}
func TestJournalRejectsUnavailableAndTamperedEvidence(t *testing.T) {
	if _, err := NewR2Journal(R2Config{}); !errors.Is(err, ErrUnavailable) {
		t.Fatal("missing configuration accepted")
	}
	m := &memoryObjects{objects: map[string][]byte{}}
	j := testJournal(t, m)
	r := Evidence{OperationID: "a85d9161-56ac-48e4-9928-9092d31dcf9a", Stage: "intent", Kind: "role", Body: []byte(`{}`)}
	if err := j.Record(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	for k, b := range m.objects {
		b[len(b)-2] ^= 1
		m.objects[k] = b
	}
	if err := j.Record(context.Background(), r); !errors.Is(err, ErrConflict) {
		t.Fatalf("tamper accepted: %v", err)
	}
}
