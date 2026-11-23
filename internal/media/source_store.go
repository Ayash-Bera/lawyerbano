package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

type SourceStoreConfig struct {
	AccountID, AccessKeyID, SecretAccessKey, Bucket, Environment string
}

const sourceCallTimeout = 30 * time.Second
const sourceResponseLimit = 1 << 20

type S3SourceStore struct {
	client              *s3.Client
	bucket, environment string
	now                 func() time.Time
}

var _ SourceStore = (*S3SourceStore)(nil)

func NewSourceStore(c SourceStoreConfig, transport http.RoundTripper, now func() time.Time) (*S3SourceStore, error) {
	if !hexString(c.AccountID, 32) || !sourceHeader(c.AccessKeyID, 256) || !sourceHeader(c.SecretAccessKey, 4096) || !regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`).MatchString(c.Bucket) || !sourceEnvironment(c.Environment) || now == nil {
		return nil, ErrValidation
	}
	t := now()
	_, offset := t.Zone()
	if !timestamp(t) || offset != 0 {
		return nil, ErrValidation
	}
	if transport == nil {
		transport = http.DefaultTransport
	}
	host := c.AccountID + ".r2.cloudflarestorage.com"
	client := s3.New(s3.Options{
		Region: "auto", BaseEndpoint: aws.String("https://" + host), UsePathStyle: true,
		Credentials:                credentials.NewStaticCredentialsProvider(c.AccessKeyID, c.SecretAccessKey, ""),
		RetryMaxAttempts:           1,
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
		HTTPClient:                 &http.Client{Transport: sourceResponseBounds{transport, host}, Timeout: sourceCallTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	})
	return &S3SourceStore{client: client, bucket: c.Bucket, environment: c.Environment, now: now}, nil
}

func SourceObjectKey(environment, sourceKey string, generation uint64) (string, error) {
	if !sourceEnvironment(environment) || !hexString(sourceKey, 64) || !revision(generation) {
		return "", ErrValidation
	}
	return "media/sources/" + environment + "/" + sourceKey + "/" + strconv.FormatUint(generation, 10), nil
}

func (s *S3SourceStore) validate(ctx context.Context, object ObjectSpec) error {
	if ctx == nil {
		return ErrValidation
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if s == nil || s.client == nil || s.now == nil {
		return ErrUnavailable
	}
	key, err := SourceObjectKey(object.Environment, object.SourceKey, object.Generation)
	if err != nil || !validObject(object) || object.Bucket != s.bucket || object.Environment != s.environment || object.Key != key {
		return ErrValidation
	}
	return nil
}

func (s *S3SourceStore) Begin(ctx context.Context, object ObjectSpec) (UploadCheckpoint, error) {
	return s.beginSource(ctx, object, nil)
}

func (s *S3SourceStore) beginSource(ctx context.Context, object ObjectSpec, intent *UploadIntent) (UploadCheckpoint, error) {
	if err := s.validate(ctx, object); err != nil {
		return UploadCheckpoint{}, err
	}
	call, cancel := context.WithTimeout(ctx, sourceCallTimeout)
	defer cancel()
	binding, _ := digest(object)
	metadata := map[string]string{"source-binding": binding}
	if intent != nil {
		metadata["ingest-version"], metadata["ingest-write-id"] = "1", intent.DispatchID
	}
	out, err := s.client.CreateMultipartUpload(call, &s3.CreateMultipartUploadInput{Bucket: aws.String(s.bucket), Key: aws.String(object.Key), ContentType: aws.String("video/mp4"), Metadata: metadata})
	if err != nil {
		return UploadCheckpoint{}, sourceStoreError(err, true)
	}
	if err = call.Err(); err != nil {
		return UploadCheckpoint{}, sourceStoreError(err, true)
	}
	if out == nil || aws.ToString(out.Bucket) != s.bucket || aws.ToString(out.Key) != object.Key || !sourceHeader(aws.ToString(out.UploadId), 1024) {
		return UploadCheckpoint{}, ErrProviderUncertain
	}
	return UploadCheckpoint{Object: object, UploadID: *out.UploadId, Generation: object.Generation}, nil
}

func (s *S3SourceStore) WritePart(ctx context.Context, upload UploadCheckpoint, number int, reader io.Reader, size int64, hash string) (PartReceipt, error) {
	if err := s.validate(ctx, upload.Object); err != nil {
		return PartReceipt{}, err
	}
	part := PartReceipt{Number: number, Offset: int64(number-1) * TransferPartBytes, Size: size, SHA256: hash, ETag: "pending"}
	if !validUpload(upload) || !sourceHeader(upload.UploadID, 1024) || reader == nil || !validPart(upload.Object, part) {
		return PartReceipt{}, ErrValidation
	}
	call, cancel := context.WithTimeout(ctx, sourceCallTimeout)
	defer cancel()
	// Only one bounded part is buffered, so its digest is checked before any mutation.
	if closer, ok := reader.(io.ReadCloser); ok {
		stop := context.AfterFunc(call, func() { _ = closer.Close() })
		defer stop()
	}
	body, err := io.ReadAll(io.LimitReader(sourceInputReader{call, reader}, size+1))
	if err != nil {
		return PartReceipt{}, sourceStoreError(err, false)
	}
	if err = call.Err(); err != nil {
		return PartReceipt{}, err
	}
	sum := sha256.Sum256(body)
	if int64(len(body)) != size || hex.EncodeToString(sum[:]) != hash {
		return PartReceipt{}, ErrValidation
	}
	out, err := s.client.UploadPart(call, &s3.UploadPartInput{Bucket: aws.String(s.bucket), Key: aws.String(upload.Object.Key), UploadId: aws.String(upload.UploadID), PartNumber: aws.Int32(int32(number)), ContentLength: aws.Int64(size), Body: bytes.NewReader(body)})
	if err != nil {
		return PartReceipt{}, sourceStoreError(err, true)
	}
	if err = call.Err(); err != nil {
		return PartReceipt{}, sourceStoreError(err, true)
	}
	if out == nil || !sourceETag(aws.ToString(out.ETag)) {
		return PartReceipt{}, ErrProviderUncertain
	}
	if out.ChecksumSHA256 != nil {
		observed, ok := sourceChecksum(*out.ChecksumSHA256)
		if !ok || observed != hash {
			return PartReceipt{}, ErrProviderUncertain
		}
	}
	part.ETag = *out.ETag
	return part, nil
}

func (s *S3SourceStore) Parts(ctx context.Context, upload UploadCheckpoint, cursor string) (PartPage, error) {
	if err := s.validate(ctx, upload.Object); err != nil {
		return PartPage{}, err
	}
	after, err := ParsePartCursor(upload, cursor)
	if err != nil || !sourceHeader(upload.UploadID, 1024) {
		return PartPage{}, ErrValidation
	}
	call, cancel := context.WithTimeout(ctx, sourceCallTimeout)
	defer cancel()
	in := &s3.ListPartsInput{Bucket: aws.String(s.bucket), Key: aws.String(upload.Object.Key), UploadId: aws.String(upload.UploadID), MaxParts: aws.Int32(MaximumListedParts)}
	if after > 0 {
		in.PartNumberMarker = aws.String(strconv.Itoa(after))
	}
	out, err := s.client.ListParts(call, in)
	if err != nil {
		return PartPage{}, sourceStoreError(err, false)
	}
	if err = call.Err(); err != nil {
		return PartPage{}, err
	}
	if out == nil || aws.ToString(out.Bucket) != s.bucket || aws.ToString(out.Key) != upload.Object.Key || aws.ToString(out.UploadId) != upload.UploadID || out.IsTruncated == nil || len(out.Parts) > MaximumListedParts {
		return PartPage{}, ErrConflict
	}
	marker := aws.ToString(out.PartNumberMarker)
	if (after == 0 && marker != "" && marker != "0") || (after > 0 && marker != strconv.Itoa(after)) {
		return PartPage{}, ErrConflict
	}
	if out.MaxParts != nil && (*out.MaxParts < 1 || *out.MaxParts > MaximumListedParts || len(out.Parts) > int(*out.MaxParts)) {
		return PartPage{}, ErrConflict
	}
	page := PartPage{Upload: upload, Cursor: cursor, Parts: make([]ListedPart, 0, len(out.Parts)), Terminal: !*out.IsTruncated}
	for i, p := range out.Parts {
		n := after + i + 1
		if p.PartNumber == nil || int(*p.PartNumber) != n || n > partCount(upload.Object.Size) || p.Size == nil || *p.Size != min(TransferPartBytes, upload.Object.Size-int64(n-1)*TransferPartBytes) || !sourceETag(aws.ToString(p.ETag)) {
			return PartPage{}, ErrConflict
		}
		part := ListedPart{Number: n, Size: *p.Size, ETag: *p.ETag}
		if p.ChecksumSHA256 != nil {
			hash, ok := sourceChecksum(*p.ChecksumSHA256)
			if !ok {
				return PartPage{}, ErrConflict
			}
			part.SHA256 = &hash
		}
		page.Parts = append(page.Parts, part)
	}
	if page.Terminal {
		if aws.ToString(out.NextPartNumberMarker) != "" {
			return PartPage{}, ErrConflict
		}
	} else {
		last := after + len(out.Parts)
		if len(out.Parts) == 0 || aws.ToString(out.NextPartNumberMarker) != strconv.Itoa(last) {
			return PartPage{}, ErrConflict
		}
		page.NextCursor, err = PartCursor(upload, last)
		if err != nil {
			return PartPage{}, ErrConflict
		}
	}
	return page, nil
}

func (s *S3SourceStore) Complete(ctx context.Context, upload UploadCheckpoint, retained []PartReceipt) (ObjectReceipt, error) {
	if err := s.validate(ctx, upload.Object); err != nil {
		return ObjectReceipt{}, err
	}
	if !validUpload(upload) || !sourceHeader(upload.UploadID, 1024) {
		return ObjectReceipt{}, ErrValidation
	}
	if _, err := PartManifestDigest(upload.Object, retained); err != nil {
		return ObjectReceipt{}, err
	}
	call, cancel := context.WithTimeout(ctx, sourceCallTimeout)
	defer cancel()
	var pages []PartPage
	cursor := ""
	for len(pages) < MaximumTransferParts {
		page, err := s.Parts(call, upload, cursor)
		if err != nil {
			return ObjectReceipt{}, err
		}
		pages = append(pages, page)
		if page.Terminal {
			break
		}
		cursor = page.NextCursor
	}
	parts, err := ReconcileParts(upload, retained, pages)
	if err != nil {
		return ObjectReceipt{}, err
	}
	completed := make([]types.CompletedPart, len(parts))
	for i, p := range parts {
		completed[i] = types.CompletedPart{PartNumber: aws.Int32(int32(p.Number)), ETag: aws.String(p.ETag)}
	}
	if err = call.Err(); err != nil {
		return ObjectReceipt{}, err
	}
	out, err := s.client.CompleteMultipartUpload(call, &s3.CompleteMultipartUploadInput{Bucket: aws.String(s.bucket), Key: aws.String(upload.Object.Key), UploadId: aws.String(upload.UploadID), MultipartUpload: &types.CompletedMultipartUpload{Parts: completed}, IfNoneMatch: aws.String("*")})
	if err != nil {
		return ObjectReceipt{}, sourceStoreError(err, true)
	}
	if err = call.Err(); err != nil {
		return ObjectReceipt{}, sourceStoreError(err, true)
	}
	if out == nil || aws.ToString(out.Bucket) != s.bucket || aws.ToString(out.Key) != upload.Object.Key || !sourceETag(aws.ToString(out.ETag)) {
		return ObjectReceipt{}, ErrProviderUncertain
	}
	inspection, err := s.Inspect(call, upload.Object)
	if err != nil {
		return ObjectReceipt{}, sourceStoreError(err, true)
	}
	if inspection.Receipt == nil || inspection.Receipt.ETag != *out.ETag || inspection.Receipt.Version != aws.ToString(out.VersionId) {
		return ObjectReceipt{}, ErrProviderUncertain
	}
	return *inspection.Receipt, nil
}

func (s *S3SourceStore) Inspect(ctx context.Context, object ObjectSpec) (ObjectInspection, error) {
	return s.inspectSource(ctx, object, nil)
}

func (s *S3SourceStore) inspectSource(ctx context.Context, object ObjectSpec, intent *UploadIntent) (ObjectInspection, error) {
	if err := s.validate(ctx, object); err != nil {
		return ObjectInspection{}, err
	}
	call, cancel := context.WithTimeout(ctx, sourceCallTimeout)
	defer cancel()
	out, err := s.client.HeadObject(call, &s3.HeadObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(object.Key)})
	if call.Err() != nil {
		return ObjectInspection{}, sourceStoreError(call.Err(), false)
	}
	if err != nil {
		var response *smithyhttp.ResponseError
		if errors.As(err, &response) && response.HTTPStatusCode() == http.StatusNotFound {
			exists := false
			return ObjectInspection{Object: object, Exists: &exists, ObservedAt: s.now().UTC()}, nil
		}
		return ObjectInspection{}, sourceStoreError(err, false)
	}
	binding, _ := digest(object)
	if out == nil || out.ContentLength == nil || *out.ContentLength != object.Size || !sourceETag(aws.ToString(out.ETag)) || out.Metadata["source-binding"] != binding || (out.VersionId != nil && !sourceHeader(*out.VersionId, 1024)) || aws.ToBool(out.DeleteMarker) {
		return ObjectInspection{}, ErrConflict
	}
	if intent != nil && (out.Metadata["ingest-version"] != "1" || out.Metadata["ingest-write-id"] != intent.DispatchID) {
		return ObjectInspection{}, ErrConflict
	}
	now := s.now().UTC()
	receipt := ObjectReceipt{Object: object, Version: aws.ToString(out.VersionId), ETag: *out.ETag, Size: *out.ContentLength, ObservedAt: now}
	if !validReceipt(receipt, now) {
		return ObjectInspection{}, ErrConflict
	}
	exists := true
	return ObjectInspection{Object: object, Exists: &exists, Receipt: &receipt, ObservedAt: now}, nil
}

func (s *S3SourceStore) ReadRange(ctx context.Context, receipt ObjectReceipt, offset, length int64) (io.ReadCloser, error) {
	return s.readSourceRange(ctx, receipt, offset, length, nil)
}

func (s *S3SourceStore) readSourceRange(ctx context.Context, receipt ObjectReceipt, offset, length int64, intent *UploadIntent) (io.ReadCloser, error) {
	if err := s.validate(ctx, receipt.Object); err != nil {
		return nil, err
	}
	if !validReceipt(receipt, s.now().UTC()) || !sourceETag(receipt.ETag) || (receipt.Version != "" && !sourceHeader(receipt.Version, 1024)) || offset < 0 || length <= 0 || offset >= receipt.Size || length > receipt.Size-offset {
		return nil, ErrValidation
	}
	call, cancel := context.WithTimeout(ctx, sourceCallTimeout)
	in := &s3.GetObjectInput{Bucket: aws.String(s.bucket), Key: aws.String(receipt.Object.Key), Range: aws.String(fmt.Sprintf("bytes=%d-%d", offset, offset+length-1)), IfMatch: aws.String(receipt.ETag)}
	if receipt.Version != "" {
		in.VersionId = aws.String(receipt.Version)
	}
	out, err := s.client.GetObject(call, in)
	if err != nil {
		cancel()
		return nil, sourceStoreError(err, false)
	}
	binding, _ := digest(receipt.Object)
	expectedRange := fmt.Sprintf("bytes %d-%d/%d", offset, offset+length-1, receipt.Size)
	if out == nil || out.Body == nil || out.ContentLength == nil || *out.ContentLength != length || aws.ToString(out.ContentRange) != expectedRange || aws.ToString(out.ETag) != receipt.ETag || aws.ToString(out.VersionId) != receipt.Version || out.Metadata["source-binding"] != binding || aws.ToBool(out.DeleteMarker) || (out.ContentEncoding != nil && *out.ContentEncoding != "identity") || intent != nil && (out.Metadata["ingest-version"] != "1" || out.Metadata["ingest-write-id"] != intent.DispatchID) {
		if out != nil && out.Body != nil {
			_ = out.Body.Close()
		}
		cancel()
		return nil, ErrConflict
	}
	if err = call.Err(); err != nil {
		_ = out.Body.Close()
		cancel()
		return nil, err
	}
	body := &sourceCloseOnce{ReadCloser: out.Body}
	reader := &sourceRangeReader{ctx: call, body: body, remaining: length, cancel: cancel}
	reader.stop = context.AfterFunc(call, func() { _ = body.Close() })
	return reader, nil
}

func sourceEnvironment(s string) bool { return identifier(s, 64) && s != "." && s != ".." }

func sourceHeader(s string, limit int) bool {
	if s == "" || len(s) > limit {
		return false
	}
	for _, r := range s {
		if r < 33 || r > 126 {
			return false
		}
	}
	return true
}

func sourceETag(s string) bool {
	return sourceHeader(s, 1024) && len(s) > 2 && s[0] == '"' && s[len(s)-1] == '"' && !strings.Contains(s[1:len(s)-1], "\"")
}

func sourceChecksum(value string) (string, bool) {
	if len(value) != 44 {
		return "", false
	}
	b, err := base64.StdEncoding.Strict().DecodeString(value)
	return hex.EncodeToString(b), err == nil && len(b) == sha256.Size
}

func sourceStoreError(err error, mutation bool) error {
	var cancellation error
	if errors.Is(err, context.Canceled) {
		cancellation = context.Canceled
	} else if errors.Is(err, context.DeadlineExceeded) {
		cancellation = context.DeadlineExceeded
	}
	if mutation {
		return errors.Join(ErrProviderUncertain, cancellation)
	}
	if cancellation != nil {
		return cancellation
	}
	var response *smithyhttp.ResponseError
	if errors.Is(err, ErrConflict) || (errors.As(err, &response) && response.HTTPStatusCode() == http.StatusPreconditionFailed) {
		return ErrConflict
	}
	return ErrUnavailable
}

type sourceInputReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r sourceInputReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := r.reader.Read(p)
	if canceled := r.ctx.Err(); canceled != nil {
		return 0, canceled
	}
	return n, err
}

type sourceResponseBounds struct {
	base http.RoundTripper
	host string
}

func (b sourceResponseBounds) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" || r.URL.Host != b.host || r.URL.User != nil {
		return nil, ErrValidation
	}
	out, err := b.base.RoundTrip(r)
	if err != nil {
		if out != nil && out.Body != nil {
			_ = out.Body.Close()
		}
		return nil, sourceStoreError(err, false)
	}
	if out == nil || out.Body == nil {
		return nil, ErrUnavailable
	}
	headerBytes := 0
	for k, values := range out.Header {
		headerBytes += len(k)
		for _, v := range values {
			headerBytes += len(v)
		}
	}
	if headerBytes > 64<<10 {
		_ = out.Body.Close()
		return nil, ErrUnavailable
	}
	if r.Method == http.MethodGet && r.URL.Query().Get("uploadId") == "" && out.StatusCode >= 200 && out.StatusCode < 300 {
		if out.StatusCode != http.StatusPartialContent {
			_ = out.Body.Close()
			return nil, ErrConflict
		}
		return out, nil
	}
	stream := &sourceCloseOnce{ReadCloser: out.Body}
	stop := context.AfterFunc(r.Context(), func() { _ = stream.Close() })
	body, readErr := io.ReadAll(io.LimitReader(sourceInputReader{r.Context(), stream}, sourceResponseLimit+1))
	stop()
	closeErr := stream.Close()
	if readErr != nil || closeErr != nil {
		return nil, sourceStoreError(errors.Join(readErr, closeErr), false)
	}
	if len(body) > sourceResponseLimit {
		return nil, ErrUnavailable
	}
	out.Body = io.NopCloser(bytes.NewReader(body))
	return out, nil
}

type sourceCloseOnce struct {
	io.ReadCloser
	once sync.Once
	err  error
}

func (b *sourceCloseOnce) Close() error {
	b.once.Do(func() { b.err = b.ReadCloser.Close() })
	return b.err
}

type sourceRangeReader struct {
	ctx       context.Context
	body      io.ReadCloser
	remaining int64
	cancel    context.CancelFunc
	stop      func() bool
	once      sync.Once
	closeErr  error
	finished  bool
}

func (r *sourceRangeReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.finished {
		return 0, io.EOF
	}
	if err := r.ctx.Err(); err != nil {
		_ = r.Close()
		return 0, err
	}
	if r.remaining == 0 {
		var extra [1]byte
		n, err := r.body.Read(extra[:])
		if canceled := r.ctx.Err(); canceled != nil {
			_ = r.Close()
			return 0, canceled
		}
		if n > 0 {
			_ = r.Close()
			return 0, ErrConflict
		}
		if err == io.EOF {
			r.finished = true
			return 0, r.finish()
		}
		if err != nil {
			_ = r.Close()
			return 0, sourceStoreError(err, false)
		}
		return 0, nil
	}
	if int64(len(p)) > r.remaining {
		p = p[:r.remaining]
	}
	n, err := r.body.Read(p)
	r.remaining -= int64(n)
	if canceled := r.ctx.Err(); canceled != nil {
		_ = r.Close()
		return 0, canceled
	}
	if err == io.EOF {
		if r.remaining != 0 {
			_ = r.Close()
			return n, ErrConflict
		}
		r.finished = true
		return n, r.finish()
	}
	if err != nil {
		_ = r.Close()
		return n, sourceStoreError(err, false)
	}
	return n, nil
}

func (r *sourceRangeReader) finish() error {
	if err := r.Close(); err != nil {
		return err
	}
	return io.EOF
}

func (r *sourceRangeReader) Close() error {
	r.once.Do(func() {
		if r.stop != nil {
			r.stop()
		}
		if err := r.body.Close(); err != nil {
			r.closeErr = sourceStoreError(err, false)
		}
		r.cancel()
	})
	return r.closeErr
}
