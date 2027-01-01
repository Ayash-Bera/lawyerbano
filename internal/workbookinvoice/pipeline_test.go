package workbookinvoice

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/documentrender"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
)

type recordingDocumentRepository struct {
	work   finance.DocumentWork
	result finance.DocumentResult
}

func (r *recordingDocumentRepository) LoadDocumentWork(_ context.Context, id string) (finance.DocumentWork, error) {
	if id != r.work.ID {
		return finance.DocumentWork{}, finance.ErrValidation
	}
	w := r.work
	w.Snapshot = bytes.Clone(w.Snapshot)
	return w, nil
}

func (r *recordingDocumentRepository) RecordDocumentResult(_ context.Context, id, operation string, result finance.DocumentResult) error {
	if id != r.work.ID || operation != r.work.OperationID {
		return finance.ErrValidation
	}
	if err := finance.ValidateDocumentResult(id, result); err != nil {
		return err
	}
	r.result = result
	return nil
}

type recordingArtifacts map[string][]byte

func (s recordingArtifacts) Put(_ context.Context, key string, body []byte) (finance.Artifact, error) {
	if previous, exists := s[key]; exists && !bytes.Equal(previous, body) {
		return finance.Artifact{}, finance.ErrArtifactConflict
	}
	s[key] = bytes.Clone(body)
	sum := sha256.Sum256(body)
	return finance.Artifact{ObjectKey: key, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(body))}, nil
}

func (s recordingArtifacts) Get(_ context.Context, a finance.Artifact) ([]byte, error) {
	body, exists := s[a.ObjectKey]
	sum := sha256.Sum256(body)
	if !exists || len(body) != int(a.Size) || hex.EncodeToString(sum[:]) != a.SHA256 {
		return nil, finance.ErrArtifactConflict
	}
	return bytes.Clone(body), nil
}

func TestLocalPinnedPDFPipeline(t *testing.T) {
	c := documentrender.Config{
		RuntimePath: os.Getenv("DOCUMENTRENDER_TEST_RUNTIME"), SocketPath: os.Getenv("DOCUMENTRENDER_TEST_SOCKET"),
		ImageID: os.Getenv("DOCUMENTRENDER_TEST_IMAGE"), ManifestSHA256: os.Getenv("DOCUMENTRENDER_TEST_MANIFEST"), SessionID: os.Getenv("AO_SESSION_ID"),
	}
	if c.RuntimePath == "" || c.SocketPath == "" || c.ImageID == "" || c.ManifestSHA256 == "" {
		t.Skip("pinned local PDF integration requires explicit renderer runtime, socket, image and manifest")
	}
	if c.SessionID == "" {
		t.Fatal("owned renderer integration requires AO_SESSION_ID")
	}
	runner, err := documentrender.New(c)
	if err != nil {
		t.Fatal(err)
	}
	textTool, err := exec.LookPath("pdftotext")
	if err != nil {
		t.Fatal("PDF text verification requires pdftotext")
	}
	s, p, id := fixture()
	s.Content.Buyer.Name = "TEST <script>alert(1)</script>"
	original, err := Build(s, p, id)
	if err != nil {
		t.Fatal(err)
	}
	originalBytes, _ := json.Marshal(original)
	id.DocumentID, id.Number, id.IssuedAt = "c35c8c7a-d602-477c-a2f4-15551a068c28", "TEST-CREDIT-0001", id.IssuedAt.Add(24*time.Hour)
	credit, err := BuildCreditNote(original, id, "TEST confirmed full-refund fixture")
	if err != nil {
		t.Fatal(err)
	}
	objects := recordingArtifacts{}
	for _, snapshot := range []finance.DocumentSnapshot{original, credit} {
		t.Run(snapshot.Kind, func(t *testing.T) {
			raw, err := json.Marshal(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			repo := &recordingDocumentRepository{work: finance.DocumentWork{
				ID: snapshot.DocumentID, OrderID: s.OrderID, OperationID: "e5372ce0-69e0-4750-9cc0-a76041980dbb",
				ImageID: c.ImageID, ManifestSHA256: c.ManifestSHA256, Snapshot: raw,
			}}
			service := finance.NewDocumentService(repo, runner, objects, c.ImageID, c.ManifestSHA256)
			var first []byte
			for range 2 {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				err := service.Process(ctx, snapshot.DocumentID)
				cancel()
				if err != nil || repo.result.Artifact == nil || repo.result.ErrorCode != "" {
					t.Fatalf("existing PDF pipeline: %v, result=%+v", err, repo.result)
				}
				a := repo.result.Artifact
				if a.ObjectKey != "finance/documents/"+snapshot.DocumentID+".pdf" || a.Size > 10<<20 || a.ImageID != c.ImageID || a.ManifestSHA256 != c.ManifestSHA256 {
					t.Fatal("PDF artifact broke existing storage contract")
				}
				body, err := objects.Get(context.Background(), finance.Artifact{ObjectKey: a.ObjectKey, SHA256: a.SHA256, Size: a.Size})
				if err != nil || !bytes.HasPrefix(body, []byte("%PDF-")) || !bytes.Contains(body, []byte("%%EOF")) || first != nil && !bytes.Equal(first, body) {
					t.Fatal("retry changed the pinned PDF or failed readback")
				}
				first = body
			}
			path := filepath.Join(t.TempDir(), snapshot.Kind+".pdf")
			if err := os.WriteFile(path, first, 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			text, err := exec.CommandContext(ctx, textTool, "-layout", path, "-").Output()
			if err != nil {
				t.Fatalf("extract actual rendered PDF: %v", err)
			}
			for _, want := range []string{snapshot.Number, "399.00", "299.00", "100.00", "TEST / NONPRODUCTION", "<script>alert(1)</script>"} {
				if !strings.Contains(string(text), want) {
					t.Errorf("PDF lost required literal %q", want)
				}
			}
			if snapshot.Kind == "credit_note" && !strings.Contains(string(text), original.DocumentID) {
				t.Fatal("credit note lost original invoice link")
			}
			if !bytes.Equal(raw, repo.work.Snapshot) {
				t.Fatal("renderer changed persisted snapshot")
			}
		})
	}
	if len(objects) != 2 {
		t.Fatal("retry created duplicate billing artifacts")
	}
	after, _ := json.Marshal(original)
	if !bytes.Equal(originalBytes, after) {
		t.Fatal("correction rewrote original invoice")
	}
	t.Run("render-failure-is-a-document-result", func(t *testing.T) {
		s.Content.Buyer.Name = "TEST \U0010ffff"
		bad, err := Build(s, p, id)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(bad)
		repo := &recordingDocumentRepository{work: finance.DocumentWork{ID: bad.DocumentID, OrderID: s.OrderID, OperationID: "e5372ce0-69e0-4750-9cc0-a76041980dbb", ImageID: c.ImageID, ManifestSHA256: c.ManifestSHA256, Snapshot: raw}}
		failedObjects := recordingArtifacts{}
		err = finance.NewDocumentService(repo, runner, failedObjects, c.ImageID, c.ManifestSHA256).Process(context.Background(), bad.DocumentID)
		if err != nil || repo.result.ErrorCode != "E_GLYPH" || repo.result.Artifact != nil || len(failedObjects) != 0 || !bytes.Equal(raw, repo.work.Snapshot) {
			t.Fatalf("render outage was not isolated to document status: %v, %+v", err, repo.result)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	left, err := exec.CommandContext(ctx, c.RuntimePath, "--host=unix://"+c.SocketPath, "--config="+t.TempDir(), "ps", "-a", "-q", "--filter=label=ao.session="+c.SessionID).Output()
	if err != nil || len(bytes.TrimSpace(left)) != 0 {
		t.Fatal("renderer left owned containers or cleanup could not be verified")
	}
}
