package attachments

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"strconv"
	"strings"
	"time"
)

func (s *S3Store) Begin(ctx context.Context, u Upload) (string, error) {
	if err := s.upload(u, false); err != nil {
		return "", err
	}
	call, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := s.client.CreateMultipartUpload(call, &s3.CreateMultipartUploadInput{Bucket: aws.String(s.options.StagingBucket), Key: aws.String("staging/" + u.ID), ContentType: aws.String("application/octet-stream"), Metadata: uploadMetadata(u)})
	if err != nil {
		return "", attachmentStorageError(err, true)
	}
	if out == nil || !objectHeader(aws.ToString(out.UploadId), 1024) || aws.ToString(out.Bucket) != s.options.StagingBucket || aws.ToString(out.Key) != "staging/"+u.ID {
		return "", ErrUncertain
	}
	return *out.UploadId, nil
}
func (s *S3Store) PresignPart(ctx context.Context, u Upload, part Part) (SignedPart, error) {
	if err := s.upload(u, true); err != nil {
		return SignedPart{}, err
	}
	if !s.part(u, part) {
		return SignedPart{}, ErrValidation
	}
	ttl := min(s.options.PresignTTL, time.Until(u.ExpiresAt))
	if ttl < time.Second {
		return SignedPart{}, ErrConflict
	}
	out, err := s.presigner.PresignUploadPart(ctx, &s3.UploadPartInput{Bucket: aws.String(s.options.StagingBucket), Key: aws.String("staging/" + u.ID), UploadId: aws.String(u.MultipartID), PartNumber: aws.Int32(int32(part.Number)), ContentLength: aws.Int64(part.Bytes)}, func(o *s3.PresignOptions) { o.Expires = ttl })
	if err != nil {
		return SignedPart{}, attachmentStorageError(err, false)
	}
	if out == nil || out.Method != "PUT" || out.URL == "" {
		return SignedPart{}, ErrUnavailable
	}
	result := SignedPart{Number: part.Number, Bytes: part.Bytes, URL: out.URL, Headers: map[string]string{}, ExpiresAt: time.Now().UTC().Add(ttl)}
	for k, values := range out.SignedHeader {
		if strings.EqualFold(k, "host") || strings.EqualFold(k, "content-length") {
			continue
		}
		if len(values) != 1 || !objectHeader(values[0], 2048) {
			return SignedPart{}, ErrUnavailable
		}
		result.Headers[k] = values[0]
	}
	return result, nil
}
func (s *S3Store) Complete(ctx context.Context, u Upload, parts []Part) (ObjectRef, error) {
	if err := s.upload(u, true); err != nil {
		return ObjectRef{}, err
	}
	count := int((u.ExpectedBytes + s.options.PartSize - 1) / s.options.PartSize)
	if len(parts) != count {
		return ObjectRef{}, ErrValidation
	}
	for i, part := range parts {
		if part.Number != i+1 || !s.part(u, part) || !objectHeader(part.ETag, 256) {
			return ObjectRef{}, ErrValidation
		}
	}
	call, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	listed, err := s.client.ListParts(call, &s3.ListPartsInput{Bucket: aws.String(s.options.StagingBucket), Key: aws.String("staging/" + u.ID), UploadId: aws.String(u.MultipartID), MaxParts: aws.Int32(50)})
	if err != nil {
		return ObjectRef{}, attachmentStorageError(err, false)
	}
	if listed == nil || aws.ToBool(listed.IsTruncated) || len(listed.Parts) != count {
		return ObjectRef{}, ErrIntegrity
	}
	completed := make([]types.CompletedPart, 0, count)
	for i, observed := range listed.Parts {
		part := parts[i]
		if aws.ToInt32(observed.PartNumber) != int32(part.Number) || aws.ToInt64(observed.Size) != part.Bytes || aws.ToString(observed.ETag) != part.ETag {
			return ObjectRef{}, ErrIntegrity
		}
		completed = append(completed, types.CompletedPart{PartNumber: aws.Int32(int32(part.Number)), ETag: aws.String(part.ETag)})
	}
	out, err := s.client.CompleteMultipartUpload(call, &s3.CompleteMultipartUploadInput{Bucket: aws.String(s.options.StagingBucket), Key: aws.String("staging/" + u.ID), UploadId: aws.String(u.MultipartID), IfNoneMatch: aws.String("*"), MultipartUpload: &types.CompletedMultipartUpload{Parts: completed}})
	if err != nil {
		return ObjectRef{}, attachmentStorageError(err, true)
	}
	if out == nil || !objectHeader(aws.ToString(out.ETag), 256) {
		return ObjectRef{}, ErrUncertain
	}
	ref, err := s.Staging(call, u)
	if err != nil {
		return ObjectRef{}, ErrUncertain
	}
	if ref.ETag != *out.ETag || (out.VersionId != nil && ref.Version != *out.VersionId) {
		return ObjectRef{}, ErrIntegrity
	}
	return ref, nil
}
func (s *S3Store) Staging(ctx context.Context, u Upload) (ObjectRef, error) {
	if err := s.upload(u, false); err != nil {
		return ObjectRef{}, err
	}
	call, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := s.client.HeadObject(call, &s3.HeadObjectInput{Bucket: aws.String(s.options.StagingBucket), Key: aws.String("staging/" + u.ID)})
	if err != nil {
		return ObjectRef{}, attachmentStorageError(err, false)
	}
	if out == nil || !objectHeader(aws.ToString(out.ETag), 256) || aws.ToInt64(out.ContentLength) != u.ExpectedBytes {
		return ObjectRef{}, ErrIntegrity
	}
	for key, value := range uploadMetadata(u) {
		if out.Metadata[key] != value {
			return ObjectRef{}, ErrIntegrity
		}
	}
	return ObjectRef{Key: "staging/" + u.ID, ETag: *out.ETag, Version: aws.ToString(out.VersionId), Bytes: u.ExpectedBytes}, nil
}
func (s *S3Store) Abort(ctx context.Context, u Upload) error {
	if err := s.upload(u, true); err != nil {
		return err
	}
	call, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, err := s.client.AbortMultipartUpload(call, &s3.AbortMultipartUploadInput{Bucket: aws.String(s.options.StagingBucket), Key: aws.String("staging/" + u.ID), UploadId: aws.String(u.MultipartID)})
	if err != nil {
		return attachmentStorageError(err, true)
	}
	return nil
}
func (s *S3Store) upload(u Upload, multipart bool) error {
	if s == nil || s.client == nil || s.presigner == nil {
		return ErrUnavailable
	}
	if !validID(u.ID) || !validID(u.OperationID) || u.Binding.Validate() != nil || CheckQuota(u.Binding.Purpose, 0, 0, u.ExpectedBytes) != nil || u.ExpiresAt.IsZero() || (multipart && !objectHeader(u.MultipartID, 1024)) {
		return ErrValidation
	}
	return nil
}
func (s *S3Store) part(u Upload, p Part) bool {
	if p.Number < 1 || p.Number > 50 {
		return false
	}
	offset := int64(p.Number-1) * s.options.PartSize
	return offset < u.ExpectedBytes && p.Bytes == min(s.options.PartSize, u.ExpectedBytes-offset)
}
func uploadMetadata(u Upload) map[string]string {
	body, _ := json.Marshal(u.Binding)
	return map[string]string{"attachment-upload": u.ID, "attachment-operation": u.OperationID, "attachment-binding": base64.RawURLEncoding.EncodeToString(body), "attachment-length": strconv.FormatInt(u.ExpectedBytes, 10)}
}
