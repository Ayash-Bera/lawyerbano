package recovery

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
)

type StorageConfig struct{ AccountID, AccessKeyID, SecretAccessKey, Bucket string }
type recoveryObjectsReader struct {
	client objectAPI
	bucket string
}
type recoveryObjectsWriter struct {
	client objectAPI
	bucket string
}

func recoveryObjectClient(c StorageConfig) (objectAPI, error) {
	if !regexp.MustCompile(`^[a-f0-9]{32}$`).MatchString(c.AccountID) || c.AccessKeyID == "" || c.SecretAccessKey == "" || !journalName.MatchString(c.Bucket) {
		return nil, ErrUnavailable
	}
	return s3.New(s3.Options{Region: "auto", BaseEndpoint: aws.String("https://" + c.AccountID + ".r2.cloudflarestorage.com"), Credentials: credentials.NewStaticCredentialsProvider(c.AccessKeyID, c.SecretAccessKey, ""), HTTPClient: &http.Client{Timeout: ObjectBudget}, RetryMaxAttempts: 1, RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired, ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired}), nil
}
func NewRecoveryObjectReader(c StorageConfig) (ObjectReader, error) {
	client, err := recoveryObjectClient(c)
	if err != nil {
		return nil, err
	}
	return &recoveryObjectsReader{client, c.Bucket}, nil
}
func NewRecoveryObjectWriter(c StorageConfig) (ControlWriter, error) {
	client, err := recoveryObjectClient(c)
	if err != nil {
		return nil, err
	}
	return &recoveryObjectsWriter{client, c.Bucket}, nil
}
func safeObjectKey(key string) bool {
	if len(key) == 0 || len(key) > 256 || strings.HasPrefix(key, "/") || strings.Contains(key, "..") || strings.ContainsAny(key, "\\?#\r\n\x00") {
		return false
	}
	for _, s := range strings.Split(key, "/") {
		if !journalName.MatchString(s) {
			return false
		}
	}
	return true
}
func (r *recoveryObjectsReader) Get(parent context.Context, key string, max int) ([]byte, string, error) {
	if r == nil || !safeObjectKey(key) || max < 1 || max > maxSealedChunkBytes {
		return nil, "", ErrHeld
	}
	ctx, cancel := context.WithTimeout(parent, ObjectBudget)
	defer cancel()
	got, err := r.client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(r.bucket), Key: aws.String(key)})
	if err != nil {
		var api smithy.APIError
		if errors.As(err, &api) && (api.ErrorCode() == "NoSuchKey" || api.ErrorCode() == "NotFound") {
			return nil, "", ErrObjectMissing
		}
		return nil, "", ErrUnavailable
	}
	if got.Body == nil {
		return nil, "", ErrUnavailable
	}
	b, readErr := io.ReadAll(io.LimitReader(got.Body, int64(max)+1))
	closeErr := got.Body.Close()
	if readErr != nil || closeErr != nil {
		return nil, "", ErrUnavailable
	}
	if len(b) > max || got.ContentLength != nil && *got.ContentLength != int64(len(b)) || aws.ToString(got.ETag) == "" {
		return nil, "", ErrHeld
	}
	return b, aws.ToString(got.ETag), nil
}
func (r *recoveryObjectsReader) List(parent context.Context, prefix string, max int) ([]ObjectInfo, error) {
	if r == nil || !strings.HasSuffix(prefix, "/") || !safeObjectKey(strings.TrimSuffix(prefix, "/")) || max < 1 || max > MaxInventoryItems {
		return nil, ErrHeld
	}
	ctx, cancel := context.WithTimeout(parent, ObjectBudget)
	defer cancel()
	var out []ObjectInfo
	token, last := "", ""
	tokens := map[string]bool{}
	for page := 0; page < 5; page++ {
		in := &s3.ListObjectsV2Input{Bucket: aws.String(r.bucket), Prefix: aws.String(prefix), MaxKeys: aws.Int32(1000)}
		if token != "" {
			in.ContinuationToken = aws.String(token)
		}
		got, err := r.client.ListObjectsV2(ctx, in)
		if err != nil {
			return nil, ErrUnavailable
		}
		for _, item := range got.Contents {
			key := aws.ToString(item.Key)
			size := aws.ToInt64(item.Size)
			if !strings.HasPrefix(key, prefix) || !safeObjectKey(key) || key <= last || size < 1 || len(out) >= max {
				return nil, ErrHeld
			}
			out = append(out, ObjectInfo{key, size})
			last = key
		}
		if !aws.ToBool(got.IsTruncated) {
			return out, nil
		}
		token = aws.ToString(got.NextContinuationToken)
		if token == "" || tokens[token] || len(got.Contents) == 0 {
			return nil, ErrHeld
		}
		tokens[token] = true
	}
	return nil, ErrHeld
}
func (w *recoveryObjectsWriter) put(parent context.Context, key string, b []byte, etag string, create bool) error {
	if w == nil || !safeObjectKey(key) || len(b) == 0 || len(b) > maxSealedChunkBytes {
		return ErrHeld
	}
	ctx, cancel := context.WithTimeout(parent, ObjectBudget)
	defer cancel()
	in := &s3.PutObjectInput{Bucket: aws.String(w.bucket), Key: aws.String(key), Body: bytes.NewReader(b), ContentType: aws.String("application/json")}
	if create || etag == "" {
		in.IfNoneMatch = aws.String("*")
	} else {
		in.IfMatch = aws.String(etag)
	}
	_, err := w.client.PutObject(ctx, in)
	if err != nil {
		return ErrUnavailable
	}
	return nil
}
func (w *recoveryObjectsWriter) Create(ctx context.Context, key string, b []byte) error {
	return w.put(ctx, key, b, "", true)
}
func (w *recoveryObjectsWriter) CompareAndSwap(ctx context.Context, key, etag string, b []byte) error {
	if key != controlHeadKey {
		return ErrHeld
	}
	return w.put(ctx, key, b, etag, false)
}
