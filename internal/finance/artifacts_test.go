package finance

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/google/uuid"
)

type artifactFixture struct {
	objects        map[string][]byte
	puts           int
	last           *s3.PutObjectInput
	putErr, getErr error
	corrupt        bool
	closed         int
}
type artifactBody struct {
	io.Reader
	closed *int
}

func (b artifactBody) Close() error { *b.closed++; return nil }
func (f *artifactFixture) PutObject(_ context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	f.puts++
	f.last = in
	key := aws.ToString(in.Key)
	if _, exists := f.objects[key]; !exists {
		b, _ := io.ReadAll(in.Body)
		if f.corrupt {
			b = []byte("different")
		}
		f.objects[key] = b
	}
	return &s3.PutObjectOutput{}, f.putErr
}
func (f *artifactFixture) GetObject(_ context.Context, in *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	b, ok := f.objects[aws.ToString(in.Key)]
	if !ok {
		return nil, errors.New("missing")
	}
	return &s3.GetObjectOutput{Body: artifactBody{bytes.NewReader(b), &f.closed}}, nil
}
func TestArtifactConditionalStorageAndAmbiguousResponse(t *testing.T) {
	for _, lost := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "lost response"}[lost], func(t *testing.T) {
			f := &artifactFixture{objects: map[string][]byte{}}
			if lost {
				f.putErr = errors.New("connection reset")
			}
			s := &Artifacts{client: f, bucket: "private-test"}
			key := "finance/documents/" + uuid.NewString() + ".pdf"
			want := []byte("%PDF-1.7\nimmutable bytes")
			v, err := s.Put(context.Background(), key, want)
			if err != nil || v.Size != int64(len(want)) || v.ObjectKey != key || aws.ToString(f.last.IfNoneMatch) != "*" || f.closed != 1 {
				t.Fatal(v, err, f.closed)
			}
			got, err := s.Get(context.Background(), v)
			if err != nil || !bytes.Equal(got, want) || f.closed != 2 {
				t.Fatal(string(got), err)
			}
			if _, err = s.Put(context.Background(), key, []byte("replacement")); !errors.Is(err, ErrArtifactConflict) {
				t.Fatal("overwritten", err)
			}
			if !bytes.Equal(f.objects[key], want) {
				t.Fatal("first bytes changed")
			}
		})
	}
}
func TestArtifactValidationVerificationAndBounds(t *testing.T) {
	key := "finance/exports/" + uuid.NewString() + ".csv"
	for _, tc := range []struct {
		name, key string
		body      []byte
		corrupt   bool
		readErr   error
		want      error
	}{
		{"escape", "finance/exports/../x.csv", []byte("x"), false, nil, ErrValidation},
		{"empty", key, nil, false, nil, ErrValidation},
		{"oversize", key, make([]byte, (16<<20)+1), false, nil, ErrValidation},
		{"false success", key, []byte("row"), true, nil, ErrArtifactConflict},
		{"unreadable", key, []byte("row"), false, errors.New("unavailable"), ErrArtifactUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &artifactFixture{objects: map[string][]byte{}, corrupt: tc.corrupt, getErr: tc.readErr}
			s := &Artifacts{client: f, bucket: "private-test"}
			v, err := s.Put(context.Background(), tc.key, tc.body)
			if !errors.Is(err, tc.want) || v != (Artifact{}) {
				t.Fatal(v, err)
			}
			if tc.want == ErrValidation && f.puts != 0 {
				t.Fatal("invalid dispatched")
			}
		})
	}
	f := &artifactFixture{objects: map[string][]byte{key: []byte("row")}}
	s := &Artifacts{client: f, bucket: "private-test"}
	v, err := s.Put(context.Background(), key, []byte("row"))
	if err != nil {
		t.Fatal(err)
	}
	f.objects[key] = append(f.objects[key], byte('x'))
	if b, err := s.Get(context.Background(), v); !errors.Is(err, ErrArtifactConflict) || len(b) != 0 {
		t.Fatal("size mismatch", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	before := f.puts
	if _, err = s.Put(ctx, key, []byte("row")); !errors.Is(err, context.Canceled) || f.puts != before {
		t.Fatal("canceled write", err)
	}
}
