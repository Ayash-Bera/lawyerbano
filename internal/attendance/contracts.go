package attendance

type JournalRef struct {
	OperationID   string `json:"operation_id"`
	IntentSHA256  string `json:"intent_sha256"`
	ReceiptSHA256 string `json:"receipt_sha256"`
	SourceEpoch   int64  `json:"source_epoch"`
}

type FinalAttendanceRef struct {
	EvaluationID         string     `json:"evaluation_id"`
	Revision             uint64     `json:"revision"`
	EvaluationSHA256     string     `json:"evaluation_sha256"`
	BatchID              string     `json:"batch_id"`
	LogicalClassID       string     `json:"logical_class_id"`
	ClassID              string     `json:"class_id"`
	EnrollmentID         string     `json:"enrollment_id"`
	StudentID            string     `json:"student_id"`
	ClassRevision        uint64     `json:"class_revision"`
	Status               Status     `json:"status"`
	AttendedMS           int64      `json:"attended_ms"`
	TeachingMS           int64      `json:"teaching_ms"`
	RequiredMS           int64      `json:"required_ms"`
	PolicyVersion        string     `json:"policy_version"`
	SourceManifestSHA256 string     `json:"source_manifest_sha256"`
	ReviewRevision       uint64     `json:"review_revision"`
	CorrectionRevision   uint64     `json:"correction_revision"`
	Journal              JournalRef `json:"journal"`
}

type DispositionKind string

const (
	DispositionHeld     DispositionKind = "held"
	DispositionCanceled DispositionKind = "canceled"
)

// A disposition describes a common curriculum class, never one learner's result.
type ClassDisposition struct {
	Kind                 DispositionKind `json:"kind"`
	BatchID              string          `json:"batch_id"`
	LogicalClassID       string          `json:"logical_class_id"`
	ClassID              string          `json:"class_id"`
	ClassRevision        uint64          `json:"class_revision"`
	SourceManifestSHA256 string          `json:"source_manifest_sha256"`
	Journal              JournalRef      `json:"journal"`
	ReplacementClassIDs  []string        `json:"replacement_class_ids"`
}

type CurrentFence struct {
	BatchID            string       `json:"batch_id"`
	CurriculumRevision uint64       `json:"curriculum_revision"`
	CurriculumSHA256   string       `json:"curriculum_sha256"`
	VerificationEpoch  int64        `json:"verification_epoch"`
	Classes            []ClassFence `json:"classes"`
}

type ClassFence struct {
	LogicalClassID       string          `json:"logical_class_id"`
	ClassID              string          `json:"class_id"`
	ClassRevision        uint64          `json:"class_revision"`
	ReviewRevision       uint64          `json:"review_revision"`
	SourceManifestSHA256 string          `json:"source_manifest_sha256"`
	Disposition          DispositionKind `json:"disposition"`
	Heads                []HeadFence     `json:"heads"`
}

type HeadFence struct {
	EnrollmentID     string `json:"enrollment_id"`
	EvaluationID     string `json:"evaluation_id"`
	EvaluationSHA256 string `json:"evaluation_sha256"`
	Revision         uint64 `json:"revision"`
	ReviewRevision   uint64 `json:"review_revision"`
	PendingReview    bool   `json:"pending_review"`
}
