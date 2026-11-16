package finance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/google/uuid"
)

var ErrArtifactConflict = errors.New("artifact identity conflict")
var ErrArtifactUnavailable = errors.New("artifact storage unavailable")

type ArtifactConfig struct{ AccountID, AccessKeyID, SecretAccessKey, Bucket string }
type Artifact struct {
	ObjectKey, SHA256 string
	Size              int64
}
type ArtifactStore interface {
	Put(context.Context, string, []byte) (Artifact, error)
	Get(context.Context, Artifact) ([]byte, error)
}
type artifactAPI interface {
	PutObject(context.Context, *s3.PutObjectInput, ...func(*s3.Options)) (*s3.PutObjectOutput, error)
	GetObject(context.Context, *s3.GetObjectInput, ...func(*s3.Options)) (*s3.GetObjectOutput, error)
}
type Artifacts struct {
	client artifactAPI
	bucket string
}

func NewArtifacts(c ArtifactConfig, transport http.RoundTripper) (*Artifacts, error) {
	if !regexp.MustCompile(`^[a-f0-9]{32}$`).MatchString(c.AccountID) || c.AccessKeyID == "" || c.SecretAccessKey == "" || !regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`).MatchString(c.Bucket) {
		return nil, ErrArtifactUnavailable
	}
	client := s3.New(s3.Options{Region: "auto", BaseEndpoint: aws.String("https://" + c.AccountID + ".r2.cloudflarestorage.com"), Credentials: credentials.NewStaticCredentialsProvider(c.AccessKeyID, c.SecretAccessKey, ""), HTTPClient: &http.Client{Transport: transport, Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, RetryMaxAttempts: 1, RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired, ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired})
	return &Artifacts{client: client, bucket: c.Bucket}, nil
}
func artifactLimit(key string) int64 {
	var id string
	var limit int64
	if strings.HasPrefix(key, "finance/documents/") && strings.HasSuffix(key, ".pdf") {
		id = strings.TrimSuffix(strings.TrimPrefix(key, "finance/documents/"), ".pdf")
		limit = 10 << 20
	} else if strings.HasPrefix(key, "finance/exports/") && strings.HasSuffix(key, ".csv") {
		id = strings.TrimSuffix(strings.TrimPrefix(key, "finance/exports/"), ".csv")
		limit = 16 << 20
	}
	u, err := uuid.Parse(id)
	if err != nil || u == uuid.Nil || u.String() != id {
		return 0
	}
	return limit
}
func (s *Artifacts) Put(ctx context.Context, key string, body []byte) (Artifact, error) {
	if err := ctx.Err(); err != nil {
		return Artifact{}, err
	}
	limit := artifactLimit(key)
	if limit == 0 || len(body) == 0 || int64(len(body)) > limit {
		return Artifact{}, ErrValidation
	}
	if s == nil || s.client == nil {
		return Artifact{}, ErrArtifactUnavailable
	}
	sum := sha256.Sum256(body)
	out := Artifact{ObjectKey: key, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(body))}
	call, stop := context.WithTimeout(ctx, 8*time.Second)
	_, putErr := s.client.PutObject(call, &s3.PutObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(key), Body: bytes.NewReader(body), ContentLength: aws.Int64(out.Size), ContentType: aws.String("application/octet-stream"), IfNoneMatch: aws.String("*"), Metadata: map[string]string{"sha256": out.SHA256}})
	stop()
	// Read the fixed key even after an ambiguous write; no response alone proves its bytes.
	if _, err := s.Get(ctx, out); err != nil {
		return Artifact{}, errors.Join(err, putErr)
	}
	return out, nil
}
func (s *Artifacts) Get(ctx context.Context, v Artifact) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	limit := artifactLimit(v.ObjectKey)
	if limit == 0 || v.Size < 1 || v.Size > limit || !regexp.MustCompile(`^[a-f0-9]{64}$`).MatchString(v.SHA256) {
		return nil, ErrValidation
	}
	if s == nil || s.client == nil {
		return nil, ErrArtifactUnavailable
	}
	call, stop := context.WithTimeout(ctx, 8*time.Second)
	defer stop()
	out, err := s.client.GetObject(call, &s3.GetObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(v.ObjectKey)})
	if err != nil {
		return nil, errors.Join(ErrArtifactUnavailable, err)
	}
	if out == nil || out.Body == nil {
		return nil, ErrArtifactUnavailable
	}
	b, readErr := io.ReadAll(io.LimitReader(out.Body, v.Size+1))
	closeErr := out.Body.Close()
	if readErr != nil || closeErr != nil {
		return nil, errors.Join(ErrArtifactUnavailable, readErr, closeErr)
	}
	if int64(len(b)) != v.Size {
		return nil, ErrArtifactConflict
	}
	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:]) != v.SHA256 {
		return nil, ErrArtifactConflict
	}
	if err = call.Err(); err != nil {
		return nil, err
	}
	return b, nil
}
