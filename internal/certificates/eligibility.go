// Package certificates determines eligibility only; it does not issue documents.
package certificates

type ClassState string

const (
	Held       ClassState = "held"
	Canceled   ClassState = "canceled"
	Scheduled  ClassState = "scheduled"
	Live       ClassState = "live"
	Unresolved ClassState = "unresolved"
)

type Attendance string

const (
	AttendancePresent Attendance = "present"
	AttendanceAbsent  Attendance = "absent"
	AttendancePending Attendance = "pending_review"
)

type Class struct {
	LogicalID  string
	State      ClassState
	Attendance Attendance
}
type Purchase struct{ StudentID, BatchID string }

// Classes use canonical logical IDs, shared by rescheduled replacements.
// Purchase is historical identity; current payment or content access is irrelevant.
type Batch struct {
	ID, StudentID string
	Purchase      Purchase
	Finalized     bool
	Classes       []Class
}

type Status string

const (
	Qualifying    Status = "qualifying"
	NotQualifying Status = "not_qualifying"
	Pending       Status = "pending"
)

type Result struct {
	Status                   Status
	Reason                   string
	Total, Present, Required int
}

func Evaluate(b Batch) Result {
	result := Result{Status: NotQualifying, Reason: "below_threshold"}
	held := make(map[string]Attendance)
	unresolved := false
	for _, class := range b.Classes {
		if class.LogicalID == "" {
			unresolved = true
			continue
		}
		switch class.State {
		case Canceled:
			continue
		case Held:
			outcome := class.Attendance
			if outcome != AttendancePresent && outcome != AttendanceAbsent {
				outcome = AttendancePending
			}
			if previous, exists := held[class.LogicalID]; exists && previous != outcome {
				outcome = AttendancePending
			}
			held[class.LogicalID] = outcome
		default:
			unresolved = true
		}
	}
	result.Total = len(held)
	for _, outcome := range held {
		if outcome == AttendancePresent {
			result.Present++
		}
		if outcome == AttendancePending {
			unresolved = true
		}
	}
	result.Required = (result.Total/100)*45 + ((result.Total%100)*45+99)/100
	if b.ID == "" || b.StudentID == "" || b.Purchase.BatchID != b.ID || b.Purchase.StudentID != b.StudentID {
		result.Reason = "no_historical_purchase"
		return result
	}
	if !b.Finalized || unresolved {
		result.Status = Pending
		result.Reason = "unfinalized_evidence"
		return result
	}
	if result.Total == 0 {
		result.Reason = "no_held_classes"
		return result
	}
	if result.Present >= result.Required {
		result.Status = Qualifying
		result.Reason = "attendance_threshold_met"
	}
	return result
}
