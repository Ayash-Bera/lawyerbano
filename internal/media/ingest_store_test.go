package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"testing"
)

func TestSourceOriginalWriteReconcilesCompletedUpload(t *testing.T) {
	data := []byte("independently verified source")
	s, f := sourceFixtureStore(t, int64(len(data)))
	intent := UploadIntent{Version: 1, Object: f.object, DispatchID: "9851e79e-9c9e-43f3-b930-50872006bfed"}
	upload, err := s.BeginUpload(context.Background(), intent)
	if err != nil || upload.Intent != intent || f.metadata.Get("X-Amz-Meta-Ingest-Write-Id") != intent.DispatchID || f.metadata.Get("X-Amz-Meta-Ingest-Version") != "1" {
		t.Fatalf("original write identity missing: %v %v", upload, err)
	}
	hash := sha256.Sum256(data)
	part, err := s.WriteUploadPart(context.Background(), upload, 1, bytes.NewReader(data), int64(len(data)), hex.EncodeToString(hash[:]))
	if err != nil {
		t.Fatal(err)
	}
	f.lose = "complete"
	if _, err := s.CompleteUpload(context.Background(), upload, []PartReceipt{part}); !errors.Is(err, ErrProviderUncertain) {
		t.Fatal("lost completion not held", err)
	}
	partsBefore := f.calls["parts"]
	inspection, err := s.InspectWrite(context.Background(), intent)
	if err != nil || inspection.Receipt == nil || inspection.Receipt.Intent != intent || f.calls["parts"] != partsBefore || f.calls["complete"] != 1 {
		t.Fatal("original completed write cannot be reconciled independently", err)
	}
	reader, err := s.ReadUploadRange(context.Background(), *inspection.Receipt, 0, int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(reader)
	closeErr := reader.Close()
	if err != nil || closeErr != nil || !bytes.Equal(got, data) {
		t.Fatal("original range unavailable", err, closeErr)
	}
	f.metadata.Set("X-Amz-Meta-Ingest-Write-Id", "0b4c0a1a-b4e3-48ce-bc39-a8597fddbb3e")
	if _, err := s.InspectWrite(context.Background(), intent); !errors.Is(err, ErrConflict) {
		t.Fatal("another writer adopted", err)
	}
	if reader, err := s.ReadUploadRange(context.Background(), *inspection.Receipt, 0, int64(len(data))); err == nil {
		reader.Close()
		t.Fatal("another writer read as original")
	}
}

func TestSourceWriteNeverInventsIdentityFromAbsence(t *testing.T) {
	s, f := sourceFixtureStore(t, 1)
	intent := UploadIntent{Version: 1, Object: f.object, DispatchID: "9851e79e-9c9e-43f3-b930-50872006bfed"}
	inspection, err := s.InspectWrite(context.Background(), intent)
	if err != nil || inspection.Receipt != nil || inspection.Exists == nil || *inspection.Exists {
		t.Fatal("absence became write receipt", err)
	}
	bad := intent
	bad.DispatchID = ""
	if _, err := s.BeginUpload(context.Background(), bad); err == nil || f.calls["begin"] != 0 {
		t.Fatal("unbound upload dispatched", err)
	}
	f.lose = "begin"
	upload, err := s.BeginUpload(context.Background(), intent)
	if !errors.Is(err, ErrProviderUncertain) || upload.Checkpoint.UploadID != "" || f.calls["begin"] != 1 {
		t.Fatal("unknown upload fabricated ownership", upload, err)
	}
}
