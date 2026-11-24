package attendance

type FinalChangeSelection struct {
	Change          ConfirmedFinalChange
	Historical      FinalAttendanceRef
	HistoricalFinal bool
	Current         FinalAttendanceRef
	CurrentFinal    bool
	Head            HeadFence
}

func (s FinalChangeSelection) Validate() error {
	e, old, current, head := s.Change.Event, s.Historical, s.Current, s.Head
	if e.Version != 1 || !validID(e.ID) || !validFinalChangeRef(old) || !validFinalChangeRef(current) || s.Change.Journal != old.Journal {
		return ErrConflict
	}
	if e.EvaluationID != old.EvaluationID || e.BatchID != old.BatchID || e.LogicalClassID != old.LogicalClassID || e.EnrollmentID != old.EnrollmentID || e.StudentID != old.StudentID || e.Revision != old.Revision || e.ReviewRevision != old.ReviewRevision || e.CorrectionRevision != old.CorrectionRevision || e.SourceManifestSHA256 != old.SourceManifestSHA256 {
		return ErrConflict
	}
	if old.BatchID != current.BatchID || old.LogicalClassID != current.LogicalClassID || old.EnrollmentID != current.EnrollmentID || old.StudentID != current.StudentID || current.Revision < old.Revision || current.ReviewRevision < old.ReviewRevision || current.CorrectionRevision < old.CorrectionRevision {
		return ErrConflict
	}
	if current.EvaluationID == old.EvaluationID && (current != old || s.CurrentFinal != s.HistoricalFinal) || current.Revision == old.Revision && current.EvaluationID != old.EvaluationID {
		return ErrConflict
	}
	if head.EnrollmentID != current.EnrollmentID || head.EvaluationID != current.EvaluationID || head.EvaluationSHA256 != current.EvaluationSHA256 || head.Revision != current.Revision || head.ReviewRevision < current.ReviewRevision || head.ReviewRevision > 1<<53-1 {
		return ErrConflict
	}
	if !s.HistoricalFinal && !e.PendingReview || !s.CurrentFinal && !head.PendingReview || head.ReviewRevision > current.ReviewRevision && !head.PendingReview {
		return ErrConflict
	}
	if s.HistoricalFinal && !finalChangeStatus(old.Status) || s.CurrentFinal && !finalChangeStatus(current.Status) {
		return ErrConflict
	}
	return nil
}

func validFinalChangeRef(r FinalAttendanceRef) bool {
	for _, id := range []string{r.EvaluationID, r.BatchID, r.LogicalClassID, r.ClassID, r.EnrollmentID, r.StudentID, r.Journal.OperationID} {
		if !validID(id) {
			return false
		}
	}
	for _, digest := range []string{r.EvaluationSHA256, r.SourceManifestSHA256, r.Journal.IntentSHA256, r.Journal.ReceiptSHA256} {
		if !validDigest(digest) {
			return false
		}
	}
	return r.Revision > 0 && r.Revision <= 1<<53-1 && r.ClassRevision > 0 && r.ClassRevision <= 1<<53-1 && r.ReviewRevision <= 1<<53-1 && r.CorrectionRevision <= 1<<53-1 && r.Journal.SourceEpoch > 0 && r.PolicyVersion == PolicyVersion && r.AttendedMS >= 0 && r.TeachingMS >= r.AttendedMS && r.RequiredMS >= 0 && r.RequiredMS <= r.TeachingMS && (finalChangeStatus(r.Status) || r.Status == PendingReview)
}

func finalChangeStatus(s Status) bool {
	return s == Present || s == Absent || s == Excluded
}
