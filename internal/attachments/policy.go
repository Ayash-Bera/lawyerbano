package attachments

import (
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

var (
	ErrValidation  = errors.New("invalid attachment request")
	ErrUnavailable = errors.New("attachment service unavailable")
	ErrConflict    = errors.New("attachment operation conflict")
	ErrLeaseLost   = errors.New("attachment work lease lost")
	ErrIntegrity   = errors.New("attachment byte integrity mismatch")
	ErrNotFound    = errors.New("attachment not found")
	ErrScanRetry   = errors.New("attachment inspection retry scheduled")
)

type Purpose string

const (
	Material   Purpose = "material"
	Submission Purpose = "submission"
)

type State string

const (
	Uploading          State = "uploading"
	Finalizing         State = "finalizing"
	Quarantined        State = "quarantined"
	Scanning           State = "scanning"
	Released           State = "released"
	Blocked            State = "blocked"
	InspectionRequired State = "inspection_required"
	ScanError          State = "scan_error"
	Expired            State = "expired"
)

type Binding struct {
	Purpose            Purpose `json:"purpose"`
	OwnerID            string  `json:"owner_id"`
	BatchID            string  `json:"batch_id"`
	MaterialID         string  `json:"material_id,omitempty"`
	AssignmentID       string  `json:"assignment_id,omitempty"`
	AssignmentRevision uint64  `json:"assignment_revision,omitempty"`
}

type FrozenObject struct {
	Key     string `json:"-"`
	Version string `json:"-"`
	ETag    string `json:"-"`
	SHA256  string `json:"sha256"`
	Bytes   int64  `json:"bytes"`
}

type Receipt struct {
	ID         string       `json:"id"`
	UploadID   string       `json:"upload_id"`
	Binding    Binding      `json:"binding"`
	Object     FrozenObject `json:"object"`
	ReceivedAt time.Time    `json:"received_at"`
}

type ScanEvidence struct {
	RuntimeGeneration    string    `json:"runtime_generation,omitempty"`
	RuntimeSHA256        string    `json:"runtime_sha256,omitempty"`
	DatabaseSHA256       string    `json:"database_sha256,omitempty"`
	ObservedConfigSHA256 string    `json:"observed_config_sha256,omitempty"`
	SHA256               string    `json:"sha256"`
	Bytes                int64     `json:"bytes"`
	Malware              string    `json:"malware"`
	Coverage             string    `json:"coverage"`
	Format               string    `json:"format"`
	EngineVersion        string    `json:"engine_version"`
	SignatureVersion     string    `json:"signature_version"`
	SignatureUpdatedAt   time.Time `json:"signature_updated_at"`
	ConfigVersion        string    `json:"config_version"`
	ParserPolicyVersion  string    `json:"parser_policy_version"`
	FinishedAt           time.Time `json:"finished_at"`
	Reason               string    `json:"reason"`
}

type ScanPolicy struct {
	ConfigVersion       string
	ParserPolicyVersion string
	MaxSignatureAge     time.Duration
	Formats             []string
}

func CheckQuota(purpose Purpose, count int, reservedBytes, size int64) error {
	var perFile, total int64
	switch purpose {
	case Material:
		perFile, total = 250<<20, 1<<30
	case Submission:
		perFile, total = 100<<20, 500<<20
	default:
		return ErrValidation
	}
	if count < 0 || count >= 20 || size <= 0 || size > perFile || reservedBytes < 0 || reservedBytes > total-size {
		return ErrValidation
	}
	return nil
}

func (r Receipt) ValidateFor(binding Binding) error {
	if binding.Validate() != nil || r.Binding != binding || !validID(r.ID) || !validID(r.UploadID) || r.ReceivedAt.IsZero() ||
		!strings.HasPrefix(r.Object.Key, "frozen/"+r.UploadID+"/") || strings.Contains(r.Object.Key, "..") ||
		r.Object.ETag == "" || !validHash(r.Object.SHA256) || CheckQuota(binding.Purpose, 0, 0, r.Object.Bytes) != nil {
		return ErrValidation
	}
	return nil
}

func EvaluateScan(object FrozenObject, evidence ScanEvidence, policy ScanPolicy, now time.Time) State {
	if !validHash(object.SHA256) || object.Bytes <= 0 || evidence.SHA256 != object.SHA256 || evidence.Bytes != object.Bytes ||
		now.IsZero() || evidence.FinishedAt.IsZero() || evidence.FinishedAt.After(now) || evidence.EngineVersion == "" ||
		evidence.SignatureVersion == "" || evidence.SignatureUpdatedAt.IsZero() || evidence.SignatureUpdatedAt.After(evidence.FinishedAt) ||
		policy.MaxSignatureAge <= 0 || !now.Before(evidence.SignatureUpdatedAt.Add(policy.MaxSignatureAge)) {
		return ScanError
	}
	if evidence.Malware == "infected" {
		return Blocked
	}
	if evidence.Malware == "incomplete" && (evidence.Coverage == "encrypted" || evidence.Coverage == "limit_exceeded") {
		return InspectionRequired
	}
	if evidence.Malware != "clean" {
		return ScanError
	}
	if evidence.Coverage != "complete" || policy.ConfigVersion == "" || policy.ParserPolicyVersion == "" ||
		evidence.ConfigVersion != policy.ConfigVersion || evidence.ParserPolicyVersion != policy.ParserPolicyVersion ||
		!slices.Contains(policy.Formats, evidence.Format) {
		return InspectionRequired
	}
	if policy.ParserPolicyVersion == ResourceParserVersion && (!validID(evidence.RuntimeGeneration) || !validHash(evidence.RuntimeSHA256) || !validHash(evidence.DatabaseSHA256) || !validHash(evidence.ObservedConfigSHA256)) {
		return InspectionRequired
	}
	return Released
}

func (b Binding) Validate() error {
	if !validID(b.OwnerID) || !validID(b.BatchID) {
		return ErrValidation
	}
	if b.Purpose == Material && validID(b.MaterialID) && b.AssignmentID == "" && b.AssignmentRevision == 0 {
		return nil
	}
	if b.Purpose == Submission && validID(b.AssignmentID) && b.MaterialID == "" && b.AssignmentRevision > 0 && b.AssignmentRevision < 1<<63-1 {
		return nil
	}
	return ErrValidation
}

func validID(s string) bool {
	id, err := uuid.Parse(s)
	return err == nil && id != uuid.Nil && id.String() == s
}

func validHash(s string) bool {
	if len(s) != 64 || s != strings.ToLower(s) {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}
