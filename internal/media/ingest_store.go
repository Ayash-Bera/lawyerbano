package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

var _ IngestSourceStore = (*S3SourceStore)(nil)

func (s *S3SourceStore) BeginUpload(ctx context.Context, intent UploadIntent) (SourceUpload, error) {
	if !validUploadIntent(intent) {
		return SourceUpload{}, ErrValidation
	}
	upload, err := s.beginSource(ctx, intent.Object, &intent)
	if err != nil {
		return SourceUpload{}, err
	}
	return SourceUpload{Intent: intent, Checkpoint: upload}, nil
}

func (s *S3SourceStore) WriteUploadPart(ctx context.Context, upload SourceUpload, number int, reader io.Reader, size int64, hash string) (PartReceipt, error) {
	if !validSourceUpload(upload) {
		return PartReceipt{}, ErrValidation
	}
	if err := s.validate(ctx, upload.Intent.Object); err != nil {
		return PartReceipt{}, err
	}
	part := PartReceipt{Number: number, Offset: int64(number-1) * TransferPartBytes, Size: size, SHA256: hash, ETag: "pending"}
	// The service owns this immutable bounded buffer through the synchronous call.
	buffer, ok := reader.(*bytes.Reader)
	if !ok || buffer == nil || int64(buffer.Len()) != size || !validPart(upload.Intent.Object, part) {
		return PartReceipt{}, ErrValidation
	}
	copyReader := *buffer
	sum := sha256.New()
	if _, err := io.Copy(sum, &copyReader); err != nil || hex.EncodeToString(sum.Sum(nil)) != hash {
		return PartReceipt{}, ErrValidation
	}
	call, cancel := context.WithTimeout(ctx, sourceCallTimeout)
	defer cancel()
	if err := call.Err(); err != nil {
		return PartReceipt{}, err
	}
	out, err := s.client.UploadPart(call, &s3.UploadPartInput{Bucket: aws.String(s.bucket), Key: aws.String(upload.Intent.Object.Key), UploadId: aws.String(upload.Checkpoint.UploadID), PartNumber: aws.Int32(int32(number)), ContentLength: aws.Int64(size), Body: buffer})
	if err != nil {
		return PartReceipt{}, sourceStoreError(err, true)
	}
	if call.Err() != nil {
		return PartReceipt{}, sourceStoreError(call.Err(), true)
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

func (s *S3SourceStore) UploadParts(ctx context.Context, upload SourceUpload, cursor string) (PartPage, error) {
	if !validSourceUpload(upload) {
		return PartPage{}, ErrValidation
	}
	return s.Parts(ctx, upload.Checkpoint, cursor)
}

func (s *S3SourceStore) CompleteUpload(ctx context.Context, upload SourceUpload, parts []PartReceipt) (SourceWriteReceipt, error) {
	if !validSourceUpload(upload) {
		return SourceWriteReceipt{}, ErrValidation
	}
	if err := s.validate(ctx, upload.Intent.Object); err != nil {
		return SourceWriteReceipt{}, err
	}
	if _, err := PartManifestDigest(upload.Intent.Object, parts); err != nil {
		return SourceWriteReceipt{}, err
	}
	manifest := make([]types.CompletedPart, len(parts))
	for i, part := range parts {
		if !sourceETag(part.ETag) {
			return SourceWriteReceipt{}, ErrValidation
		}
		manifest[i] = types.CompletedPart{PartNumber: aws.Int32(int32(part.Number)), ETag: aws.String(part.ETag)}
	}
	call, cancel := context.WithTimeout(ctx, sourceCallTimeout)
	defer cancel()
	out, err := s.client.CompleteMultipartUpload(call, &s3.CompleteMultipartUploadInput{Bucket: aws.String(s.bucket), Key: aws.String(upload.Intent.Object.Key), UploadId: aws.String(upload.Checkpoint.UploadID), MultipartUpload: &types.CompletedMultipartUpload{Parts: manifest}, IfNoneMatch: aws.String("*")})
	if err != nil {
		return SourceWriteReceipt{}, sourceStoreError(err, true)
	}
	if call.Err() != nil {
		return SourceWriteReceipt{}, sourceStoreError(call.Err(), true)
	}
	if out == nil || aws.ToString(out.Bucket) != s.bucket || aws.ToString(out.Key) != upload.Intent.Object.Key || !sourceETag(aws.ToString(out.ETag)) {
		return SourceWriteReceipt{}, ErrProviderUncertain
	}
	inspection, err := s.InspectWrite(call, upload.Intent)
	if err != nil {
		return SourceWriteReceipt{}, sourceStoreError(err, true)
	}
	if inspection.Receipt == nil || inspection.Receipt.Receipt.ETag != *out.ETag || inspection.Receipt.Receipt.Version != aws.ToString(out.VersionId) {
		return SourceWriteReceipt{}, ErrProviderUncertain
	}
	return *inspection.Receipt, nil
}

func (s *S3SourceStore) InspectWrite(ctx context.Context, intent UploadIntent) (SourceWriteInspection, error) {
	if !validUploadIntent(intent) {
		return SourceWriteInspection{}, ErrValidation
	}
	inspection, err := s.inspectSource(ctx, intent.Object, &intent)
	if err != nil {
		return SourceWriteInspection{}, err
	}
	result := SourceWriteInspection{Intent: intent, Exists: inspection.Exists, ObservedAt: inspection.ObservedAt}
	if inspection.Receipt != nil {
		result.Receipt = &SourceWriteReceipt{Intent: intent, Receipt: *inspection.Receipt}
	}
	return result, nil
}

func (s *S3SourceStore) ReadUploadRange(ctx context.Context, receipt SourceWriteReceipt, offset, length int64) (io.ReadCloser, error) {
	if err := s.validate(ctx, receipt.Intent.Object); err != nil {
		return nil, err
	}
	if !validSourceWrite(receipt, s.now().UTC()) {
		return nil, ErrValidation
	}
	return s.readSourceRange(ctx, receipt.Receipt, offset, length, &receipt.Intent)
}

func (s *S3SourceStore) AbortUpload(ctx context.Context, upload SourceUpload) error {
	if !validSourceUpload(upload) {
		return ErrValidation
	}
	if err := s.validate(ctx, upload.Intent.Object); err != nil {
		return err
	}
	call, cancel := context.WithTimeout(ctx, sourceCallTimeout)
	defer cancel()
	out, err := s.client.AbortMultipartUpload(call, &s3.AbortMultipartUploadInput{Bucket: aws.String(s.bucket), Key: aws.String(upload.Intent.Object.Key), UploadId: aws.String(upload.Checkpoint.UploadID)})
	if err != nil {
		return sourceStoreError(err, true)
	}
	if call.Err() != nil {
		return sourceStoreError(call.Err(), true)
	}
	if out == nil {
		return ErrProviderUncertain
	}
	return nil
}
