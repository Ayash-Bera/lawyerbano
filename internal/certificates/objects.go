package certificates

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"regexp"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/google/uuid"
)

const MaxPDFBytes = 10 << 20

var (
	ErrValidation  = errors.New("invalid certificate request")
	ErrUnavailable = errors.New("certificate service unavailable")
	ErrConflict    = errors.New("certificate identity conflict")
	ErrNotFound    = errors.New("certificate not found")
	ErrRecovery    = errors.New("certificate recovery proof unavailable")
	ErrStale       = errors.New("certificate work is stale")
	ErrExhausted   = errors.New("certificate operation allowance exhausted")
	ErrRateLimited = errors.New("certificate request limit reached")
	hashPattern    = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

func validID(v string) bool {
	id, err := uuid.Parse(v)
	return err == nil && id != uuid.Nil && id.String() == v
}

type ArtifactIdentity struct {
	IssueID        string `json:"issue_id"`
	OperationID    string `json:"operation_id"`
	SnapshotSHA256 string `json:"snapshot_sha256"`
	ImageID        string `json:"image_id"`
	ManifestSHA256 string `json:"manifest_sha256"`
}

func (v ArtifactIdentity) ObjectKey() string {
	return "certificates/v1/" + v.IssueID + "/" + v.OperationID + ".pdf"
}
func (v ArtifactIdentity) Validate() error {
	if !validID(v.IssueID) || !validID(v.OperationID) || !hashPattern.MatchString(v.SnapshotSHA256) || !hashPattern.MatchString(v.ManifestSHA256) || len(v.ImageID) != 71 || v.ImageID[:7] != "sha256:" || !hashPattern.MatchString(v.ImageID[7:]) {
		return ErrValidation
	}
	return nil
}

type Artifact struct {
	ArtifactIdentity
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

func (v Artifact) Validate() error {
	if v.ArtifactIdentity.Validate() != nil || !hashPattern.MatchString(v.SHA256) || v.Size < 1 || v.Size > MaxPDFBytes {
		return ErrValidation
	}
	return nil
}

type ObjectStore interface {
	Put(context.Context, Artifact, []byte) error
	Get(context.Context, Artifact) ([]byte, error)
}
type ObjectConfig struct{ AccountID, AccessKeyID, SecretAccessKey, Bucket string }
type objectAPI interface {
	PutObject(context.Context, *s3.PutObjectInput, ...func(*s3.Options)) (*s3.PutObjectOutput, error)
	GetObject(context.Context, *s3.GetObjectInput, ...func(*s3.Options)) (*s3.GetObjectOutput, error)
}
type Objects struct {
	client objectAPI
	bucket string
}

func NewObjects(c ObjectConfig, transport http.RoundTripper) (*Objects, error) {
	if !regexp.MustCompile(`^[a-f0-9]{32}$`).MatchString(c.AccountID) || c.AccessKeyID == "" || c.SecretAccessKey == "" || !regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`).MatchString(c.Bucket) {
		return nil, ErrUnavailable
	}
	if transport == nil {
		transport = http.DefaultTransport
	}
	client := s3.New(s3.Options{Region: "auto", BaseEndpoint: aws.String("https://" + c.AccountID + ".r2.cloudflarestorage.com"), Credentials: credentials.NewStaticCredentialsProvider(c.AccessKeyID, c.SecretAccessKey, ""), HTTPClient: &http.Client{Transport: objectBounds{transport}, Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, RetryMaxAttempts: 1, RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired, ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired})
	return &Objects{client: client, bucket: c.Bucket}, nil
}
func metadata(v Artifact) map[string]string {
	return map[string]string{"purpose": "certificate_pdf", "issue-id": v.IssueID, "operation-id": v.OperationID, "snapshot-sha256": v.SnapshotSHA256, "image-id": v.ImageID, "manifest-sha256": v.ManifestSHA256, "sha256": v.SHA256}
}
func digest(v []byte) string { sum := sha256.Sum256(v); return hex.EncodeToString(sum[:]) }

func (s *Objects) Put(ctx context.Context, v Artifact, body []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if v.Validate() != nil || int64(len(body)) != v.Size || digest(body) != v.SHA256 {
		return ErrValidation
	}
	if s == nil || s.client == nil {
		return ErrUnavailable
	}
	call, stop := context.WithTimeout(ctx, 8*time.Second)
	_, putErr := s.client.PutObject(call, &s3.PutObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(v.ObjectKey()), Body: bytes.NewReader(body), ContentLength: aws.Int64(v.Size), ContentType: aws.String("application/pdf"), IfNoneMatch: aws.String("*"), Metadata: metadata(v)})
	stop()
	// A timeout or conflict can mean the exact immutable object already exists.
	if _, err := s.Get(ctx, v); err != nil {
		return errors.Join(err, cancellation(putErr))
	}
	return nil
}
func (s *Objects) Get(ctx context.Context, v Artifact) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if v.Validate() != nil {
		return nil, ErrValidation
	}
	if s == nil || s.client == nil {
		return nil, ErrUnavailable
	}
	call, stop := context.WithTimeout(ctx, 8*time.Second)
	defer stop()
	out, err := s.client.GetObject(call, &s3.GetObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(v.ObjectKey())})
	if err != nil {
		var missing *types.NoSuchKey
		if errors.As(err, &missing) {
			return nil, ErrNotFound
		}
		return nil, errors.Join(ErrUnavailable, cancellation(err))
	}
	if out == nil || out.Body == nil {
		return nil, ErrUnavailable
	}
	body, readErr := io.ReadAll(io.LimitReader(out.Body, v.Size+1))
	closeErr := out.Body.Close()
	if readErr != nil || closeErr != nil {
		return nil, errors.Join(ErrUnavailable, cancellation(errors.Join(readErr, closeErr)))
	}
	if err = call.Err(); err != nil {
		return nil, err
	}
	if int64(len(body)) != v.Size || digest(body) != v.SHA256 {
		return nil, ErrConflict
	}
	for key, want := range metadata(v) {
		if out.Metadata[key] != want {
			return nil, ErrConflict
		}
	}
	return body, nil
}
func cancellation(err error) error {
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return nil
}

type objectBounds struct{ base http.RoundTripper }

func (b objectBounds) RoundTrip(r *http.Request) (*http.Response, error) {
	out, err := b.base.RoundTrip(r)
	if err != nil {
		if out != nil && out.Body != nil {
			_ = out.Body.Close()
		}
		return nil, errors.Join(ErrUnavailable, cancellation(err))
	}
	if out == nil || out.Body == nil {
		return nil, ErrUnavailable
	}
	limit := int64(64 << 10)
	if r.Method == http.MethodGet && out.StatusCode >= 200 && out.StatusCode < 300 {
		limit = MaxPDFBytes
	}
	body, readErr := io.ReadAll(io.LimitReader(out.Body, limit+1))
	closeErr := out.Body.Close()
	if err = r.Context().Err(); err != nil {
		return nil, err
	}
	if readErr != nil || closeErr != nil || int64(len(body)) > limit {
		return nil, ErrUnavailable
	}
	out.Body = io.NopCloser(bytes.NewReader(body))
	out.ContentLength = int64(len(body))
	return out, nil
}
