package observability

import (
	"errors"
	"regexp"
	"time"
)

type Signal string
type Component string
type Runbook string

const (
	QueueAge           Signal    = "queue_age_seconds"
	QueueFailures      Signal    = "queue_failures"
	WorkerHeartbeat    Signal    = "worker_heartbeat"
	PaymentUncertainty Signal    = "payment_uncertainty"
	RefundUncertainty  Signal    = "refund_uncertainty"
	RecordingMissing   Signal    = "recording_missing"
	ScannerBacklog     Signal    = "scanner_backlog"
	AttendanceReview   Signal    = "attendance_review"
	PushFailures       Signal    = "push_failures"
	StorageUsed        Signal    = "storage_used_bytes"
	CostUsed           Signal    = "cost_used_minor"
	Platform           Component = "platform"
	Main               Component = "main"
	Scanner            Component = "scanner"
	Transcode          Component = "transcode"
	Push               Component = "push"
	Incident           Runbook   = "incident"
	Refund             Runbook   = "refund"
	Recovery           Runbook   = "recovery"
	Support            Runbook   = "support"
	Rights             Runbook   = "rights"
	MaxValue           int64     = 1<<53 - 1
	MaxObservations              = 14
)

var ErrInvalidObservation = errors.New("invalid operational observation")
var ErrInvalidRules = errors.New("invalid operational rules")
var referencePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

type Key struct {
	Signal    Signal    `json:"signal"`
	Component Component `json:"component"`
}

func Keys() []Key {
	return []Key{{QueueAge, Main}, {QueueFailures, Main}, {WorkerHeartbeat, Main}, {WorkerHeartbeat, Scanner}, {WorkerHeartbeat, Transcode}, {WorkerHeartbeat, Push}, {PaymentUncertainty, Platform}, {RefundUncertainty, Platform}, {RecordingMissing, Platform}, {ScannerBacklog, Platform}, {AttendanceReview, Platform}, {PushFailures, Platform}, {StorageUsed, Platform}, {CostUsed, Platform}}
}

func (k Key) Valid() bool {
	for _, candidate := range Keys() {
		if k == candidate {
			return true
		}
	}
	return false
}

type Observation struct {
	Key
	Value      int64     `json:"value"`
	ObservedAt time.Time `json:"observed_at"`
	Complete   bool      `json:"complete"`
}

func (o Observation) Validate() error {
	if !o.Key.Valid() || o.Value < 0 || o.Value > MaxValue || o.ObservedAt.IsZero() || o.ObservedAt.Year() < 2000 || o.ObservedAt.Year() > 9999 || (o.Signal == WorkerHeartbeat && o.Value != 1) {
		return ErrInvalidObservation
	}
	return nil
}

type Rule struct {
	Key
	Threshold     int64
	MaxAge        time.Duration
	ResponderRef  string
	EscalationRef string
	Runbook       Runbook
	Approved      bool
}

func (r Rule) routed() bool {
	return r.Approved && referencePattern.MatchString(r.ResponderRef) && referencePattern.MatchString(r.EscalationRef) && validRunbook(r.Runbook)
}

func validRunbook(r Runbook) bool {
	return r == Incident || r == Refund || r == Recovery || r == Support || r == Rights
}

func ValidateRules(rules []Rule) error {
	if len(rules) > MaxObservations {
		return ErrInvalidRules
	}
	seen := map[Key]bool{}
	for _, r := range rules {
		if !r.Key.Valid() || seen[r.Key] || r.Threshold < 0 || r.Threshold > MaxValue || r.MaxAge < time.Second || r.MaxAge > 24*time.Hour || (r.Signal == WorkerHeartbeat && (r.Threshold < 1 || r.Threshold > int64(r.MaxAge/time.Second))) {
			return ErrInvalidRules
		}
		seen[r.Key] = true
	}
	return nil
}

type Reading struct {
	Key
	Evidence      string     `json:"evidence"`
	Condition     string     `json:"condition"`
	Routing       string     `json:"routing"`
	Value         *int64     `json:"value,omitempty"`
	ObservedAt    *time.Time `json:"observed_at,omitempty"`
	AgeSeconds    *int64     `json:"age_seconds,omitempty"`
	Threshold     *int64     `json:"threshold,omitempty"`
	MaxAgeSeconds *int64     `json:"max_age_seconds,omitempty"`
	Runbook       Runbook    `json:"runbook,omitempty"`
}

type Snapshot struct {
	CheckedAt        time.Time `json:"checked_at"`
	AdvisoryOnly     bool      `json:"advisory_only"`
	ExternalDelivery string    `json:"external_delivery"`
	Signals          []Reading `json:"signals"`
}

// Evaluate never turns a diagnostic condition into domain authority or delivery evidence.
func Evaluate(now time.Time, observations []Observation, rules []Rule) (Snapshot, error) {
	if err := ValidateRules(rules); err != nil {
		return Snapshot{}, err
	}
	if now.IsZero() || len(observations) > MaxObservations {
		return Snapshot{}, ErrInvalidObservation
	}
	byKey := map[Key]Observation{}
	invalid := map[Key]bool{}
	for _, o := range observations {
		if !o.Key.Valid() {
			return Snapshot{}, ErrInvalidObservation
		}
		if _, exists := byKey[o.Key]; exists {
			invalid[o.Key] = true
		}
		if o.Validate() != nil || o.ObservedAt.After(now) {
			invalid[o.Key] = true
		}
		byKey[o.Key] = o
	}
	byRule := map[Key]Rule{}
	for _, r := range rules {
		byRule[r.Key] = r
	}
	out := Snapshot{CheckedAt: now.UTC(), AdvisoryOnly: true, ExternalDelivery: "not_configured", Signals: make([]Reading, 0, MaxObservations)}
	for _, key := range Keys() {
		row := Reading{Key: key, Evidence: "missing", Condition: "unknown", Routing: "unconfigured"}
		rule, configured := byRule[key]
		if configured {
			row.Threshold = &rule.Threshold
			seconds := int64(rule.MaxAge / time.Second)
			row.MaxAgeSeconds = &seconds
			if rule.routed() {
				row.Routing, row.Runbook = "configured", rule.Runbook
			}
		}
		o, exists := byKey[key]
		switch {
		case invalid[key]:
			row.Evidence = "invalid"
		case !exists:
		default:
			age := int64(now.Sub(o.ObservedAt) / time.Second)
			timestamp := o.ObservedAt.UTC()
			row.Value, row.ObservedAt, row.AgeSeconds = &o.Value, &timestamp, &age
			switch {
			case !o.Complete:
				row.Evidence = "incomplete"
			case !configured:
				row.Evidence = "unconfigured"
			case now.Sub(o.ObservedAt) > rule.MaxAge:
				row.Evidence = "stale"
			default:
				row.Evidence = "fresh"
			}
			if configured && o.Complete {
				value := o.Value
				if key.Signal == WorkerHeartbeat {
					value = age
				}
				if row.Evidence == "fresh" || key.Signal == WorkerHeartbeat {
					row.Condition = "below_threshold"
					if value >= rule.Threshold {
						row.Condition = "threshold_reached"
					}
				}
			}
		}
		out.Signals = append(out.Signals, row)
	}
	return out, nil
}
