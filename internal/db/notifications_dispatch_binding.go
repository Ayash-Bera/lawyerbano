package db

import (
	"github.com/Ayash-Bera/lawyerbano/internal/notifications"
	"github.com/google/uuid"
)

// Stored work is a projection of the original event, never a new recipient grant.
func notificationWorkBinding(w notificationWork, requested string) error {
	s := w.Source
	id, err := notifications.Identity(s.Kind, s.EventID, w.Account)
	if err != nil || id != requested || w.ID != id || !canonicalID(s.ResourceID) {
		return notifications.ErrUnavailable
	}
	sourceID := uuid.NewSHA1(uuid.NameSpaceOID, []byte("notification-source:v1:"+string(s.Kind)+":"+s.EventID)).String()
	if s.ID != sourceID || len(s.Hash) != 32 || s.Revision == 0 || s.At.IsZero() || w.CreatedAt.IsZero() ||
		w.ConsentEpoch <= 0 || w.PreferenceRevision == 0 || w.PreferenceRevision >= 1<<53 ||
		w.Generation < 0 || w.Failures < 0 || w.Failures > 5 || w.Holds < 0 || w.Holds > 24 {
		return notifications.ErrUnavailable
	}
	if s.Kind == notifications.PurchaseEffect {
		event := uuid.NewSHA1(uuid.NameSpaceOID, []byte("purchase:"+s.ResourceID+":purchase_notification")).String()
		if s.EventID != event || !canonicalID(s.OperationID) || s.Category != notifications.Operational || s.Revision != 1 {
			return notifications.ErrUnavailable
		}
	} else if s.OperationID != "" || s.Category != notifications.Operational && s.Category != notifications.Promotional && s.Category != "unclassified" {
		return notifications.ErrUnavailable
	}
	if !notificationPublicationRetained(w) {
		return notifications.ErrUnavailable
	}
	if w.State != "pending" && w.Generation == 0 {
		return notifications.ErrUnavailable
	}
	valid := false
	switch w.State {
	case "pending":
		valid = w.Reason == ""
	case "in_app_stored":
		valid = w.Reason == "" && s.Category != "unclassified"
	case "suppressed":
		valid = s.Category == notifications.Promotional && (w.Reason == "opted_out" || w.Reason == "consent_epoch" || w.Reason == "frequency_cap")
	case "held":
		switch w.Reason {
		case "unclassified":
			valid = s.Category == "unclassified"
		case "source_unavailable", "recipient_unavailable", "recovery", "binding_mismatch", "technical_failure":
			valid = true
		}
	case "failed_unresolved":
		valid = w.Reason == "retry_exhausted" || w.Reason == "hold_exhausted" || w.Reason == "invalid_contract"
	}
	if !valid {
		return notifications.ErrUnavailable
	}
	return nil
}

// Announcement work retains the source publication event. Purchase work retains a null publication ref.
func notificationPublicationRetained(w notificationWork) bool {
	if w.Source.Kind == notifications.PurchaseEffect {
		return w.PublicationEventID == nil
	}
	return w.PublicationEventID != nil && canonicalID(*w.PublicationEventID) && *w.PublicationEventID == w.Source.EventID
}
