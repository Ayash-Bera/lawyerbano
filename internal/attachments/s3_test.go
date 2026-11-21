package attachments

import (
	"context"
	"errors"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestS3MultipartChecksServerPartLengthsAndStagingOnlySignatures(t *testing.T) {
	completeCalls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Query().Get("uploadId") == "original-upload" {
			_, _ = io.WriteString(w, `<ListPartsResult><IsTruncated>false</IsTruncated><Part><PartNumber>1</PartNumber><ETag>selected</ETag><Size>4</Size></Part></ListPartsResult>`)
			return
		}
		completeCalls++
		w.WriteHeader(500)
	}))
	defer server.Close()
	client := s3.New(s3.Options{Region: "local", BaseEndpoint: aws.String(server.URL), UsePathStyle: true, Credentials: credentials.NewStaticCredentialsProvider("test-staging", "test-only", ""), HTTPClient: server.Client()})
	store, err := NewS3Store(client, s3.NewPresignClient(client), S3Options{StagingBucket: "staging", FrozenBucket: "frozen", PartSize: 8 << 20, PresignTTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	u := Upload{ID: freezePlan().UploadID, OperationID: freezePlan().OperationID, Binding: Binding{Purpose: Material, OwnerID: freezePlan().UploadID, BatchID: freezePlan().OperationID, MaterialID: freezePlan().UploadID}, ExpectedBytes: 3, ExpiresAt: time.Now().Add(time.Hour), MultipartID: "original-upload"}
	part := Part{Number: 1, Bytes: 3, ETag: "selected"}
	signed, err := store.PresignPart(context.Background(), u, part)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(signed.URL)
	if err != nil || parsed.Path != "/staging/staging/"+u.ID || parsed.Query().Get("partNumber") != "1" || parsed.Query().Get("uploadId") != u.MultipartID {
		t.Fatal("signature escaped staging binding")
	}
	if _, err = store.Complete(context.Background(), u, []Part{part}); !errors.Is(err, ErrIntegrity) || completeCalls != 0 {
		t.Fatal("mismatched server length reached completion", err, completeCalls)
	}
}

func TestS3UncertainWriteDoesNotRetry(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++; w.WriteHeader(503) }))
	defer server.Close()
	client := s3.New(s3.Options{Region: "local", BaseEndpoint: aws.String(server.URL), UsePathStyle: true, Credentials: credentials.NewStaticCredentialsProvider("server-local", "test-only", ""), HTTPClient: server.Client(), RetryMaxAttempts: 5})
	s, err := NewS3Store(client, s3.NewPresignClient(client), S3Options{StagingBucket: "staging", FrozenBucket: "frozen", PartSize: 8 << 20, PresignTTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	plan := freezePlan()
	plan.SHA256 = strings.Repeat("a", 64)
	if _, err = s.Create(context.Background(), plan, strings.NewReader("abc")); !errors.Is(err, ErrUncertain) || calls != 1 {
		t.Fatal("uncertain write retried or accepted", err, calls)
	}
}

func TestS3FreezeUsesDistinctBucketAndConditions(t *testing.T) {
	var frozen []byte
	metadata := http.Header{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/staging/"):
			if r.Header.Get("If-Match") != "selected" {
				t.Error("staging read lacked exact version")
			}
			w.Header().Set("ETag", "selected")
			w.Header().Set("Content-Length", "3")
			_, _ = io.WriteString(w, "abc")
		case r.Method == "PUT" && strings.HasPrefix(r.URL.Path, "/frozen/"):
			if r.Header.Get("If-None-Match") != "*" {
				t.Error("frozen write can overwrite")
			}
			var err error
			frozen, err = io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			metadata = r.Header.Clone()
			w.Header().Set("ETag", "immutable")
		case r.Method == "HEAD" && strings.HasPrefix(r.URL.Path, "/frozen/"):
			w.Header().Set("ETag", "immutable")
			w.Header().Set("Content-Length", "3")
			for k, v := range metadata {
				if strings.HasPrefix(strings.ToLower(k), "x-amz-meta-") {
					w.Header()[k] = v
				}
			}
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/frozen/"):
			if r.Header.Get("If-Match") != "immutable" {
				t.Error("frozen read lacked condition")
			}
			w.Header().Set("ETag", "immutable")
			w.Header().Set("Content-Length", "3")
			_, _ = w.Write(frozen)
		default:
			t.Errorf("unexpected storage operation %s", r.Method)
			w.WriteHeader(500)
		}
	}))
	defer server.Close()
	client := s3.New(s3.Options{Region: "local", BaseEndpoint: aws.String(server.URL), UsePathStyle: true, Credentials: credentials.NewStaticCredentialsProvider("server-local", "test-only", ""), HTTPClient: server.Client(), RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired, ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired})
	store, err := NewS3Store(client, s3.NewPresignClient(client), S3Options{StagingBucket: "staging", FrozenBucket: "frozen", PartSize: 8 << 20, PresignTTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	plan := freezePlan()
	plan.Source.ETag = "selected"
	plan.Source.Version = ""
	var prepared FreezePlan
	object, err := (Freezer{Store: store, TempDir: t.TempDir()}).Freeze(context.Background(), plan, func(context.Context) error { return nil }, func(_ context.Context, p FreezePlan) error { prepared = p; return nil })
	if err != nil || object.Bytes != 3 || object.SHA256 != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatal("freeze protocol", object, err)
	}
	ref, binding, err := store.Inspect(context.Background(), plan.TargetKey)
	if err != nil || binding != prepared || ref.Bytes != 3 {
		t.Fatal("original generation metadata", ref, binding, err)
	}
}
