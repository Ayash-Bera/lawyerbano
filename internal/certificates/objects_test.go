package certificates

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

type objectDouble struct {
	body   []byte
	meta   map[string]string
	putErr error
	getErr error
	key    string
	writes int
}

func (d *objectDouble) PutObject(_ context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	if aws.ToString(in.IfNoneMatch) != "*" {
		panic("conditional create required")
	}
	d.key = aws.ToString(in.Key)
	d.writes++
	if d.body == nil {
		d.body, _ = io.ReadAll(in.Body)
		d.meta = in.Metadata
	}
	return &s3.PutObjectOutput{}, d.putErr
}
func (d *objectDouble) GetObject(_ context.Context, in *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	if d.getErr != nil {
		return nil, d.getErr
	}
	if d.body == nil {
		return nil, errors.New("missing")
	}
	if d.key != "" && aws.ToString(in.Key) != d.key {
		return nil, errors.New("wrong key")
	}
	return &s3.GetObjectOutput{Body: io.NopCloser(bytes.NewReader(d.body)), Metadata: d.meta}, nil
}
func TestObjectsDistinguishAbsenceFromUncertainRead(t *testing.T) {
	for _, tc := range []struct{ err, want error }{{&types.NoSuchKey{}, ErrNotFound}, {context.DeadlineExceeded, ErrUnavailable}, {errors.New("transport unavailable"), ErrUnavailable}} {
		s := &Objects{client: &objectDouble{getErr: tc.err}, bucket: "test"}
		if _, err := s.Get(context.Background(), testArtifact([]byte("pdf"))); !errors.Is(err, tc.want) {
			t.Fatal(tc.err, err)
		}
	}
}
func testArtifact(body []byte) Artifact {
	return Artifact{ArtifactIdentity: ArtifactIdentity{IssueID: "5120b388-c557-4b01-9889-fcc8b2b54814", OperationID: "6120b388-c557-4b01-9889-fcc8b2b54814", SnapshotSHA256: strings.Repeat("a", 64), ImageID: "sha256:" + strings.Repeat("b", 64), ManifestSHA256: strings.Repeat("c", 64)}, SHA256: digest(body), Size: int64(len(body))}
}
func TestObjectsReconcileSameIdentity(t *testing.T) {
	body := []byte("%PDF-test")
	v := testArtifact(body)
	d := &objectDouble{putErr: context.DeadlineExceeded}
	s := &Objects{client: d, bucket: "test"}
	for range 2 {
		if err := s.Put(context.Background(), v, body); err != nil {
			t.Fatal(err)
		}
	}
	if d.key != v.ObjectKey() || !bytes.Equal(d.body, body) {
		t.Fatal("identity changed")
	}
	d.body = []byte("corrupt!!")
	if !errors.Is(s.Put(context.Background(), v, body), ErrConflict) {
		t.Fatal("corrupt bytes adopted")
	}
}
func TestObjectsRejectCrossPurposeAndMetadata(t *testing.T) {
	body := []byte("pdf")
	v := testArtifact(body)
	d := &objectDouble{}
	s := &Objects{client: d, bucket: "test"}
	if err := s.Put(context.Background(), v, body); err != nil {
		t.Fatal(err)
	}
	d.meta["purpose"] = "finance"
	if _, err := s.Get(context.Background(), v); !errors.Is(err, ErrConflict) {
		t.Fatal("foreign purpose accepted")
	}
	bad := v
	bad.IssueID = "../finance/document"
	if err := s.Put(context.Background(), bad, body); !errors.Is(err, ErrValidation) {
		t.Fatal("foreign path accepted")
	}
	bad = v
	bad.SHA256 = strings.Repeat("0", 64)
	if err := s.Put(context.Background(), bad, body); !errors.Is(err, ErrValidation) {
		t.Fatal("unbound bytes sent")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Get(ctx, v); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled read")
	}
}
