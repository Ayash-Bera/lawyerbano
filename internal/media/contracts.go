package media

import (
	"errors"
	"log/slog"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
)

var (
	ErrValidation        = checkout.ErrValidation
	ErrConflict          = checkout.ErrConflict
	ErrNotFound          = checkout.ErrNotFound
	ErrRecovery          = checkout.ErrRecovery
	ErrPending           = checkout.ErrPending
	ErrUnavailable       = errors.New("media unavailable")
	ErrNotReady          = errors.New("recording not ready")
	ErrRemoved           = errors.New("recording removed")
	ErrPlayback          = errors.New("playback unavailable")
	ErrCapacity          = errors.New("media capacity blocked")
	ErrProviderUncertain = errors.New("media provider outcome uncertain")
)

const (
	MaximumPageSize                  = 100
	MaximumParts                     = 256
	TransferPartBytes         int64  = 8 << 20
	MaximumSourceBytes        int64  = 16 << 30
	MaximumTransferParts             = 2048
	MaximumListedParts               = 1000
	MaximumTransferBatchParts        = 32
	ReadbackReceiptBytes      int64  = 64 << 20
	TransferSetupOperations          = 8
	MaximumSafeRevision       uint64 = 1<<53 - 1
	PlaybackLifetime                 = 15 * time.Minute
	SourceURLLifetime                = 15 * time.Minute
	MaximumRecordingDuration         = 8 * time.Hour
	ProbePolicyVersion               = "sampled-av-v1"
	DefaultLayout                    = "shared_screen_with_speaker_view"
	OperationVisibility              = "media_visibility"
	OperationRetry                   = "media_retry"
	OperationRecover                 = "media_recover"
	OperationRemove                  = "media_remove"
	OperationResource                = "recording"
)

type State string

const (
	Discovered      State = "discovered"
	Transferring    State = "transferring"
	SourceVerified  State = "source_verified"
	CapacityBlocked State = "capacity_blocked"
	Encoding        State = "encoding"
	Ready           State = "ready"
	Failed          State = "failed"
	RemovalPending  State = "removal_pending"
	Removed         State = "removed"
)

type Actions struct {
	Play          bool `json:"play"`
	Retry         bool `json:"retry"`
	Recover       bool `json:"recover"`
	SetVisibility bool `json:"set_visibility"`
	Remove        bool `json:"remove"`
}

type PartActions struct {
	Play bool `json:"play"`
}

type Part struct {
	ID              string      `json:"id"`
	Sequence        int         `json:"sequence"`
	Generation      uint64      `json:"generation"`
	State           State       `json:"state"`
	DurationSeconds *float64    `json:"duration_seconds"`
	AllowedActions  PartActions `json:"allowed_actions"`
}

type Recording struct {
	ID              string     `json:"id"`
	ClassID         string     `json:"class_id"`
	BatchID         string     `json:"batch_id"`
	Revision        uint64     `json:"revision"`
	Title           string     `json:"title"`
	State           State      `json:"state"`
	Visible         bool       `json:"visible"`
	DurationSeconds *float64   `json:"duration_seconds"`
	AvailableAt     *time.Time `json:"available_at"`
	ExpiresAt       *time.Time `json:"expires_at"`
	ServerNow       time.Time  `json:"server_now"`
	Parts           []Part     `json:"parts"`
	OperationID     *string    `json:"operation_id"`
	AllowedActions  Actions    `json:"allowed_actions"`
}

type Page struct {
	Recordings []Recording `json:"recordings"`
	NextCursor *string     `json:"next_cursor"`
	ServerNow  time.Time   `json:"server_now"`
}

type StaffRecording struct {
	Recording
	SourceStatus    string  `json:"source_status"`
	RecoveryStatus  string  `json:"recovery_status"`
	BlockerCode     *string `json:"blocker_code"`
	RemedyReference *string `json:"remedy_reference"`
	ReplacementID   *string `json:"replacement_id"`
}

type StaffPage struct {
	Recordings []StaffRecording `json:"recordings"`
	NextCursor *string          `json:"next_cursor"`
	ServerNow  time.Time        `json:"server_now"`
}

type Filter struct {
	BatchID, ClassID, Cursor string
	Limit                    int
}

type ChangeRequest struct {
	Action           string  `json:"action"`
	ExpectedRevision uint64  `json:"expected_revision"`
	Reason           string  `json:"reason"`
	Visible          *bool   `json:"visible"`
	RemedyReference  *string `json:"remedy_reference"`
	ReplacementID    *string `json:"replacement_id"`
}

type PlaybackRequest struct {
	ExpectedRevision   uint64 `json:"expected_revision"`
	PartID             string `json:"part_id"`
	ExpectedGeneration uint64 `json:"expected_generation"`
}

type PlaybackGrant struct {
	RecordingID       string    `json:"recording_id"`
	PartID            string    `json:"part_id"`
	RecordingRevision uint64    `json:"recording_revision"`
	Generation        uint64    `json:"generation"`
	PlayerURL         string    `json:"player_url"`
	IssuedAt          time.Time `json:"issued_at"`
	ExpiresAt         time.Time `json:"expires_at"`
	RenewAfter        time.Time `json:"renew_after"`
	ServerNow         time.Time `json:"server_now"`
}

func (PlaybackGrant) String() string         { return "private playback grant" }
func (v PlaybackGrant) GoString() string     { return v.String() }
func (v PlaybackGrant) LogValue() slog.Value { return slog.StringValue(v.String()) }

type PlaybackWindow struct{ IssuedAt, ExpiresAt, RenewAfter time.Time }

type Binding struct {
	Environment, RecordingID, PartID, SourceKey, SourceSHA256 string
	Generation, SourceGeneration                              uint64
}

type SourceObject struct {
	Receipt    ObjectReceipt
	SHA256     string
	VerifiedAt time.Time
}

type ObjectSpec struct {
	Environment, SourceKey, Bucket, Key string
	Source                              live.RecordingIdentity
	SourceValidator                     string
	Generation                          uint64
	Size                                int64
}

type UploadCheckpoint struct {
	Object     ObjectSpec
	UploadID   string
	Generation uint64
}

type PartReceipt struct {
	Number       int
	Offset, Size int64
	SHA256, ETag string
}

type PartPage struct {
	Upload             UploadCheckpoint
	Cursor, NextCursor string
	Parts              []ListedPart
	Terminal           bool
}

type ListedPart struct {
	Number int
	Size   int64
	ETag   string
	SHA256 *string
}

type ObjectReceipt struct {
	Object        ObjectSpec
	Version, ETag string
	Size          int64
	ObservedAt    time.Time
}

// Nil existence is unknown. Absence needs an authenticated conclusive observation.
type ObjectInspection struct {
	Object     ObjectSpec
	Exists     *bool
	Receipt    *ObjectReceipt
	ObservedAt time.Time
}

type PrivateSourceURL struct {
	URL                        string `json:"-"`
	Object                     SourceObject
	AccountID, CopyOperationID string
	Binding                    Binding
	ExpiresAt                  time.Time
}

func (PrivateSourceURL) String() string         { return "private source URL" }
func (v PrivateSourceURL) GoString() string     { return v.String() }
func (v PrivateSourceURL) LogValue() slog.Value { return slog.StringValue(v.String()) }

type StreamCreate struct {
	Binding             Binding
	OperationID, Marker string
	AccountID           string
	Source              PrivateSourceURL
	RequireSignedURLs   bool
	AllowDownload       bool
}

type SourceAccessRequest struct {
	Object                     SourceObject
	AccountID, CopyOperationID string
	Binding                    Binding
	ExpiresAt                  time.Time
}

type StreamLookup struct {
	AccountID, Marker string
	From, Until       time.Time
}

type StreamAsset struct {
	AccountID, UID, Marker    string
	Binding                   Binding
	State, PctComplete        string
	ReadyToStream, SignedOnly *bool
	DurationSeconds           *float64
	Width, Height             *int
	ObservedAt                time.Time
}

type StreamPage struct {
	Assets     []StreamAsset
	Total      *int
	Complete   bool
	ObservedAt time.Time
}

type VerifiedStreamEvent struct {
	UID         string
	SignatureAt time.Time
	Digest      [32]byte
}

type ProviderError struct {
	HTTPStatus                    int
	Code                          string
	RetryAfter                    time.Duration
	RetryableRead, OutcomeUnknown bool
}

func (*ProviderError) Error() string          { return "media provider request unavailable" }
func (e *ProviderError) GoString() string     { return e.Error() }
func (e *ProviderError) LogValue() slog.Value { return slog.StringValue(e.Error()) }
func (e *ProviderError) Unwrap() error {
	if e != nil && e.OutcomeUnknown {
		return ErrProviderUncertain
	}
	return ErrUnavailable
}

type SamplePosition string

const (
	Beginning SamplePosition = "beginning"
	Interior  SamplePosition = "interior"
	End       SamplePosition = "end"
)

type ProbeTarget string

const (
	SourceTarget   ProbeTarget = "source"
	DeliveryTarget ProbeTarget = "delivery"
)

type TrackState string

const (
	TrackUnknown TrackState = "unknown"
	TrackAbsent  TrackState = "absent"
	TrackDecoded TrackState = "decoded"
)

type SampleWindow struct {
	Position               SamplePosition
	StartMillis, EndMillis int64
}

type TrackEvidence struct {
	State                               TrackState
	Index                               int
	Codec                               string
	InputSHA256                         string
	Frames                              uint64
	FirstFrameMillis, LastFrameMillis   int64
	Width, Height, Channels, SampleRate int
	CoverArt                            bool
}

type DecodedSample struct {
	Target       ProbeTarget
	Window       SampleWindow
	BytesSHA256  string
	Video, Audio TrackEvidence
	ObservedAt   time.Time
}

type ProbeInput struct {
	Binding                                      Binding
	AccountID, UID, AssetSHA256, ManifestSHA256  string
	SourceDurationMillis, DeliveryDurationMillis int64
	PolicyVersion                                string
}

type MediaEvidence struct {
	Input                                  ProbeInput
	Coverage, VerifierVersion, ImageSHA256 string
	Samples                                []DecodedSample
}

type PublicationInput struct {
	Asset                                          StreamAsset
	ExpectedBinding                                Binding
	ExpectedAccountID, ExpectedUID, ExpectedMarker string
	SourceDurationMillis                           int64
	Evidence                                       MediaEvidence
	Visible                                        bool
	Removed                                        bool
}

type PurchaseTerm struct {
	OrderID                        string
	PurchaseConfirmedAt, ExpiresAt time.Time
	State                          string
}

type Retention struct {
	LatestExpiry *time.Time
	Owed         bool
	LegalHold    bool
}

type RetentionState string

const (
	Retained          RetentionState = "retained"
	DeletionApproved  RetentionState = "deletion_approved"
	DeletionClaimed   RetentionState = "deletion_claimed"
	DeletionUnknown   RetentionState = "deletion_unknown"
	DeletionConfirmed RetentionState = "deletion_confirmed"
)

type RetentionAnchor struct {
	ID, BatchID, SourceKey                 string
	Generation, HoldRevision               uint64
	ObligationRevision                     uint64
	State                                  RetentionState
	ClaimOperationID, ReplacementSourceKey *string
	// The original durable claim time, never a work reload time.
	ClaimedAt *time.Time
}

// A plan is input to guarded SQL authorization, never a deletion permission itself.
type DeletionPlan struct {
	OperationID, AnchorID, EvidenceSHA256    string
	ExpectedGeneration, ExpectedHoldRevision uint64
	ExpectedObligationRevision               uint64
	ApprovedBy                               live.Authority
	ApprovedAt                               time.Time
}

type PlaybackWork struct {
	RecordingID, PartID, SessionID, UID      string
	AuthorizationSHA256                      string
	Revision, Generation, VisibilityRevision uint64
	Authority                                live.Authority
	CheckedAt, AccessExpiresAt               time.Time
}

type Stage string

const (
	StageDiscovery      Stage = "discovery"
	StageTransfer       Stage = "transfer"
	StageVerification   Stage = "verification"
	StageEncoding       Stage = "encoding"
	StageReconciliation Stage = "reconciliation"
	StageProbe          Stage = "probe"
	StageRetention      Stage = "retention"
	ReadbackStateFormat       = "go-sha256-binary-v1"
)

// RequestSHA256 identifies the immutable task body, excluding current dispatch facts.
type Work struct {
	TaskID, OperationID, MutationOperationID, RequestSHA256 string
	ClassID, BatchID                                        string
	ClassRevision, Revision                                 uint64
	Authority                                               live.Authority
	CheckedAt                                               time.Time
	Dispatched, Reconciliation                              bool
	CurrentRetention                                        *RetentionAnchor
	Stage                                                   Stage
	Discovery                                               *DiscoveryWork
	Transfer                                                *TransferWork
	Verification                                            *VerificationWork
	Encoding                                                *EncodingWork
	Reconcile                                               *ReconciliationWork
	Probe                                                   *ProbeWork
	Retention                                               *RetentionWork
}

type DiscoveryWork struct {
	Environment, AccountID, OwnerID, MeetingID, OccurrenceID string
	Window                                                   live.RecordingWindow
	Cursor                                                   string
	CursorObservedAt                                         *time.Time
	LayoutPolicy                                             string
}

type TransferStep string

const (
	TransferBegin    TransferStep = "begin"
	TransferPart     TransferStep = "part"
	TransferParts    TransferStep = "parts"
	TransferComplete TransferStep = "complete"
)

type PartBatch struct {
	FirstPart, LastPart int
	PrefixSHA256        string
}

type TransferBudget struct {
	TransferBatches, ReadbackCheckpoints, SetupOperations int
	TotalOperations, JournalRecords                       int
}

type TransferWork struct {
	RecordingID, PartID string
	File                live.RecordingFile
	Object              ObjectSpec
	Step                TransferStep
	Upload              *UploadCheckpoint
	PartNumber          int
	RetainedParts       []PartReceipt
	Batch               *PartBatch `json:",omitempty"`
}

type VerificationWork struct {
	RecordingID, PartID string
	Object              ObjectReceipt
	Parts               []PartReceipt
	ManifestSHA256      string
	Checkpoint          *ReadbackCheckpoint
}

// Resume only independently receipted progress for this immutable object and manifest.
type ReadbackCheckpoint struct {
	Object                    ObjectReceipt
	ManifestSHA256            string
	VerifiedOffset            int64
	StateFormat               string
	SHA256State               []byte
	StateSHA256, PrefixSHA256 string
	ObservedAt                time.Time
}

type EncodingWork struct {
	Binding            Binding
	Source             SourceObject
	AccountID, Marker  string
	VisibilityRevision uint64
}

type ReconciliationWork struct {
	Encoding EncodingWork
	UID      *string
	Lookup   StreamLookup
}

type ProbeWork struct {
	Source             SourceObject
	Asset              StreamAsset
	Input              ProbeInput
	VisibilityRevision uint64
}

type DeletionKind string

const (
	DeleteStreamAsset  DeletionKind = "stream_asset"
	DeleteSourceObject DeletionKind = "source_object"
)

type DeletionTarget struct {
	Kind           DeletionKind
	Binding        Binding
	AccountID, UID string
	Source         *SourceObject
}

type RetentionWork struct {
	Anchor                         RetentionAnchor
	Plan                           DeletionPlan
	Target                         DeletionTarget
	ObligationsSHA256, HoldsSHA256 string
}

// Claimed is returned only after the repository's durable one-dispatch claim.
type Dispatch struct {
	Work    Work
	Claimed bool
}

type Outcome string

const (
	OutcomeObserved Outcome = "observed"
	OutcomeUnknown  Outcome = "unknown"
	OutcomeHeld     Outcome = "held"
	OutcomeRejected Outcome = "rejected"
)

type Result struct {
	TaskID, OperationID, MutationOperationID, RequestSHA256 string
	Stage                                                   Stage
	Outcome                                                 Outcome
	ReasonCode                                              string
	ObservedAt                                              time.Time
	Discovery                                               *live.RecordingPage
	SourceInventory                                         *SourceInventoryEvidence `json:",omitempty"`
	Transfer                                                *TransferCheckpoint
	Verification                                            *VerificationResult
	Asset                                                   *StreamAsset
	Reconcile                                               *ReconciliationResult
	Probe                                                   *MediaEvidence
	Retention                                               *DeletionObservation
	Capacity                                                *CapacityEvidence
}

// Numeric capacity facts require an independently retained account observation.
type CapacityEvidence struct {
	AccountID, Environment, CopyOperationID, ObservationSHA256 string
	Resource                                                   string
	Limit, Used, Required                                      int64
	ObservedAt                                                 time.Time
}

type TransferCheckpoint struct {
	TaskID, OperationID string
	Object              ObjectSpec
	Step                TransferStep
	Upload              UploadCheckpoint
	Part                *PartReceipt
	Completed           *ObjectReceipt
	ManifestSHA256      string
	ObservedAt          time.Time
	Parts               []PartReceipt `json:",omitempty"`
	PrefixSHA256        string        `json:",omitempty"`
}

type VerificationResult struct {
	Source     SourceObject
	Checkpoint ReadbackCheckpoint
}

type ReconciliationResult struct {
	Asset  *StreamAsset
	Search *StreamPage
}

type DeletionObservation struct {
	Target     DeletionTarget
	Exists     *bool
	ObservedAt time.Time
}
