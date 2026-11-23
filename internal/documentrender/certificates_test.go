//go:build linux && amd64

package documentrender

import (
	"bytes"
	"context"
	"crypto/sha256"
	"os"
	"path/filepath"
	"testing"
)

func TestLocalCertificateRenderer(t *testing.T) {
	c := localDocker(t)
	c.ImageID = os.Getenv("DOCUMENTRENDER_TEST_IMAGE")
	c.ManifestSHA256 = os.Getenv("DOCUMENTRENDER_TEST_MANIFEST")
	fixtures := os.Getenv("DOCUMENTRENDER_TEST_FIXTURES")
	if c.ImageID == "" || c.ManifestSHA256 == "" || fixtures == "" {
		t.Skip("explicit local certificate renderer pins required")
	}
	r, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	input, err := os.ReadFile(filepath.Join(fixtures, "certificate.json"))
	if err != nil {
		t.Fatal(err)
	}
	before := bytes.Clone(input)
	first, err := r.Render(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	second, err := r.Render(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(input, before) || !bytes.Equal(first.PDF, second.PDF) || first.SHA256 != sha256.Sum256(first.PDF) || first.ImageID != c.ImageID || first.ManifestSHA256 != c.ManifestSHA256 {
		t.Fatal("certificate identity changed")
	}
	assertNoOwnedContainers(t, c)
}
