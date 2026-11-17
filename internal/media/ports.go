package media

import (
	"context"
	"io"
	"log/slog"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
)

type SourceProvider interface {
	ListOwnerRecordings(context.Context, string, live.RecordingWindow, string) (live.RecordingPage, error)
	ReadOccurrence(context.Context, string) (live.RecordingPage, error)
	OpenFile(context.Context, live.RecordingFile, int64) (live.RecordingReader, error)
}

type SourceStore interface {
	Begin(context.Context, ObjectSpec) (UploadCheckpoint, error)
	WritePart(context.Context, UploadCheckpoint, int, io.Reader, int64, string) (PartReceipt, error)
	Parts(context.Context, UploadCheckpoint, string) (PartPage, error)
	Complete(context.Context, UploadCheckpoint, []PartReceipt) (ObjectReceipt, error)
	Inspect(context.Context, ObjectSpec) (ObjectInspection, error)
	ReadRange(context.Context, ObjectReceipt, int64, int64) (io.ReadCloser, error)
}

// One operation-scoped grant supports HEAD and ranged GET, unlike a method-bound S3 presign.
type SourceAccessIssuer interface {
	Issue(context.Context, SourceAccessRequest) (PrivateSourceURL, error)
}

type StreamProvider interface {
	CreatePrivate(context.Context, StreamCreate) (StreamAsset, error)
	ReadAsset(context.Context, string) (StreamAsset, error)
	FindCopies(context.Context, StreamLookup) (StreamPage, error)
}

type StreamVerifier interface {
	Verify([]byte, string, time.Time) (VerifiedStreamEvent, error)
}

// Inputs contain bindings only; implementations resolve private bytes through fixed dependencies.
type MediaVerifier interface {
	Verify(context.Context, ProbeInput) (MediaEvidence, error)
}

type SignedPlayback struct {
	UID       string
	Value     string `json:"-"`
	ExpiresAt time.Time
}

func (SignedPlayback) String() string         { return "private playback token" }
func (v SignedPlayback) GoString() string     { return v.String() }
func (v SignedPlayback) LogValue() slog.Value { return slog.StringValue(v.String()) }

type PlaybackSigner interface {
	Sign(context.Context, string, time.Time) (SignedPlayback, error)
}

type Repository interface {
	List(context.Context, identity.Session, Filter) (Page, error)
	Get(context.Context, identity.Session, string) (Recording, error)
	StaffList(context.Context, identity.Session, Filter) (StaffPage, error)
	StaffGet(context.Context, identity.Session, string) (StaffRecording, error)
	Change(context.Context, identity.Session, string, string, ChangeRequest) (live.Operation, error)
	Operation(context.Context, identity.Session, string) (live.Operation, error)
	AuthorizePlayback(context.Context, identity.Session, string, PlaybackRequest) (PlaybackWork, error)
	ConfirmPlayback(context.Context, identity.Session, PlaybackWork) (PlaybackWork, error)
}

type WorkRepository interface {
	LoadWork(context.Context, string) (Work, error)
	ClaimDispatch(context.Context, Work) (Dispatch, error)
	RecordResult(context.Context, Work, Result) error
	RecordCheckpoint(context.Context, Work, TransferCheckpoint) error
	RecordReadback(context.Context, Work, ReadbackCheckpoint) error
}

type DeletionProvider interface {
	Remove(context.Context, DeletionTarget) error
	InspectRemoval(context.Context, DeletionTarget) (DeletionObservation, error)
}
