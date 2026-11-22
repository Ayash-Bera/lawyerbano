package recovery

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

type JournalInventory interface {
	ReadInventory(context.Context, int64) ([]Evidence, error)
}

// ReadInventory derives membership from independent objects, including rows absent from SQL.
func (j *ObjectJournal) ReadInventory(parent context.Context, epoch int64) ([]Evidence, error) {
	if j == nil || epoch < 1 {
		return nil, ErrHeld
	}
	ctx, cancel := context.WithTimeout(parent, 12*time.Second)
	defer cancel()
	listed, err := j.client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(j.bucket), Prefix: aws.String(j.prefix), MaxKeys: aws.Int32(1000)})
	if err != nil {
		return nil, ErrUnavailable
	}
	if aws.ToBool(listed.IsTruncated) || len(listed.Contents) > MaxActiveReceipts {
		return nil, ErrHeld
	}
	out := make([]Evidence, 0, len(listed.Contents))
	seen := map[string]bool{}
	for _, object := range listed.Contents {
		key := aws.ToString(object.Key)
		if !strings.HasPrefix(key, j.prefix) || seen[key] {
			return nil, ErrHeld
		}
		seen[key] = true
		got, err := j.client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(j.bucket), Key: aws.String(key)})
		if err != nil || got.Body == nil {
			return nil, ErrUnavailable
		}
		b, readErr := io.ReadAll(io.LimitReader(got.Body, maxEvidence+1))
		closeErr := got.Body.Close()
		if readErr != nil || closeErr != nil {
			return nil, ErrUnavailable
		}
		var sealed sealedEvidence
		if len(b) > maxEvidence || json.Unmarshal(b, &sealed) != nil || sealed.Version != 1 || sealed.KeyID != j.keyID || len(sealed.Nonce) != j.aead.NonceSize() {
			return nil, ErrHeld
		}
		plain, err := j.aead.Open(nil, sealed.Nonce, sealed.Ciphertext, []byte(j.bucket+"/"+key+"/"+j.keyID))
		if err != nil {
			return nil, ErrHeld
		}
		var e Evidence
		if DecodeCanonical(plain, &e, maxEvidence) != nil || !validID(e.OperationID) || (e.Stage != "intent" && e.Stage != "applied") || !journalName.MatchString(e.Kind) || key != j.prefix+e.OperationID+"/"+e.Stage+".json" {
			return nil, ErrHeld
		}
		var header struct {
			Epoch int64 `json:"epoch"`
		}
		if json.Unmarshal(e.Body, &header) != nil || header.Epoch != epoch {
			return nil, ErrHeld
		}
		out = append(out, e)
	}
	return out, nil
}
