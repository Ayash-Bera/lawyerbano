package recovery

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
)

func TestCertificateJournalSharesBucketWithPDF(t *testing.T) {
	ctx := context.Background()
	config := R2Config{AccountID: strings.Repeat("a", 32), AccessKeyID: "local", SecretAccessKey: "local", Bucket: "local-journal", KeyID: "local-key", EncryptionKey: bytes.Repeat([]byte{1}, 32)}
	j, err := NewCertificateR2Journal(config)
	if err != nil {
		t.Fatal(err)
	}
	m := &memoryObjects{objects: map[string][]byte{}}
	j.client = m
	artifact := certificates.ArtifactIdentity{IssueID: "5120b388-c557-4b01-9889-fcc8b2b54814", OperationID: "6120b388-c557-4b01-9889-fcc8b2b54814"}
	m.objects[artifact.ObjectKey()] = []byte("%PDF-test")
	e := Evidence{OperationID: artifact.OperationID, Kind: "certificate_render", Stage: "intent", Body: []byte(`{"epoch":1}`)}
	applied := e
	applied.Stage = "applied"
	for _, r := range []Evidence{e, applied} {
		if err = j.Record(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	records := []Evidence{e, applied}
	if err = j.Verify(ctx, 1, records); err != nil {
		t.Fatal("same-bucket certificate PDF polluted receipt inventory", err)
	}
	if !bytes.Equal(m.objects[artifact.ObjectKey()], []byte("%PDF-test")) {
		t.Fatal("PDF changed")
	}
	if err = j.Verify(ctx, 2, records); !errors.Is(err, ErrHeld) {
		t.Fatal("wrong source epoch accepted")
	}
	key := j.prefix + e.OperationID + "/intent.json"
	saved := bytes.Clone(m.objects[key])
	delete(m.objects, key)
	if err = j.Verify(ctx, 1, records); !errors.Is(err, ErrHeld) {
		t.Fatal("missing receipt accepted")
	}
	m.objects[key] = saved
	m.objects[j.prefix+"extra"] = []byte("unexpected")
	if err = j.Verify(ctx, 1, records); !errors.Is(err, ErrHeld) {
		t.Fatal("extra receipt accepted")
	}
	delete(m.objects, j.prefix+"extra")
	m.objects[key] = []byte("tampered")
	if err = j.Verify(ctx, 1, records); !errors.Is(err, ErrHeld) {
		t.Fatal("tampered receipt accepted")
	}
	m.objects[key] = saved
	for _, create := range []func(R2Config) (*ObjectJournal, error){NewR2Journal, NewFinancialR2Journal} {
		other, err := create(config)
		if err != nil {
			t.Fatal(err)
		}
		other.client = m
		if err = other.Record(ctx, e); err != nil {
			t.Fatal(err)
		}
		if err = other.Verify(ctx, 1, []Evidence{e}); err != nil {
			t.Fatal("foreign namespace polluted", err)
		}
	}
	if err = j.Verify(ctx, 1, records); err != nil {
		t.Fatal("security/finance receipts polluted certificate inventory", err)
	}
	if err = j.Record(ctx, e); err != nil {
		t.Fatal("same-key encrypted receipt replay", err)
	}
}
