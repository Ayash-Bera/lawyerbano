package recovery

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/google/uuid"
)

var ErrConflict = errors.New("independent receipt conflicts with operation")
var journalName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,100}$`)

const maxEvidence = 256 << 10

type Evidence struct {
	OperationID string          `json:"operation_id"`
	Stage       string          `json:"stage"`
	Kind        string          `json:"kind"`
	Body        json.RawMessage `json:"body"`
}
type EvidenceJournal interface {
	Record(context.Context, Evidence) error
	Verify(context.Context, int64, []Evidence) error
}
type R2Config struct {
	AccountID, AccessKeyID, SecretAccessKey, Bucket, KeyID string
	EncryptionKey                                          []byte
}
type objectAPI interface {
	PutObject(context.Context, *s3.PutObjectInput, ...func(*s3.Options)) (*s3.PutObjectOutput, error)
	GetObject(context.Context, *s3.GetObjectInput, ...func(*s3.Options)) (*s3.GetObjectOutput, error)
	ListObjectsV2(context.Context, *s3.ListObjectsV2Input, ...func(*s3.Options)) (*s3.ListObjectsV2Output, error)
}

// This bounded gate deliberately stops before journal compaction is required.
func (j *ObjectJournal) Verify(parent context.Context, epoch int64, records []Evidence) error {
	if j == nil || epoch < 1 {
		return ErrUnavailable
	}
	if len(records) > 1000 {
		return ErrHeld
	}
	expected := map[string][]byte{}
	for _, r := range records {
		var header struct {
			Epoch int64 `json:"epoch"`
		}
		if json.Unmarshal(r.Body, &header) != nil || header.Epoch != epoch {
			return ErrHeld
		}
		key := j.prefix + r.OperationID + "/" + r.Stage + ".json"
		encoded, err := json.Marshal(r)
		if err != nil {
			return ErrHeld
		}
		if _, ok := expected[key]; ok {
			return ErrHeld
		}
		expected[key] = encoded
	}
	ctx, cancel := context.WithTimeout(parent, 12*time.Second)
	defer cancel()
	listed, err := j.client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(j.bucket), Prefix: aws.String(j.prefix), MaxKeys: aws.Int32(1000)})
	if err != nil {
		return ErrUnavailable
	}
	if aws.ToBool(listed.IsTruncated) || len(listed.Contents) != len(expected) {
		return ErrHeld
	}
	for _, object := range listed.Contents {
		key := aws.ToString(object.Key)
		want, ok := expected[key]
		if !ok {
			return ErrHeld
		}
		got, err := j.client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(j.bucket), Key: aws.String(key)})
		if err != nil {
			return ErrUnavailable
		}
		b, readErr := io.ReadAll(io.LimitReader(got.Body, maxEvidence+1))
		closeErr := got.Body.Close()
		if readErr != nil || closeErr != nil {
			return ErrUnavailable
		}
		if len(b) > maxEvidence {
			return ErrHeld
		}
		var sealed sealedEvidence
		if json.Unmarshal(b, &sealed) != nil || sealed.Version != 1 || sealed.KeyID != j.keyID || len(sealed.Nonce) != j.aead.NonceSize() {
			return ErrHeld
		}
		plain, err := j.aead.Open(nil, sealed.Nonce, sealed.Ciphertext, []byte(j.bucket+"/"+key+"/"+j.keyID))
		if err != nil || !bytes.Equal(plain, want) {
			return ErrHeld
		}
	}
	return nil
}

type ObjectJournal struct {
	prefix        string
	client        objectAPI
	bucket, keyID string
	aead          cipher.AEAD
}
type sealedEvidence struct {
	Version           int    `json:"version"`
	KeyID             string `json:"key_id"`
	Nonce, Ciphertext []byte
}

func NewR2Journal(c R2Config) (*ObjectJournal, error) {
	if len(c.AccountID) != 32 || !regexp.MustCompile(`^[a-f0-9]{32}$`).MatchString(c.AccountID) || c.AccessKeyID == "" || c.SecretAccessKey == "" {
		return nil, ErrUnavailable
	}
	client := s3.New(s3.Options{Region: "auto", BaseEndpoint: aws.String("https://" + c.AccountID + ".r2.cloudflarestorage.com"), Credentials: credentials.NewStaticCredentialsProvider(c.AccessKeyID, c.SecretAccessKey, ""), HTTPClient: &http.Client{Timeout: 8 * time.Second}, RetryMaxAttempts: 1, RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired, ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired})
	return newObjectJournal(client, c.Bucket, c.KeyID, c.EncryptionKey)
}

func NewFinancialR2Journal(c R2Config) (*ObjectJournal, error) {
	j, err := NewR2Journal(c)
	if err != nil {
		return nil, err
	}
	j.prefix = "finance/v1/"
	return j, nil
}

func NewLiveR2Journal(c R2Config) (*ObjectJournal, error) {
	j, err := NewR2Journal(c)
	if err != nil {
		return nil, err
	}
	j.prefix = "live/v1/"
	return j, nil
}
func newObjectJournal(client objectAPI, bucket, keyID string, key []byte) (*ObjectJournal, error) {
	if client == nil || !journalName.MatchString(bucket) || !journalName.MatchString(keyID) || len(key) != 32 {
		return nil, ErrUnavailable
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("initialize journal cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("initialize journal envelope: %w", err)
	}
	return &ObjectJournal{client: client, bucket: bucket, keyID: keyID, aead: aead, prefix: "security/v1/"}, nil
}

func (j *ObjectJournal) Record(parent context.Context, e Evidence) error {
	if j == nil {
		return ErrUnavailable
	}
	if _, err := uuid.Parse(e.OperationID); err != nil || (e.Stage != "intent" && e.Stage != "applied") || !journalName.MatchString(e.Kind) || !json.Valid(e.Body) || len(e.Body) > maxEvidence/2 {
		return ErrConflict
	}
	payload, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("encode journal evidence: %w", err)
	}
	key := j.prefix + e.OperationID + "/" + e.Stage + ".json"
	aad := []byte(j.bucket + "/" + key + "/" + j.keyID)
	nonce := make([]byte, j.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return fmt.Errorf("journal nonce: %w", err)
	}
	sealed, err := json.Marshal(sealedEvidence{Version: 1, KeyID: j.keyID, Nonce: nonce, Ciphertext: j.aead.Seal(nil, nonce, payload, aad)})
	if err != nil {
		return fmt.Errorf("encode encrypted journal: %w", err)
	}
	ctx, cancel := context.WithTimeout(parent, 8*time.Second)
	defer cancel()
	sum := sha256.Sum256(payload)
	_, putErr := j.client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(j.bucket), Key: aws.String(key), Body: bytes.NewReader(sealed), ContentType: aws.String("application/json"), IfNoneMatch: aws.String("*"), Metadata: map[string]string{"payload-sha256": hex.EncodeToString(sum[:]), "key-id": j.keyID}})
	if putErr == nil {
		return nil
	}
	// Neither a timeout nor a conflict proves absence. Read the same immutable key.
	readCtx, stop := context.WithTimeout(parent, 8*time.Second)
	defer stop()
	existing, getErr := j.client.GetObject(readCtx, &s3.GetObjectInput{Bucket: aws.String(j.bucket), Key: aws.String(key)})
	if getErr != nil {
		return ErrUnavailable
	}
	defer existing.Body.Close()
	b, err := io.ReadAll(io.LimitReader(existing.Body, maxEvidence+1))
	if err != nil {
		return ErrUnavailable
	}
	if len(b) > maxEvidence {
		return ErrConflict
	}
	var old sealedEvidence
	if json.Unmarshal(b, &old) != nil || old.Version != 1 || old.KeyID != j.keyID || len(old.Nonce) != j.aead.NonceSize() {
		return ErrConflict
	}
	plain, err := j.aead.Open(nil, old.Nonce, old.Ciphertext, aad)
	if err != nil || !bytes.Equal(plain, payload) {
		return ErrConflict
	}
	return nil
}
