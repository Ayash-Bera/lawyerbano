package attendance

import (
	"github.com/Ayash-Bera/lawyerbano/internal/live"
)

// Cross-endpoint aliases require retained mapping evidence; equal strings alone do not establish them.
type ConnectionBindingRef struct {
	Occurrence                                         live.AttendanceOccurrence
	EnrollmentID, RegistrantID, ReportID, ReportUserID string
	EventUUID, EventConnectionID, EventProviderUserID  string
	JoinedMS                                           int64
	Journal                                            JournalRef
}

type reportConnectionKey struct {
	user   string
	joined int64
}
type reportConnection struct {
	id, registrant, status, breakout, failover string
	joined, left                               int64
}

func reportConnections(rows []live.AttendanceReportRow, hold func(string)) map[reportConnectionKey]reportConnection {
	connections := map[reportConnectionKey]reportConnection{}
	byUser := map[string]reportConnection{}
	for _, row := range rows {
		if row.BreakoutMeetingID != "" || row.FailoverJSON != "" && row.FailoverJSON != "false" {
			hold("room_semantics_unavailable")
		}
		start, e1 := NormalizeTimestamp(row.JoinTime)
		end, e2 := NormalizeTimestamp(row.LeaveTime)
		if e1 != nil || e2 != nil || end <= start {
			hold("participant_boundary_missing")
			continue
		}
		if row.Status != "in_meeting" && row.Status != "in_waiting_room" {
			hold("room_status_unknown")
		}
		value := reportConnection{id: row.ID, registrant: row.RegistrantID, status: row.Status, breakout: row.BreakoutMeetingID, failover: row.FailoverJSON, joined: start, left: end}
		if value.failover == "false" {
			value.failover = ""
		}
		if row.UserID != "" {
			if old, ok := byUser[row.UserID]; ok && old != value {
				hold("participant_boundary_conflict")
			}
			byUser[row.UserID] = value
			key := reportConnectionKey{row.UserID, start}
			if old, ok := connections[key]; ok && old != value {
				hold("participant_boundary_conflict")
			}
			connections[key] = value
		}
	}
	return connections
}

func reconcileConnections(source SourceManifestV1, rows []live.AttendanceReportRow, bindings map[string]string, hold func(string)) map[string][]Interval {
	c := source.Class
	connections := reportConnections(rows, hold)
	presence := map[string][]Interval{}
	if len(source.Connections) > MaxReportRows {
		hold("connection_inventory_limit")
		return presence
	}
	// Conflicts are checked before waiting-room and independently known owner exclusions.
	for _, row := range rows {
		if row.ID != "" && row.ID == c.Occurrence.OwnerID {
			if row.RegistrantID != "" {
				hold("staff_learner_identity_conflict")
			}
			continue
		}
		if row.Status == "in_waiting_room" {
			continue
		}
		if row.UserID == "" {
			hold("report_connection_unavailable")
			continue
		}
		enrollment, ok := bindings[row.RegistrantID]
		if !ok {
			hold("unresolved_participant_identity")
			continue
		}
		start, e1 := NormalizeTimestamp(row.JoinTime)
		end, e2 := NormalizeTimestamp(row.LeaveTime)
		if e1 != nil || e2 != nil || end <= start || row.Status != "in_meeting" {
			continue
		}
		presence[enrollment] = append(presence[enrollment], Interval{start, end})
	}
	for _, ref := range source.Connections {
		if ref.ReportID == c.Occurrence.OwnerID || ref.EventProviderUserID == c.Occurrence.OwnerID {
			hold("staff_learner_identity_conflict")
		}
		if !validJournal(ref.Journal) || ref.Occurrence != c.Occurrence || ref.ReportUserID == "" || ref.JoinedMS < 0 || ref.EventUUID == "" && ref.EventConnectionID == "" || bindings[ref.RegistrantID] != ref.EnrollmentID || ref.EnrollmentID == "" {
			hold("connection_lineage_unavailable")
			continue
		}
		row, ok := connections[reportConnectionKey{ref.ReportUserID, ref.JoinedMS}]
		if !ok || row.id != ref.ReportID || row.registrant != ref.RegistrantID || row.status != "in_meeting" {
			hold("connection_lineage_unavailable")
		}
	}
	for _, event := range source.Events {
		e := event.Event
		p := e.Participant
		if p == nil {
			continue
		}
		if p.ProviderUserID != "" && p.ProviderUserID == c.Occurrence.OwnerID {
			if p.RegistrantID != "" {
				hold("staff_learner_identity_conflict")
			}
			continue
		}
		enrollment, ok := bindings[p.RegistrantID]
		if !ok {
			hold("unresolved_event_identity")
			continue
		}
		var matched *reportConnection
		var matchedKey reportConnectionKey
		for _, ref := range source.Connections {
			if ref.Occurrence != c.Occurrence || ref.EnrollmentID != enrollment || ref.RegistrantID != p.RegistrantID || ref.EventUUID != p.UUID || ref.EventConnectionID != p.ConnectionID || ref.EventProviderUserID != p.ProviderUserID || !validJournal(ref.Journal) {
				continue
			}
			if p.JoinedAt != nil && ref.JoinedMS != p.JoinedAt.UnixMilli() {
				continue
			}
			key := reportConnectionKey{ref.ReportUserID, ref.JoinedMS}
			row, ok := connections[key]
			if !ok || row.id != ref.ReportID || row.registrant != p.RegistrantID || row.status != "in_meeting" {
				continue
			}
			if matched != nil && matchedKey != key {
				hold("ambiguous_connection_lineage")
			}
			copy := row
			matched = &copy
			matchedKey = key
		}
		if matched == nil {
			hold("connection_lineage_unavailable")
			continue
		}
		if p.JoinedAt != nil && p.JoinedAt.UnixMilli() != matched.joined || p.LeftAt != nil && p.LeftAt.UnixMilli() != matched.left {
			hold("event_report_conflict")
		}
		if e.Event == "meeting.participant_joined" && p.JoinedAt == nil || e.Event == "meeting.participant_left" && p.LeftAt == nil {
			hold("participant_boundary_missing")
		}
		if e.Event != "meeting.participant_joined" && e.Event != "meeting.participant_left" {
			hold("connection_event_unsupported")
		}
	}
	return presence
}
