package recovery

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
)

type CoverageState string

const (
	Covered CoverageState = "covered"
	Closed  CoverageState = "closed"
)

type Coverage struct {
	Domain   Domain        `json:"domain"`
	Version  int           `json:"version"`
	State    CoverageState `json:"state"`
	Revision int64         `json:"revision"`
	Digest   string        `json:"digest"`
}
type RetentionBinding struct {
	Revision int64  `json:"revision"`
	Digest   string `json:"digest"`
}
type Membership struct {
	Domain        Domain `json:"domain"`
	OperationID   string `json:"operation_id"`
	Kind          string `json:"kind"`
	SourceEpoch   int64  `json:"source_epoch"`
	Sequence      int64  `json:"sequence"`
	Legacy        bool   `json:"legacy"`
	IntentDigest  string `json:"intent_digest"`
	AppliedDigest string `json:"applied_digest"`
}
type ChunkDescriptor struct {
	Index        int    `json:"index"`
	Key          string `json:"key"`
	PlainBytes   int    `json:"plain_bytes"`
	StoredBytes  int    `json:"stored_bytes"`
	PlainDigest  string `json:"plain_digest"`
	StoredDigest string `json:"stored_digest"`
}
type Manifest struct {
	Version         int               `json:"version"`
	Binding         Binding           `json:"binding"`
	CheckpointID    string            `json:"checkpoint_id"`
	OperationID     string            `json:"operation_id"`
	SourceCommit    string            `json:"source_commit"`
	SourceTree      string            `json:"source_tree"`
	SchemaDigest    string            `json:"schema_digest"`
	SourceEpoch     int64             `json:"source_epoch"`
	Control         Head              `json:"control"`
	Previous        CheckpointRef     `json:"previous"`
	SQLCut          string            `json:"sql_cut"`
	EncryptionKeyID string            `json:"encryption_key_id"`
	SigningKeyID    string            `json:"signing_key_id"`
	Coverage        []Coverage        `json:"coverage"`
	ClosedScopes    []string          `json:"closed_scopes"`
	Retention       RetentionBinding  `json:"retention"`
	Members         []Membership      `json:"members"`
	Chunks          []ChunkDescriptor `json:"chunks"`
}
type CheckpointRef struct {
	ID     string `json:"id"`
	Digest string `json:"digest"`
}

func (r CheckpointRef) valid(optional bool) bool {
	if r.ID == "" && r.Digest == "" {
		return optional
	}
	return validID(r.ID) && validDigest(r.Digest)
}
func (m Manifest) validate() error {
	if (m.Version != 1 && m.Version != 2) || m.Binding.Validate() != nil || !validID(m.CheckpointID) || !validID(m.OperationID) || len(m.SourceCommit) != 40 || len(m.SourceTree) != 40 || !validDigest(m.SchemaDigest) || m.SourceEpoch < 1 || m.Control.Generation < 1 || !validDigest(m.Control.Digest) || !m.Previous.valid(true) || len(m.SQLCut) == 0 || len(m.SQLCut) > 256 || !journalName.MatchString(m.EncryptionKeyID) || !journalName.MatchString(m.SigningKeyID) || m.Retention.Revision < 1 || !validDigest(m.Retention.Digest) {
		return ErrHeld
	}
	domains := []Domain{Security, Finance, Live}
	if m.Version == 2 {
		domains = append(domains, Certificate)
	}
	if len(m.Coverage) != len(domains) || len(m.ClosedScopes) > MaxCoverage || len(m.Members) > len(domains)*MaxActiveOperations || len(m.Chunks) == 0 || len(m.Chunks) > MaxChunks {
		return ErrHeld
	}
	for i, d := range domains {
		c := m.Coverage[i]
		if c.Domain != d || c.Version != 1 || (c.State != Covered && c.State != Closed) || c.Revision < 0 || !validDigest(c.Digest) {
			return ErrHeld
		}
	}
	seenScope := map[string]bool{}
	for _, s := range m.ClosedScopes {
		if !journalName.MatchString(s) || seenScope[s] {
			return ErrHeld
		}
		seenScope[s] = true
	}
	members := map[string]bool{}
	seq := map[Domain]int64{}
	counts := map[Domain]int{}
	for _, r := range m.Members {
		key := string(r.Domain) + "/" + r.OperationID
		if !r.Domain.Valid() || (m.Version == 1 && r.Domain == Certificate) || !validID(r.OperationID) || !journalName.MatchString(r.Kind) || r.SourceEpoch != m.SourceEpoch || (r.Legacy && (r.Sequence != 0 || seq[r.Domain] > 0)) || (!r.Legacy && (r.Sequence < 1 || r.Sequence <= seq[r.Domain])) || !validDigest(r.IntentDigest) || !validDigest(r.AppliedDigest) || members[key] {
			return ErrHeld
		}
		members[key] = true
		if !r.Legacy {
			seq[r.Domain] = r.Sequence
		}
		counts[r.Domain]++
		if counts[r.Domain] > MaxActiveOperations {
			return ErrHeld
		}
	}
	plain, stored := 0, 0
	for i, d := range m.Chunks {
		if d.Index != i || d.Key != chunkKey(m.CheckpointID, i) || d.PlainBytes < 1 || d.PlainBytes > MaxChunkBytes || d.StoredBytes < 1 || d.StoredBytes > maxSealedChunkBytes || !validDigest(d.PlainDigest) || !validDigest(d.StoredDigest) {
			return ErrHeld
		}
		plain += d.PlainBytes
		stored += d.StoredBytes
	}
	if plain > MaxSnapshotBytes || stored > MaxStoredSnapshotBytes {
		return ErrHeld
	}
	return nil
}

const maxSealedChunkBytes = (MaxChunkBytes * 4 / 3) + 4096

func chunkKey(id string, index int) string {
	return fmt.Sprintf("snapshots/%s/chunks/%04d.json", id, index)
}
func manifestKey(id string) string { return "snapshots/" + id + "/manifest.json" }

type chunkBinding struct {
	Version      int     `json:"version"`
	Binding      Binding `json:"binding"`
	CheckpointID string  `json:"checkpoint_id"`
	OperationID  string  `json:"operation_id"`
	Index        int     `json:"index"`
	KeyID        string  `json:"key_id"`
	PlainDigest  string  `json:"plain_digest"`
}
type sealedChunk struct {
	Binding    chunkBinding `json:"binding"`
	Nonce      []byte       `json:"nonce"`
	Ciphertext []byte       `json:"ciphertext"`
}
type signedManifest struct {
	Manifest  Manifest `json:"manifest"`
	Signature []byte   `json:"signature"`
}
type SnapshotCodec struct {
	reader                        ObjectReader
	writer                        ImmutableWriter
	binding                       Binding
	encryptionKeyID, signingKeyID string
	cipher                        cipher.AEAD
	public                        ed25519.PublicKey
	private                       ed25519.PrivateKey
}

func NewSnapshotCodec(r ObjectReader, w ImmutableWriter, b Binding, encryptionKeyID string, encryption []byte, signingKeyID string, pub ed25519.PublicKey, priv ed25519.PrivateKey) (*SnapshotCodec, error) {
	if r == nil || b.Validate() != nil || !journalName.MatchString(encryptionKeyID) || !journalName.MatchString(signingKeyID) || len(encryption) != 32 || len(pub) != ed25519.PublicKeySize || (len(priv) != 0 && (len(priv) != ed25519.PrivateKeySize || !bytes.Equal(priv.Public().(ed25519.PublicKey), pub))) {
		return nil, ErrHeld
	}
	block, err := aes.NewCipher(encryption)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &SnapshotCodec{r, w, b, encryptionKeyID, signingKeyID, aead, bytes.Clone(pub), bytes.Clone(priv)}, nil
}
func (c *SnapshotCodec) bindingFor(m Manifest, index int, digest string) (chunkBinding, error) {
	if c == nil || m.Binding != c.binding || m.EncryptionKeyID != c.encryptionKeyID || m.SigningKeyID != c.signingKeyID || !validID(m.CheckpointID) || !validID(m.OperationID) || index < 0 || index >= MaxChunks || !validDigest(digest) {
		return chunkBinding{}, ErrHeld
	}
	return chunkBinding{1, m.Binding, m.CheckpointID, m.OperationID, index, m.EncryptionKeyID, digest}, nil
}
func (c *SnapshotCodec) open(m Manifest, index int, b []byte) ([]byte, error) {
	var sealed sealedChunk
	if DecodeCanonical(b, &sealed, maxSealedChunkBytes) != nil {
		return nil, ErrHeld
	}
	want, err := c.bindingFor(m, index, sealed.Binding.PlainDigest)
	if err != nil || want != sealed.Binding || len(sealed.Nonce) != c.cipher.NonceSize() {
		return nil, ErrHeld
	}
	aad, err := Canonical(want, MaxControlBytes)
	if err != nil {
		return nil, err
	}
	p, err := c.cipher.Open(nil, sealed.Nonce, sealed.Ciphertext, aad)
	if err != nil || len(p) == 0 || len(p) > MaxChunkBytes || DigestBytes(p) != sealed.Binding.PlainDigest {
		return nil, ErrHeld
	}
	return p, nil
}
func (c *SnapshotCodec) WriteChunk(parent context.Context, m Manifest, index int, plain []byte) (ChunkDescriptor, error) {
	var d ChunkDescriptor
	if c == nil || c.writer == nil || len(plain) == 0 || len(plain) > MaxChunkBytes {
		return d, ErrHeld
	}
	binding, err := c.bindingFor(m, index, DigestBytes(plain))
	if err != nil {
		return d, err
	}
	key := chunkKey(m.CheckpointID, index)
	ctx, cancel := context.WithTimeout(parent, ObjectBudget)
	defer cancel()
	existing, _, err := c.reader.Get(ctx, key, maxSealedChunkBytes)
	if err != nil {
		if !errors.Is(err, ErrObjectMissing) {
			return d, err
		}
		nonce := make([]byte, c.cipher.NonceSize())
		if _, err = rand.Read(nonce); err != nil {
			return d, err
		}
		aad, err := Canonical(binding, MaxControlBytes)
		if err != nil {
			return d, err
		}
		sealed, err := Canonical(sealedChunk{binding, nonce, c.cipher.Seal(nil, nonce, plain, aad)}, maxSealedChunkBytes)
		if err != nil {
			return d, err
		}
		writeErr := c.writer.Create(ctx, key, sealed)
		readCtx, stop := context.WithTimeout(parent, ObjectBudget)
		defer stop()
		existing, _, err = c.reader.Get(readCtx, key, maxSealedChunkBytes)
		if err != nil {
			return d, errors.Join(ErrUnavailable, err, writeErr)
		}
	}
	got, err := c.open(m, index, existing)
	if err != nil || !bytes.Equal(plain, got) {
		return d, ErrConflict
	}
	return ChunkDescriptor{index, key, len(plain), len(existing), DigestBytes(plain), DigestBytes(existing)}, nil
}
func (c *SnapshotCodec) ReadChunk(parent context.Context, m Manifest, d ChunkDescriptor) ([]byte, error) {
	if c == nil || d.Index < 0 || d.Index >= MaxChunks || d.Key != chunkKey(m.CheckpointID, d.Index) || d.PlainBytes < 1 || d.PlainBytes > MaxChunkBytes || d.StoredBytes < 1 || d.StoredBytes > maxSealedChunkBytes {
		return nil, ErrHeld
	}
	ctx, cancel := context.WithTimeout(parent, ObjectBudget)
	defer cancel()
	b, _, err := c.reader.Get(ctx, d.Key, maxSealedChunkBytes)
	if err != nil || len(b) != d.StoredBytes || DigestBytes(b) != d.StoredDigest {
		return nil, errors.Join(ErrHeld, err)
	}
	p, err := c.open(m, d.Index, b)
	if err != nil || len(p) != d.PlainBytes || DigestBytes(p) != d.PlainDigest {
		return nil, errors.Join(ErrHeld, err)
	}
	return p, nil
}
func (c *SnapshotCodec) verifyChunks(ctx context.Context, m Manifest) error {
	if m.validate() != nil {
		return ErrHeld
	}
	for _, d := range m.Chunks {
		if _, err := c.ReadChunk(ctx, m, d); err != nil {
			return err
		}
	}
	return nil
}
func (c *SnapshotCodec) Publish(ctx context.Context, m Manifest) (CheckpointRef, error) {
	if c == nil || len(c.private) != ed25519.PrivateKeySize || c.writer == nil {
		return CheckpointRef{}, ErrHeld
	}
	if err := c.verifyChunks(ctx, m); err != nil {
		return CheckpointRef{}, err
	}
	p, err := Canonical(m, MaxManifestBytes)
	if err != nil {
		return CheckpointRef{}, err
	}
	b, err := Canonical(signedManifest{m, ed25519.Sign(c.private, append([]byte("recovery-manifest/v1\x00"), p...))}, MaxManifestBytes)
	if err != nil {
		return CheckpointRef{}, err
	}
	if err = createVerified(ctx, c.reader, c.writer, manifestKey(m.CheckpointID), b, MaxManifestBytes); err != nil {
		return CheckpointRef{}, err
	}
	return CheckpointRef{m.CheckpointID, DigestBytes(b)}, nil
}
func (c *SnapshotCodec) ReadManifest(parent context.Context, ref CheckpointRef) (Manifest, error) {
	var out signedManifest
	if c == nil || !ref.valid(false) {
		return out.Manifest, ErrHeld
	}
	ctx, cancel := context.WithTimeout(parent, ObjectBudget)
	defer cancel()
	b, _, err := c.reader.Get(ctx, manifestKey(ref.ID), MaxManifestBytes)
	if err != nil || DigestBytes(b) != ref.Digest || DecodeCanonical(b, &out, MaxManifestBytes) != nil {
		return out.Manifest, errors.Join(ErrHeld, err)
	}
	m := out.Manifest
	p, err := Canonical(m, MaxManifestBytes)
	if err != nil || m.CheckpointID != ref.ID || m.Binding != c.binding || m.SigningKeyID != c.signingKeyID || m.EncryptionKeyID != c.encryptionKeyID || !ed25519.Verify(c.public, append([]byte("recovery-manifest/v1\x00"), p...), out.Signature) {
		return Manifest{}, ErrHeld
	}
	if err = c.verifyChunks(parent, m); err != nil {
		return Manifest{}, err
	}
	return m, nil
}
