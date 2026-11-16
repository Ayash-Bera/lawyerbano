package finance

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/documentrender"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
)

type documentServiceFixture struct {
	work                                                 DocumentWork
	result                                               DocumentResult
	loads, records, puts                                 int
	renderErr, storageErr, errorAfterRender, errorRecord error
	wrongArtifact, wrongRender                           bool
	cancelRender                                         context.CancelFunc
}

func (f *documentServiceFixture) LoadDocumentWork(context.Context, string) (DocumentWork, error) {
	f.loads++
	if f.loads > 1 && f.errorAfterRender != nil {
		return DocumentWork{}, f.errorAfterRender
	}
	return f.work, nil
}
func (f *documentServiceFixture) RecordDocumentResult(_ context.Context, id, op string, r DocumentResult) error {
	if id != f.work.ID || op != f.work.OperationID {
		panic("changed identity")
	}
	f.records++
	f.result = r
	return f.errorRecord
}
func (f *documentServiceFixture) Render(context.Context, []byte) (documentrender.Result, error) {
	if f.cancelRender != nil {
		f.cancelRender()
	}
	b := []byte("%PDF-1.7\nimmutable")
	v := documentrender.Result{PDF: b, SHA256: sha256.Sum256(b), ImageID: f.work.ImageID, ManifestSHA256: f.work.ManifestSHA256}
	if f.wrongRender {
		v.ImageID = "wrong"
	}
	return v, f.renderErr
}
func (f *documentServiceFixture) Put(_ context.Context, key string, b []byte) (Artifact, error) {
	f.puts++
	sum := sha256.Sum256(b)
	a := Artifact{ObjectKey: key, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(b))}
	if f.wrongArtifact {
		a.SHA256 = "wrong"
	}
	return a, f.storageErr
}
func (f *documentServiceFixture) Get(context.Context, Artifact) ([]byte, error) { panic("unused") }
func TestDocumentJobPreservesIdentityAndRefusesInvalidOutput(t *testing.T) {
	for _, tc := range []struct {
		name, code                              string
		renderErr, storageErr, errorAfterRender error
		wrongArtifact, wrongRender              bool
		puts                                    int
	}{
		{name: "success", puts: 1},
		{name: "fidelity", code: "E_TEXT_FIDELITY", renderErr: &documentrender.Error{Code: "E_TEXT_FIDELITY", Cause: documentrender.ErrRender}},
		{name: "cleanup", code: "E_CLEANUP_UNCONFIRMED", renderErr: &documentrender.Error{Code: "E_CLEANUP_UNCONFIRMED", Cause: documentrender.ErrUnavailable}},
		{name: "storage", code: "E_STORAGE", storageErr: ErrArtifactUnavailable, puts: 1},
		{name: "old bytes", code: "E_ARTIFACT_CONFLICT", storageErr: ErrArtifactConflict, puts: 1},
		{name: "wrong storage result", code: "E_ARTIFACT_CONFLICT", wrongArtifact: true, puts: 1},
		{name: "wrong image", code: "E_ENVIRONMENT", wrongRender: true},
		{name: "authority after render", errorAfterRender: identity.ErrForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := uuid.NewString()
			f := &documentServiceFixture{work: DocumentWork{ID: id, OperationID: uuid.NewString(), ImageID: "sha256:pin", ManifestSHA256: "manifest", Snapshot: []byte(`{"document_id":"` + id + `"}`)}, renderErr: tc.renderErr, storageErr: tc.storageErr, errorAfterRender: tc.errorAfterRender, wrongArtifact: tc.wrongArtifact, wrongRender: tc.wrongRender}
			err := NewDocumentService(f, f, f, f.work.ImageID, f.work.ManifestSHA256).Process(context.Background(), id)
			if tc.errorAfterRender != nil {
				if !errors.Is(err, tc.errorAfterRender) || f.records != 0 || f.puts != 0 {
					t.Fatal(err, f)
				}
				return
			}
			if err != nil || f.records != 1 || f.puts != tc.puts || f.result.ErrorCode != tc.code {
				t.Fatal(err, f)
			}
			if tc.code != "" && f.result.Artifact != nil {
				t.Fatal("failed output exposed")
			}
			if tc.code == "" && (f.result.Artifact == nil || f.result.Artifact.ObjectKey != "finance/documents/"+id+".pdf") {
				t.Fatal(f.result)
			}
		})
	}
}

func TestDocumentCleanupUncertaintySurvivesParentCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	id := uuid.NewString()
	f := &documentServiceFixture{work: DocumentWork{ID: id, OperationID: uuid.NewString(), ImageID: "sha256:pin", ManifestSHA256: "manifest", Snapshot: []byte(`{"document_id":"` + id + `"}`)}, cancelRender: cancel, renderErr: &documentrender.Error{Code: "E_CLEANUP_UNCONFIRMED", Cause: documentrender.ErrUnavailable}}
	err := NewDocumentService(f, f, f, f.work.ImageID, f.work.ManifestSHA256).Process(ctx, id)
	var safe *documentrender.Error
	if !errors.Is(err, context.Canceled) || !errors.As(err, &safe) || safe.Code != "E_CLEANUP_UNCONFIRMED" || f.records != 0 || f.puts != 0 {
		t.Fatal(err, f)
	}
}

func TestDocumentCleanupUncertaintySurvivesReceiptFailure(t *testing.T) {
	id := uuid.NewString()
	f := &documentServiceFixture{work: DocumentWork{ID: id, OperationID: uuid.NewString(), ImageID: "sha256:pin", ManifestSHA256: "manifest", Snapshot: []byte(`{"document_id":"` + id + `"}`)}, errorRecord: identity.ErrForbidden, renderErr: &documentrender.Error{Code: "E_CLEANUP_UNCONFIRMED", Cause: documentrender.ErrUnavailable}}
	err := NewDocumentService(f, f, f, f.work.ImageID, f.work.ManifestSHA256).Process(context.Background(), id)
	var safe *documentrender.Error
	if !errors.Is(err, identity.ErrForbidden) || !errors.As(err, &safe) || safe.Code != "E_CLEANUP_UNCONFIRMED" || f.records != 1 || f.puts != 0 || f.result.ErrorCode != safe.Code {
		t.Fatal(err, f)
	}
}
