package attendance

import "github.com/Ayash-Bera/lawyerbano/internal/live"

type CorrectionSource struct {
	EnrollmentID    string
	Change          CorrectionChange
	Source, Journal JournalRef
}

func correctionBelongs(source SourceManifestV1, c CorrectionSource) bool {
	found := false
	for _, enrollment := range source.Enrollments {
		found = found || enrollment.EnrollmentID == c.EnrollmentID
	}
	if !found || !validJournal(c.Source) || !validJournal(c.Journal) {
		return false
	}
	if c.Source == source.Class.Schedule || c.Source == source.Class.ScheduleResult {
		return true
	}
	if source.Class.Cancellation != nil && c.Source == *source.Class.Cancellation {
		return true
	}
	for _, t := range source.Teaching {
		if c.Source == t.Journal {
			return true
		}
	}
	for _, e := range source.Events {
		if c.Source == e.Journal {
			return true
		}
	}
	for _, b := range source.Bindings {
		if b.EnrollmentID == c.EnrollmentID && (c.Source == b.Request || c.Source == b.Result) {
			return true
		}
	}
	return false
}

func correctionTeaching(source SourceManifestV1, hold func(string)) ([]Interval, bool) {
	var teaching []Interval
	for _, c := range source.Corrections {
		if c.Change.Validate() != nil || !validID(c.EnrollmentID) {
			hold("correction_invalid")
			continue
		}
		if !correctionBelongs(source, c) {
			hold("correction_lineage_unavailable")
			continue
		}
		if c.Change.Kind == "teaching" {
			if _, ok := union(c.Change.Teaching); !ok || len(c.Change.Teaching) == 0 {
				hold("correction_boundary_conflict")
				continue
			}
			teaching = append([]Interval{}, c.Change.Teaching...)
		}
	}
	return teaching, teaching != nil
}

func correctedReportRows(source SourceManifestV1, pages []live.AttendanceReportPage, rows []live.AttendanceReportRow, hold func(string)) (SourceManifestV1, []live.AttendanceReportRow) {
	rows = append([]live.AttendanceReportRow{}, rows...)
	source.Connections = append([]ConnectionBindingRef{}, source.Connections...)
	for _, c := range source.Corrections {
		if c.Change.Validate() != nil || !validID(c.EnrollmentID) {
			hold("correction_invalid")
			continue
		}
		if c.Change.Kind != "participant_binding" {
			continue
		}
		if !correctionBelongs(source, c) {
			hold("correction_lineage_unavailable")
			continue
		}
		var binding *ParticipantBindingRef
		for i := range source.Bindings {
			b := &source.Bindings[i]
			if b.EnrollmentID == c.EnrollmentID {
				if binding != nil && binding.RegistrantID != b.RegistrantID {
					hold("correction_identity_ambiguous")
				}
				binding = b
			}
		}
		if binding == nil {
			hold("correction_registration_unavailable")
			continue
		}
		for _, target := range c.Change.Rows {
			if target.Page < 1 || target.Page > len(pages) || target.Row < 0 || target.Row >= len(pages[target.Page-1].Rows) {
				hold("correction_report_reference_invalid")
				continue
			}
			index := target.Row
			for _, p := range pages[:target.Page-1] {
				index += len(p.Rows)
			}
			if index >= len(rows) {
				hold("correction_report_reference_invalid")
				continue
			}
			r := &rows[index]
			if r.RegistrantID != "" && r.RegistrantID != binding.RegistrantID {
				hold("correction_identity_conflict")
				continue
			}
			r.RegistrantID = binding.RegistrantID
			joined, err := NormalizeTimestamp(r.JoinTime)
			if err != nil {
				hold("correction_boundary_conflict")
				continue
			}
			for _, receipt := range target.EventReceiptIDs {
				found := false
				for _, event := range source.Events {
					if event.Event.ReceiptID != receipt {
						continue
					}
					found = true
					e := event.Event
					if e.Participant == nil || e.Event != "meeting.participant_joined" && e.Event != "meeting.participant_left" {
						hold("correction_event_reference_invalid")
						continue
					}
					ref := ConnectionBindingRef{Occurrence: source.Class.Occurrence, EnrollmentID: c.EnrollmentID, RegistrantID: binding.RegistrantID, ReportID: r.ID, ReportUserID: r.UserID, EventUUID: e.Participant.UUID, EventConnectionID: e.Participant.ConnectionID, EventProviderUserID: e.Participant.ProviderUserID, JoinedMS: joined, Journal: c.Journal}
					duplicate := false
					for _, old := range source.Connections {
						if old == ref {
							duplicate = true
						}
					}
					if !duplicate {
						source.Connections = append(source.Connections, ref)
					}
				}
				if !found {
					hold("correction_event_reference_invalid")
				}
			}
		}
	}
	return source, rows
}
