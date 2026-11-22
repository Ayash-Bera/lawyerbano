package recovery

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"testing"
)

func snapshotFixture(t *testing.T) (*SnapshotCodec, *recoveryObjects, Manifest) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s := &recoveryObjects{data: map[string][]byte{}}
	b := Binding{Environment: "local-drill", Lineage: "b5070798-45ef-49ca-bac9-2247710ac749"}
	c, err := NewSnapshotCodec(s, s, b, "encryption-v1", bytes.Repeat([]byte{17}, 32), "operator-key", pub, key)
	if err != nil {
		t.Fatal(err)
	}
	m := Manifest{Version: 1, Binding: b, CheckpointID: "3904b686-34fd-473b-8dfa-c7d10f858782", OperationID: "5710f7f1-96dd-4cab-ad61-c41583c75a16", SourceCommit: "a095d101df16f9b3dbb556e756e9f7518bae9d25", SourceTree: "fecc14b2b8eb77c36bf5c3dfdac23ded4dda2401", SchemaDigest: DigestBytes([]byte("schema")), SourceEpoch: 1, Control: Head{1, DigestBytes([]byte("control"))}, SQLCut: "10:20:", EncryptionKeyID: "encryption-v1", SigningKeyID: "operator-key", Coverage: []Coverage{{Domain: Security, Version: 1, State: Covered, Digest: DigestBytes([]byte("security"))}, {Domain: Finance, Version: 1, State: Covered, Digest: DigestBytes([]byte("finance"))}, {Domain: Live, Version: 1, State: Covered, Digest: DigestBytes([]byte("live"))}}, ClosedScopes: []string{"provider_loss_interval", "privacy", "consent"}, Retention: RetentionBinding{Revision: 1, Digest: DigestBytes([]byte("retention"))}}
	return c, s, m
}
func TestRecoverySnapshotManifestLastAndSameKeyRetry(t *testing.T) {
	c, s, m := snapshotFixture(t)
	ctx := context.Background()
	payload := []byte(`{"table":"accounts","rows":[]}`)
	s.loseCreate = true
	d, err := c.WriteChunk(ctx, m, 0, payload)
	if err != nil {
		t.Fatal(err)
	}
	again, err := c.WriteChunk(ctx, m, 0, payload)
	if err != nil || again != d {
		t.Fatalf("chunk retry changed: %+v %v", again, err)
	}
	if _, err = c.WriteChunk(ctx, m, 0, []byte("other")); !errors.Is(err, ErrConflict) {
		t.Fatal("replaced original chunk", err)
	}
	m.Chunks = []ChunkDescriptor{d}
	ref, err := c.Publish(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.ReadManifest(ctx, ref)
	if err != nil || got.CheckpointID != m.CheckpointID {
		t.Fatal(err)
	}
	plain, err := c.ReadChunk(ctx, m, d)
	if err != nil || !bytes.Equal(plain, payload) {
		t.Fatal("chunk readback", err)
	}
	s.data[d.Key][len(s.data[d.Key])-1] ^= 1
	if _, err = c.ReadManifest(ctx, ref); err == nil {
		t.Fatal("tampered chunk passed manifest verification")
	}
}
func TestRecoverySnapshotMissingChunkCannotPublish(t *testing.T) {
	c, s, m := snapshotFixture(t)
	ctx := context.Background()
	d, err := c.WriteChunk(ctx, m, 0, []byte("cut"))
	if err != nil {
		t.Fatal(err)
	}
	m.Chunks = []ChunkDescriptor{d}
	delete(s.data, d.Key)
	if _, err = c.Publish(ctx, m); err == nil {
		t.Fatal("missing chunk published")
	}
	if _, ok := s.data[manifestKey(m.CheckpointID)]; ok {
		t.Fatal("manifest published before verification")
	}
}
func TestRecoverySnapshotBindingsAndBounds(t *testing.T) {
	c, _, m := snapshotFixture(t)
	ctx := context.Background()
	if _, err := c.WriteChunk(ctx, m, 0, make([]byte, MaxChunkBytes+1)); err == nil {
		t.Fatal("oversize chunk")
	}
	d, err := c.WriteChunk(ctx, m, 0, []byte("cut"))
	if err != nil {
		t.Fatal(err)
	}
	m.Chunks = []ChunkDescriptor{d}
	ref, err := c.Publish(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []string{"environment", "key", "index", "hash", "length"} {
		t.Run(change, func(t *testing.T) {
			bad := m
			desc := d
			switch change {
			case "environment":
				bad.Binding.Environment = "foreign"
			case "key":
				bad.EncryptionKeyID = "other-key"
			case "index":
				desc.Index++
			case "hash":
				desc.PlainDigest = DigestBytes([]byte("bad"))
			case "length":
				desc.StoredBytes++
			}
			if _, err := c.ReadChunk(ctx, bad, desc); err == nil {
				t.Fatal("accepted", change)
			}
		})
	}
	ref.Digest = DigestBytes([]byte("untrusted"))
	if _, err = c.ReadManifest(ctx, ref); err == nil {
		t.Fatal("untrusted manifest adopted")
	}
}
func TestRecoverySnapshotCoverageUnknownAndDuplicateMembership(t *testing.T) {
	c, _, m := snapshotFixture(t)
	ctx := context.Background()
	d, err := c.WriteChunk(ctx, m, 0, []byte("cut"))
	if err != nil {
		t.Fatal(err)
	}
	m.Chunks = []ChunkDescriptor{d}
	m.Coverage[2].State = "invented"
	if _, err = c.Publish(ctx, m); err == nil {
		t.Fatal("unknown coverage state accepted")
	}
	m.Coverage[2].State = Covered
	member := Membership{Domain: Security, OperationID: "59ac9a15-0c98-437c-8bd1-31a104341db2", Kind: "profile", SourceEpoch: 1, Sequence: 1, IntentDigest: DigestBytes([]byte("intent")), AppliedDigest: DigestBytes([]byte("applied"))}
	m.Members = []Membership{member, member}
	if _, err = c.Publish(ctx, m); err == nil {
		t.Fatal("duplicate membership accepted")
	}
}
