package certificates

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/documentrender"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
)

type workDouble struct {
	work     RenderWork
	deadline time.Time
	events   *[]string
	stale    string
	calls    int
}

func (f *workDouble) ClaimWork(context.Context, jobs.Message) (time.Time, error) {
	return f.deadline, nil
}
func (f *workDouble) LoadRender(context.Context, jobs.Message) (RenderWork, error) {
	return f.work, nil
}
func (f *workDouble) ReserveRender(_ context.Context, m jobs.Message, w RenderWork, a Artifact) error {
	*f.events = append(*f.events, "reserve")
	if m.ID != 42 || m.ReadCount != 2 || w.TaskID != m.OperationKey {
		return ErrStale
	}
	if f.stale == "reserve" {
		return ErrStale
	}
	f.work.Reserved = &a
	return nil
}
func (f *workDouble) CompleteRender(_ context.Context, m jobs.Message, w RenderWork, a Artifact) error {
	*f.events = append(*f.events, "confirm")
	if f.stale == "confirm" {
		return ErrStale
	}
	if f.work.Reserved == nil || *f.work.Reserved != a {
		return ErrRecovery
	}
	f.calls++
	return nil
}
func (f *workDouble) EvaluateTask(context.Context, jobs.Message) error { return nil }

type rendererDouble struct {
	result   documentrender.Result
	events   *[]string
	deadline time.Time
}

func (f *rendererDouble) Render(ctx context.Context, b []byte) (documentrender.Result, error) {
	*f.events = append(*f.events, "render")
	deadline, ok := ctx.Deadline()
	if !ok || deadline.After(f.deadline) {
		return documentrender.Result{}, ErrStale
	}
	return f.result, nil
}

type objectServiceDouble struct {
	body   []byte
	events *[]string
	onGet  func()
	err    error
}

func (f *objectServiceDouble) Put(_ context.Context, _ Artifact, b []byte) error {
	*f.events = append(*f.events, "put")
	if f.err != nil {
		return f.err
	}
	f.body = bytes.Clone(b)
	return nil
}
func (f *objectServiceDouble) Get(_ context.Context, _ Artifact) ([]byte, error) {
	*f.events = append(*f.events, "get")
	if f.onGet != nil {
		f.onGet()
	}
	if f.err != nil {
		return nil, f.err
	}
	if f.body == nil {
		return nil, ErrNotFound
	}
	return bytes.Clone(f.body), nil
}
func workerFixture() (*workDouble, *rendererDouble, *objectServiceDouble, jobs.Message, *[]string) {
	events := []string{}
	body := []byte("%PDF-1.7\nTEST ONLY")
	a := testArtifact(body)
	raw, _ := json.Marshal(DocumentSnapshot{Kind: "certificate", DocumentID: a.IssueID})
	a.SnapshotSHA256 = digest(raw)
	msg := jobs.Message{ID: 42, ReadCount: 2, Kind: "certificate_render", OperationKey: "9120b388-c557-4b01-9889-fcc8b2b54814"}
	deadline := time.Now().Add(time.Minute)
	repo := &workDouble{work: RenderWork{TaskID: msg.OperationKey, Identity: a.ArtifactIdentity, Snapshot: raw}, deadline: deadline, events: &events}
	renderer := &rendererDouble{result: documentrender.Result{PDF: body, SHA256: sha256.Sum256(body), ImageID: a.ImageID, ManifestSHA256: a.ManifestSHA256}, deadline: deadline, events: &events}
	return repo, renderer, &objectServiceDouble{events: &events}, msg, &events
}
func TestWorkerOriginalIdentityAndOrderedConfirmation(t *testing.T) {
	repo, renderer, objects, msg, events := workerFixture()
	w := Worker{Repository: repo, Renderer: renderer, Objects: objects}
	if err := w.HandleWork(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	if got := joinEvents(*events); got != "render,reserve,put,confirm" {
		t.Fatal(got)
	}
	*events = nil
	if err := w.HandleWork(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	if got := joinEvents(*events); got != "get,confirm" {
		t.Fatal("replay rendered again", got)
	}
}
func TestWorkerHoldsUncertainExistingObjectWithoutRendering(t *testing.T) {
	repo, renderer, objects, msg, events := workerFixture()
	a := testArtifact(renderer.result.PDF)
	a.ArtifactIdentity = repo.work.Identity
	repo.work.Reserved = &a
	objects.err = ErrUnavailable
	err := (Worker{Repository: repo, Renderer: renderer, Objects: objects}).HandleWork(context.Background(), msg)
	if !errors.Is(err, ErrUnavailable) || joinEvents(*events) != "get" {
		t.Fatal("uncertain existence restarted effects", err, *events)
	}
}
func TestWorkerChecksRecoveredObjectBytes(t *testing.T) {
	repo, renderer, objects, msg, events := workerFixture()
	a := testArtifact(renderer.result.PDF)
	a.ArtifactIdentity = repo.work.Identity
	repo.work.Reserved = &a
	objects.body = []byte("corrupt")
	err := (Worker{Repository: repo, Renderer: renderer, Objects: objects}).HandleWork(context.Background(), msg)
	if !errors.Is(err, ErrConflict) || repo.calls != 0 || joinEvents(*events) != "get" {
		t.Fatal("corrupt recovered bytes confirmed", err, *events)
	}
}
func joinEvents(v []string) string {
	var out string
	for _, s := range v {
		if out != "" {
			out += ","
		}
		out += s
	}
	return out
}
func TestWorkerRefusesStaleAndChangedArtifact(t *testing.T) {
	for _, kind := range []string{"expired", "renewed", "reserve", "confirm", "pins", "hash", "bytes"} {
		t.Run(kind, func(t *testing.T) {
			repo, renderer, objects, msg, events := workerFixture()
			switch kind {
			case "expired":
				repo.deadline = time.Now().Add(-time.Second)
			case "renewed":
				repo.deadline = time.Now().Add(time.Hour)
			case "reserve", "confirm":
				repo.stale = kind
			case "pins":
				renderer.result.ManifestSHA256 = "wrong"
			case "hash":
				renderer.result.SHA256 = [32]byte{}
			case "bytes":
				a := testArtifact([]byte("different"))
				a.ArtifactIdentity = repo.work.Identity
				repo.work.Reserved = &a
			}
			err := (Worker{Repository: repo, Renderer: renderer, Objects: objects}).HandleWork(context.Background(), msg)
			if err == nil || repo.calls != 0 {
				t.Fatal("invalid artifact confirmed", err, *events)
			}
			if kind != "confirm" && objects.body != nil {
				t.Fatal("invalid work wrote bytes", kind, *events)
			}
		})
	}
}

type downloadDouble struct {
	access GrantAccess
	used   bool
	status string
	events *[]string
}

func (f *downloadDouble) ConsumeGrant(_ context.Context, hash [32]byte) (GrantAccess, error) {
	*f.events = append(*f.events, "consume")
	if f.used {
		return GrantAccess{}, ErrNotFound
	}
	f.used = true
	if hash != f.access.TokenHash {
		return GrantAccess{}, ErrNotFound
	}
	return f.access, nil
}
func (f *downloadDouble) CheckDownload(_ context.Context, a GrantAccess) error {
	*f.events = append(*f.events, "check")
	if f.status != "valid" || a != f.access {
		return ErrNotFound
	}
	return nil
}
func TestDownloadOneUseAndPostFetchStatus(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(map[bool]string{false: "valid", true: "revoked during fetch"}[changed], func(t *testing.T) {
			events := []string{}
			token := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
			body := []byte("%PDF-test")
			repo := &downloadDouble{access: GrantAccess{TokenHash: sha256.Sum256([]byte(token)), Artifact: testArtifact(body), StatusID: "old", Filename: "test.pdf"}, status: "valid", events: &events}
			objects := &objectServiceDouble{body: body, events: &events, onGet: func() {
				if changed {
					repo.status = "revoked"
				}
			}}
			s := DownloadService{Repository: repo, Objects: objects}
			v, err := s.Redeem(context.Background(), token)
			if changed {
				if err == nil || len(v.PDF) != 0 {
					t.Fatal("revoked bytes exposed")
				}
			} else if err != nil || !bytes.Equal(v.PDF, body) {
				t.Fatal(err)
			}
			if got := joinEvents(events); got != "consume,get,check" {
				t.Fatal(got)
			}
			if _, err = s.Redeem(context.Background(), token); !errors.Is(err, ErrNotFound) {
				t.Fatal("grant replay", err)
			}
		})
	}
}
func TestDownloadRejectsMalformedBeforeConsume(t *testing.T) {
	events := []string{}
	repo := &downloadDouble{events: &events}
	s := DownloadService{Repository: repo, Objects: &objectServiceDouble{events: &events}}
	for _, token := range []string{"", "short", base64.RawURLEncoding.EncodeToString(make([]byte, 33)), base64.StdEncoding.EncodeToString(make([]byte, 32))} {
		if _, err := s.Redeem(context.Background(), token); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
	}
	if len(events) != 0 {
		t.Fatal(events)
	}
}
