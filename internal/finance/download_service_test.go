package finance

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
)

type downloadServiceFixture struct {
	work         DownloadWork
	body         []byte
	reads, loads int
	second       error
}

func (f *downloadServiceFixture) DownloadWork(context.Context, identity.Session, string) (DownloadWork, error) {
	f.loads++
	if f.loads > 1 && f.second != nil {
		return DownloadWork{}, f.second
	}
	return f.work, nil
}
func (f *downloadServiceFixture) Get(context.Context, Artifact) ([]byte, error) {
	f.reads++
	return f.body, nil
}
func (*downloadServiceFixture) Put(context.Context, string, []byte) (Artifact, error) {
	panic("unexpected mutation")
}
func TestDownloadRechecksAuthorityAfterStorageAndVerifiesBytes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		second  error
		corrupt bool
	}{{name: "success"}, {name: "authority", second: identity.ErrForbidden}, {name: "expired", second: ErrDownloadExpired}, {name: "hash", corrupt: true}} {
		t.Run(tc.name, func(t *testing.T) {
			id, resource := uuid.NewString(), uuid.NewString()
			body := []byte("%PDF-1.7\nprivate")
			h := sha256.Sum256(body)
			f := &downloadServiceFixture{work: DownloadWork{Grant: DownloadGrant{DownloadID: id, ContentPath: "/v1/downloads/" + id, ExpiresAt: time.Now().Add(time.Minute)}, ResourceKind: "document", ResourceID: resource, Artifact: Artifact{ObjectKey: "finance/documents/" + resource + ".pdf", Size: int64(len(body)), SHA256: hex.EncodeToString(h[:])}}, body: body, second: tc.second}
			if tc.corrupt {
				f.body = []byte("changed")
			}
			out, err := NewDownloadService(f, f).Download(context.Background(), identity.Session{}, id)
			if tc.second != nil || tc.corrupt {
				want := tc.second
				if tc.corrupt {
					want = ErrArtifactConflict
				}
				if !errors.Is(err, want) || len(out.Body) != 0 || out.MIME != "" {
					t.Fatal(out, err)
				}
				return
			}
			if err != nil || string(out.Body) != string(body) || out.MIME != "application/pdf" || out.Filename != resource+".pdf" || f.loads != 2 {
				t.Fatal(out, err, f.loads)
			}
		})
	}
}
