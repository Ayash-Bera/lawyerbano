package attendance

type FinalChangeEvent struct {
	Version              int    `json:"version"`
	ID                   string `json:"id"`
	EvaluationID         string `json:"evaluation_id"`
	BatchID              string `json:"batch_id"`
	LogicalClassID       string `json:"logical_class_id"`
	EnrollmentID         string `json:"enrollment_id"`
	StudentID            string `json:"student_id"`
	Revision             uint64 `json:"revision"`
	ReviewRevision       uint64 `json:"review_revision"`
	CorrectionRevision   uint64 `json:"correction_revision"`
	SourceManifestSHA256 string `json:"source_manifest_sha256"`
	PendingReview        bool   `json:"pending_review"`
}

type ConfirmedFinalChange struct {
	Event   FinalChangeEvent
	Journal JournalRef
}
