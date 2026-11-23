package media

import (
	"context"
	"io"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
)

type SourceInventoryEvidence struct {
	Inventory live.OccurrenceInventory
	Selection SourceSelectionRevision
}

type SourceSelectionRevision struct {
	Version                                                                         int
	ID, RecordingID, DiscoveryTaskID, EventReceiptID, ResultOperationID, PreviousID string
	Members                                                                         []SourceSelectionMember
}

type SourceSelectionMember struct {
	File                             live.RecordingFile
	DiscoveryTaskID, ValidatorStepID string
	SourceSequence                   int
	Generation                       uint64
}

const (
	SourceEpisodeDuration  = 24 * time.Hour
	SourceWorkDuration     = 15 * time.Minute
	SourceDeliveryDuration = 120 * time.Second
	SourceLeaseDuration    = 130 * time.Second
)

type IngestOptions struct{ Inventory, Transfer bool }

type SourceCapacityLimits struct {
	Environment, AccountID, Bucket, ObservationID, ProofSHA256 string
	Bytes, MemoryBytes, PendingUploads                         int64
	ObservedAt, ValidUntil                                     time.Time
}

type SourceEpisode struct {
	Version                                                        int
	ID, DiscoveryTaskID, EventReceiptID, RequestSHA256, BodySHA256 string
	ClassID, BatchID                                               string
	ClassRevision                                                  uint64
	Environment, AccountID, OwnerID, MeetingID, OccurrenceID       string
	AdmittedAt, Deadline                                           time.Time
	RecoveryEpoch                                                  int64
}

type SourceAction string

const (
	SourceInventory SourceAction = "inventory"
	SourceValidator SourceAction = "validator"
	SourceBegin     SourceAction = "begin"
	SourcePart      SourceAction = "part"
	SourceComplete  SourceAction = "complete"
	SourceReadback  SourceAction = "readback"
	SourceAbort     SourceAction = "abort"
)

type IngestStep struct {
	Version                     int
	ID                          string
	Episode                     SourceEpisode
	Work                        Work
	Action                      SourceAction
	Ordinal                     int
	Generation                  int64
	WorkStartedAt, WorkDeadline time.Time
	File                        *live.RecordingFile
	Intent                      *UploadIntent
	Upload                      *SourceUpload
	Receipt                     *SourceWriteReceipt
	Parts                       []PartReceipt
	Readback                    *ReadbackCheckpoint
}

type UploadIntent struct {
	Version    int
	Object     ObjectSpec
	DispatchID string
}

type SourceUpload struct {
	Intent     UploadIntent
	Checkpoint UploadCheckpoint
}

type SourceWriteReceipt struct {
	Intent  UploadIntent
	Receipt ObjectReceipt
}

type SourceWriteInspection struct {
	Intent     UploadIntent
	Exists     *bool
	Receipt    *SourceWriteReceipt
	ObservedAt time.Time
}

type SourceValidatorEvidence struct {
	Source                live.RecordingIdentity
	Validator             string
	Offset, Length, Total int64
	ObservedAt            time.Time
}

type SourceEffect struct {
	Kind SourceAction
	Part *PartReceipt
}

type SourcePermit struct {
	Version                     int
	ID, StepID, TaskID, ClaimID string
	MessageID                   int64
	ReadCount                   int
	RecoveryEpoch               int64
	ExpiresAt                   time.Time
	Intent                      UploadIntent
	Upload                      *SourceUpload
	Effect                      SourceEffect
	Fresh                       bool
}

type SourceEffectResult struct {
	Upload     *SourceUpload
	Part       *PartReceipt
	Object     *SourceWriteReceipt
	Aborted    bool
	ObservedAt time.Time
}

type SourceHold string

const (
	SourceHoldUncertain   SourceHold = "source_uncertain"
	SourceHoldConflict    SourceHold = "source_conflict"
	SourceHoldCapacity    SourceHold = "source_capacity"
	SourceHoldUnavailable SourceHold = "source_unavailable"
	SourceHoldExpired     SourceHold = "source_expired"
)

type SourceIngestRepository interface {
	LoadSourceStep(context.Context, string) (IngestStep, error)
	RecheckSourceStep(context.Context, IngestStep) error
	RecordSourceInventory(context.Context, IngestStep, live.OccurrenceInventory) error
	PlanSourceFile(context.Context, IngestStep, SourceValidatorEvidence) error
	ClaimSourceEffect(context.Context, IngestStep, SourceEffect) (SourcePermit, error)
	RecheckSourcePermit(context.Context, IngestStep, SourcePermit) error
	RecordSourceEffect(context.Context, IngestStep, SourcePermit, SourceEffectResult) error
	RecordSourceReadback(context.Context, IngestStep, ReadbackCheckpoint) error
	HoldSourceStep(context.Context, IngestStep, SourceHold) error
}

type IngestSourceProvider interface {
	ReadInventory(context.Context, string) (live.OccurrenceInventory, error)
	// The returned reader must allow Close to interrupt a blocked Read.
	OpenFile(context.Context, live.RecordingFile, int64) (live.RecordingReader, error)
}

type IngestSourceStore interface {
	BeginUpload(context.Context, UploadIntent) (SourceUpload, error)
	WriteUploadPart(context.Context, SourceUpload, int, io.Reader, int64, string) (PartReceipt, error)
	UploadParts(context.Context, SourceUpload, string) (PartPage, error)
	CompleteUpload(context.Context, SourceUpload, []PartReceipt) (SourceWriteReceipt, error)
	InspectWrite(context.Context, UploadIntent) (SourceWriteInspection, error)
	// The returned reader must allow Close to interrupt a blocked Read.
	ReadUploadRange(context.Context, SourceWriteReceipt, int64, int64) (io.ReadCloser, error)
	AbortUpload(context.Context, SourceUpload) error
}
