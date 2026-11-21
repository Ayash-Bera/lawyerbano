package attachments

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	"io"
	"regexp"
	"strings"
	"time"
)

type S3Options struct {
	StagingBucket, FrozenBucket string
	PartSize                    int64
	PresignTTL                  time.Duration
}
type S3Store struct {
	client    *s3.Client
	presigner *s3.PresignClient
	options   S3Options
}

var ErrUncertain = errors.New("attachment object operation outcome uncertain")
var attachmentBucket = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)

func NewS3Store(client *s3.Client, presigner *s3.PresignClient, options S3Options) (*S3Store, error) {
	if client == nil || presigner == nil || !attachmentBucket.MatchString(options.StagingBucket) || !attachmentBucket.MatchString(options.FrozenBucket) || options.StagingBucket == options.FrozenBucket || options.PartSize != 8<<20 || options.PresignTTL <= 0 || options.PresignTTL > 5*time.Minute {
		return nil, ErrValidation
	}
	copy := client.Options()
	copy.RetryMaxAttempts = 1
	copy.Retryer = nil
	return &S3Store{client: s3.New(copy), presigner: presigner, options: options}, nil
}
func (s *S3Store) Read(ctx context.Context, ref ObjectRef) (io.ReadCloser, error) {
	bucket, err := s.bucket(ref.Key)
	if err != nil {
		return nil, err
	}
	if !objectHeader(ref.ETag, 256) || !optionalObjectHeader(ref.Version, 1024) || ref.Bytes <= 0 || ref.Bytes > 250<<20 {
		return nil, ErrValidation
	}
	call, cancel := context.WithTimeout(ctx, 30*time.Second)
	input := &s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String(ref.Key), IfMatch: aws.String(ref.ETag)}
	if ref.Version != "" {
		input.VersionId = aws.String(ref.Version)
	}
	out, err := s.client.GetObject(call, input)
	if err != nil {
		cancel()
		return nil, attachmentStorageError(err, false)
	}
	if out == nil || out.Body == nil || aws.ToInt64(out.ContentLength) != ref.Bytes || aws.ToString(out.ETag) != ref.ETag || (ref.Version != "" && aws.ToString(out.VersionId) != ref.Version) {
		if out != nil && out.Body != nil {
			_ = out.Body.Close()
		}
		cancel()
		return nil, ErrIntegrity
	}
	return &attachmentBody{ReadCloser: out.Body, cancel: cancel}, nil
}
func (s *S3Store) Create(ctx context.Context, plan FreezePlan, source io.ReadSeeker) (ObjectRef, error) {
	if s == nil || s.client == nil {
		return ObjectRef{}, ErrUnavailable
	}
	if !validFreeze(plan) || !validHash(plan.SHA256) || source == nil {
		return ObjectRef{}, ErrValidation
	}
	metadata, err := json.Marshal(plan)
	if err != nil {
		return ObjectRef{}, fmt.Errorf("encode frozen binding: %w", err)
	}
	call, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := s.client.PutObject(call, &s3.PutObjectInput{Bucket: aws.String(s.options.FrozenBucket), Key: aws.String(plan.TargetKey), IfNoneMatch: aws.String("*"), Body: source, ContentLength: aws.Int64(plan.Source.Bytes), ContentType: aws.String("application/octet-stream"), Metadata: map[string]string{"freeze-plan": base64.RawURLEncoding.EncodeToString(metadata)}})
	if err != nil {
		return ObjectRef{}, attachmentStorageError(err, true)
	}
	if out == nil || !objectHeader(aws.ToString(out.ETag), 256) || !optionalObjectHeader(aws.ToString(out.VersionId), 1024) {
		return ObjectRef{}, ErrUncertain
	}
	return ObjectRef{Key: plan.TargetKey, ETag: *out.ETag, Version: aws.ToString(out.VersionId), Bytes: plan.Source.Bytes}, nil
}
func (s *S3Store) Inspect(ctx context.Context, key string) (ObjectRef, FreezePlan, error) {
	bucket, err := s.bucket(key)
	if err != nil {
		return ObjectRef{}, FreezePlan{}, err
	}
	if bucket != s.options.FrozenBucket {
		return ObjectRef{}, FreezePlan{}, ErrValidation
	}
	call, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := s.client.HeadObject(call, &s3.HeadObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
	if err != nil {
		return ObjectRef{}, FreezePlan{}, attachmentStorageError(err, false)
	}
	if out == nil || !objectHeader(aws.ToString(out.ETag), 256) || aws.ToInt64(out.ContentLength) <= 0 || aws.ToInt64(out.ContentLength) > 250<<20 {
		return ObjectRef{}, FreezePlan{}, ErrIntegrity
	}
	encoded := out.Metadata["freeze-plan"]
	if len(encoded) > 8192 {
		return ObjectRef{}, FreezePlan{}, ErrIntegrity
	}
	body, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return ObjectRef{}, FreezePlan{}, ErrIntegrity
	}
	var plan FreezePlan
	if json.Unmarshal(body, &plan) != nil || !validFreeze(plan) || !validHash(plan.SHA256) || plan.TargetKey != key || plan.Source.Bytes != *out.ContentLength {
		return ObjectRef{}, FreezePlan{}, ErrIntegrity
	}
	return ObjectRef{Key: key, ETag: *out.ETag, Version: aws.ToString(out.VersionId), Bytes: *out.ContentLength}, plan, nil
}
func (s *S3Store) bucket(key string) (string, error) {
	if s == nil || s.client == nil {
		return "", ErrUnavailable
	}
	parts := strings.Split(key, "/")
	if len(parts) == 2 && parts[0] == "staging" && validID(parts[1]) {
		return s.options.StagingBucket, nil
	}
	if len(parts) == 3 && parts[0] == "frozen" && validID(parts[1]) && validID(parts[2]) {
		return s.options.FrozenBucket, nil
	}
	return "", ErrValidation
}
func objectHeader(s string, limit int) bool { return s != "" && optionalObjectHeader(s, limit) }
func optionalObjectHeader(s string, limit int) bool {
	if len(s) > limit {
		return false
	}
	for _, r := range s {
		if r < 32 || r > 126 {
			return false
		}
	}
	return true
}
func attachmentStorageError(err error, mutation bool) error {
	var api smithy.APIError
	if errors.As(err, &api) {
		switch api.ErrorCode() {
		case "PreconditionFailed", "ConditionalRequestConflict":
			return ErrConflict
		case "NoSuchKey", "NoSuchUpload", "NotFound":
			if !mutation {
				return ErrNotFound
			}
		}
	}
	if mutation {
		return fmt.Errorf("private object write: %w", ErrUncertain)
	}
	return fmt.Errorf("private object read: %w", ErrUnavailable)
}

type attachmentBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *attachmentBody) Close() error { defer b.cancel(); return b.ReadCloser.Close() }
