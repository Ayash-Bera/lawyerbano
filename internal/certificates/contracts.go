package certificates

import (
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
)

const (
	EvaluatorVersion   = "attendance45-v1"
	GrantStartLifetime = 60 * time.Second
	MaxSnapshotBytes   = 128 << 10
	CertificateType    = "attendance_completion"
)

type Approval struct {
	Version              string    `json:"version"`
	Operator             string    `json:"operator"`
	Signatory            string    `json:"signatory"`
	AttendanceBasis      string    `json:"attendance_basis"`
	CompletionConvention string    `json:"completion_convention"`
	ImageID              string    `json:"image_id"`
	ManifestSHA256       string    `json:"manifest_sha256"`
	RetentionPolicy      string    `json:"retention_policy"`
	RecordUntil          time.Time `json:"record_until"`
	DocumentUntil        time.Time `json:"document_until"`
	PublicUntil          time.Time `json:"public_until"`
}

func Text(v string, max int) bool {
	return utf8.ValidString(v) && strings.TrimSpace(v) != "" && utf8.RuneCountInString(v) <= max && strings.IndexFunc(v, unicode.IsControl) < 0
}
func (a Approval) Validate(now time.Time) error {
	if !Text(a.Version, 80) || !Text(a.Operator, 200) || !Text(a.Signatory, 200) || !Text(a.AttendanceBasis, 1000) || a.CompletionConvention != "approved_calendar_date" || !Text(a.RetentionPolicy, 80) || !a.RecordUntil.After(now) || !a.DocumentUntil.After(now) || !a.PublicUntil.After(now) || a.DocumentUntil.After(a.RecordUntil) || a.PublicUntil.After(a.RecordUntil) {
		return ErrUnavailable
	}
	i := ArtifactIdentity{IssueID: "5120b388-c557-4b01-9889-fcc8b2b54814", OperationID: "6120b388-c557-4b01-9889-fcc8b2b54814", SnapshotSHA256: strings.Repeat("0", 64), ImageID: a.ImageID, ManifestSHA256: a.ManifestSHA256}
	return i.Validate()
}

type FinalizationSnapshot struct {
	ID                string                        `json:"id"`
	BatchID           string                        `json:"batch_id"`
	CourseID          string                        `json:"course_id"`
	CourseTitle       string                        `json:"course_title"`
	BatchTitle        string                        `json:"batch_title"`
	Revision          uint64                        `json:"revision"`
	ParentID          string                        `json:"parent_id,omitempty"`
	CurriculumSHA256  string                        `json:"curriculum_sha256"`
	Classes           []attendance.ClassDisposition `json:"classes"`
	Fence             attendance.CurrentFence       `json:"fence"`
	ActorID           string                        `json:"actor_id"`
	AuthorityRevision uint64                        `json:"authority_revision"`
	FinalizedAt       time.Time                     `json:"finalized_at"`
	CompletionDate    string                        `json:"completion_date"`
	Approval          Approval                      `json:"approval"`
	Journal           attendance.JournalRef         `json:"journal"`
}
type Enrollment struct {
	ID            string `json:"id"`
	StudentID     string `json:"student_id"`
	BatchID       string `json:"batch_id"`
	OrderID       string `json:"order_id"`
	CaptureSHA256 string `json:"capture_sha256"`
}
type Acceptance struct {
	ID                 string                          `json:"id"`
	Enrollment         Enrollment                      `json:"enrollment"`
	FinalizationID     string                          `json:"finalization_id"`
	FinalizationSHA256 string                          `json:"finalization_sha256"`
	Refs               []attendance.FinalAttendanceRef `json:"refs"`
	Fence              attendance.CurrentFence         `json:"fence"`
	Evaluator          string                          `json:"evaluator"`
	Outcome            Result                          `json:"outcome"`
}

func Hash(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil || len(b) > MaxSnapshotBytes {
		return "", ErrValidation
	}
	return digest(b), nil
}
func ValidJournal(j attendance.JournalRef) bool {
	return validID(j.OperationID) && hashPattern.MatchString(j.IntentSHA256) && hashPattern.MatchString(j.ReceiptSHA256) && j.SourceEpoch > 0
}

func CurriculumHash(batch string, classes []attendance.ClassDisposition) (string, error) {
	if !validID(batch) || len(classes) == 0 {
		return "", ErrValidation
	}
	previous := ""
	members := map[string]bool{}
	for _, c := range classes {
		if c.BatchID != batch || !validID(c.LogicalClassID) || c.LogicalClassID <= previous || !validID(c.ClassID) || c.ClassRevision == 0 || !hashPattern.MatchString(c.SourceManifestSHA256) || !ValidJournal(c.Journal) || (c.Kind != attendance.DispositionHeld && c.Kind != attendance.DispositionCanceled) {
			return "", ErrValidation
		}
		previous = c.LogicalClassID
		if members[c.ClassID] {
			return "", ErrValidation
		}
		members[c.ClassID] = true
		last := ""
		for _, id := range c.ReplacementClassIDs {
			if !validID(id) || id <= last || id == c.ClassID || members[id] {
				return "", ErrValidation
			}
			last = id
			members[id] = true
		}
	}
	return Hash(struct {
		BatchID string                        `json:"batch_id"`
		Classes []attendance.ClassDisposition `json:"classes"`
	}{batch, classes})
}

func Accept(id string, e Enrollment, f FinalizationSnapshot, refs []attendance.FinalAttendanceRef, fence attendance.CurrentFence) (Acceptance, error) {
	a := Acceptance{ID: id, Enrollment: e, FinalizationID: f.ID, Refs: refs, Fence: fence, Evaluator: EvaluatorVersion}
	if !validID(id) || !validID(e.ID) || e.ID != e.OrderID || !validID(e.StudentID) || e.BatchID != f.BatchID || !hashPattern.MatchString(e.CaptureSHA256) || !validID(f.ID) || f.Revision == 0 || f.FinalizedAt.IsZero() || !ValidJournal(f.Journal) {
		return a, ErrValidation
	}
	h, err := CurriculumHash(f.BatchID, f.Classes)
	if err != nil || h != f.CurriculumSHA256 || fence.BatchID != f.BatchID || fence.CurriculumRevision != f.Revision || fence.CurriculumSHA256 != h || fence.VerificationEpoch < 1 || len(fence.Classes) != len(f.Classes) {
		return a, ErrConflict
	}
	a.FinalizationSHA256, err = Hash(f)
	if err != nil {
		return a, err
	}
	b := Batch{ID: e.BatchID, StudentID: e.StudentID, Purchase: Purchase{e.StudentID, e.BatchID}, Finalized: true}
	ri := 0
	for ci, c := range f.Classes {
		cf := fence.Classes[ci]
		if cf.LogicalClassID != c.LogicalClassID || cf.ClassID != c.ClassID || cf.ClassRevision != c.ClassRevision || cf.SourceManifestSHA256 != c.SourceManifestSHA256 || cf.Disposition != c.Kind {
			return a, ErrConflict
		}
		if c.Kind == attendance.DispositionCanceled {
			if len(cf.Heads) != 0 {
				return a, ErrConflict
			}
			b.Classes = append(b.Classes, Class{LogicalID: c.LogicalClassID, State: Canceled})
			continue
		}
		if ri >= len(refs) || len(cf.Heads) != 1 {
			return a, ErrConflict
		}
		r := refs[ri]
		ri++
		head := cf.Heads[0]
		if r.EnrollmentID != e.ID || r.StudentID != e.StudentID || r.BatchID != e.BatchID || r.LogicalClassID != c.LogicalClassID || r.ClassID != c.ClassID || r.ClassRevision != c.ClassRevision || r.SourceManifestSHA256 != c.SourceManifestSHA256 || !validID(r.EvaluationID) || r.Revision == 0 || !hashPattern.MatchString(r.EvaluationSHA256) || !ValidJournal(r.Journal) || r.PolicyVersion != EvaluatorVersion || head.EnrollmentID != e.ID || head.EvaluationID != r.EvaluationID || head.Revision != r.Revision || head.EvaluationSHA256 != r.EvaluationSHA256 || head.ReviewRevision != r.ReviewRevision {
			return a, ErrConflict
		}
		out := AttendancePending
		if !head.PendingReview && r.Status != attendance.PendingReview {
			required := (r.TeachingMS/100)*45 + ((r.TeachingMS%100)*45+99)/100
			if r.TeachingMS <= 0 || r.AttendedMS < 0 || r.AttendedMS > r.TeachingMS || r.RequiredMS != required {
				return a, ErrConflict
			}
			if r.Status == attendance.Present && r.AttendedMS >= required {
				out = AttendancePresent
			} else if r.Status == attendance.Absent && r.AttendedMS < required {
				out = AttendanceAbsent
			} else {
				return a, ErrConflict
			}
		}
		b.Classes = append(b.Classes, Class{LogicalID: c.LogicalClassID, State: Held, Attendance: out})
	}
	if ri != len(refs) {
		return a, ErrConflict
	}
	a.Outcome = Evaluate(b)
	if _, err = Hash(a); err != nil {
		return a, err
	}
	return a, nil
}

type Change struct {
	Key              string `json:"key"`
	Kind             string `json:"kind"`
	BatchID          string `json:"batch_id"`
	FamilyID         string `json:"family_id,omitempty"`
	ExpectedRevision uint64 `json:"expected_revision"`
	CurriculumSHA256 string `json:"curriculum_sha256,omitempty"`
	CompletionDate   string `json:"completion_date,omitempty"`
	Reason           string `json:"reason,omitempty"`
	SourceRef        string `json:"source_ref,omitempty"`
	Name             string `json:"name,omitempty"`
}

func (c Change) Validate() error {
	if !validID(c.Key) || !validID(c.BatchID) || c.ExpectedRevision > 1<<53-1 {
		return ErrValidation
	}
	switch c.Kind {
	case "finalize":
		if c.FamilyID != "" || !hashPattern.MatchString(c.CurriculumSHA256) || c.Name != "" {
			return ErrValidation
		}
		d, err := time.Parse("2006-01-02", c.CompletionDate)
		if err != nil || d.Format("2006-01-02") != c.CompletionDate {
			return ErrValidation
		}
	case "revoke", "reissue", "correct_name":
		if !validID(c.FamilyID) || c.ExpectedRevision == 0 || !Text(c.Reason, 1000) || !Text(c.SourceRef, 500) || c.CompletionDate != "" || c.CurriculumSHA256 != "" {
			return ErrValidation
		}
		if c.Kind == "correct_name" && !Text(c.Name, 200) || c.Kind != "correct_name" && c.Name != "" {
			return ErrValidation
		}
	default:
		return ErrValidation
	}
	return nil
}

type Receipt struct {
	OperationID string `json:"operation_id"`
	ResourceID  string `json:"resource_id"`
	Revision    uint64 `json:"revision"`
	State       string `json:"state"`
}
type Certificate struct {
	ID               string    `json:"id"`
	FamilyID         string    `json:"family_id"`
	FamilyHeadID     string    `json:"family_head_id"`
	BatchID          string    `json:"batch_id"`
	Revision         uint64    `json:"revision"`
	ExpectedRevision uint64    `json:"expected_revision"`
	Serial           string    `json:"serial"`
	Name             string    `json:"name"`
	Course           string    `json:"course"`
	Batch            string    `json:"batch"`
	Status           string    `json:"status"`
	IssuedAt         time.Time `json:"issued_at"`
	PreviousID       string    `json:"previous_id,omitempty"`
	Download         bool      `json:"download"`
}
type PublicVerification struct {
	Name     string    `json:"name"`
	Course   string    `json:"course"`
	Batch    string    `json:"batch"`
	IssuedAt time.Time `json:"issued_at"`
	Status   string    `json:"status"`
}
type Query struct {
	After string
	Limit int
}

func (q Query) Validate() error {
	if q.Limit < 1 || q.Limit > 100 || q.After != "" && !validID(q.After) {
		return ErrValidation
	}
	return nil
}

type Page struct {
	Items      []Certificate `json:"items"`
	NextCursor string        `json:"next_cursor,omitempty"`
}
type Review struct {
	BatchID          string                        `json:"batch_id"`
	Revision         uint64                        `json:"revision"`
	CurriculumSHA256 string                        `json:"curriculum_sha256"`
	Classes          []attendance.ClassDisposition `json:"classes"`
	Blockers         []string                      `json:"blockers"`
	CanFinalize      bool                          `json:"can_finalize"`
	CanManage        bool                          `json:"can_manage"`
	Certificates     Page                          `json:"certificates"`
}
type Progress struct {
	EnrollmentID string `json:"enrollment_id"`
	BatchID      string `json:"batch_id"`
	Course       string `json:"course"`
	Batch        string `json:"batch"`
	Status       string `json:"status"`
	Reason       string `json:"reason"`
}
type ProgressPage struct {
	Items      []Progress `json:"items"`
	NextCursor string     `json:"next_cursor,omitempty"`
}
type HistoryEntry struct {
	ID          string    `json:"id"`
	IssueID     string    `json:"issue_id"`
	OperationID string    `json:"operation_id"`
	Status      string    `json:"status"`
	Reason      string    `json:"reason"`
	SourceRef   string    `json:"source_ref"`
	CreatedAt   time.Time `json:"created_at"`
}
type HistoryPage struct {
	Items      []HistoryEntry `json:"items"`
	NextCursor string         `json:"next_cursor,omitempty"`
}
type DownloadGrant struct {
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expires_at"`
}
type Repository interface {
	Batches(context.Context, identity.Session, Query) (BatchPage, error)
	Progress(context.Context, identity.Session, string, Query) (ProgressPage, error)
	History(context.Context, identity.Session, string, string, Query) (HistoryPage, error)
	List(context.Context, identity.Session, Query) (Page, error)
	Get(context.Context, identity.Session, string) (Certificate, error)
	Review(context.Context, identity.Session, string, Query) (Review, error)
	Change(context.Context, identity.Session, Change) (Receipt, error)
	Grant(context.Context, identity.Session, string) (DownloadGrant, error)
	Verify(context.Context, string) (PublicVerification, error)
}
type BatchSummary struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Course string `json:"course"`
}
type BatchPage struct {
	Items      []BatchSummary `json:"items"`
	NextCursor string         `json:"next_cursor,omitempty"`
}
type Download struct {
	PDF      []byte
	Filename string
}
type Downloader interface {
	Redeem(context.Context, string) (Download, error)
}
