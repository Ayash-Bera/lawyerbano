package media

import (
	"context"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
)

const (
	EncodeQueue            = "live_media_encode"
	EncodePolicy           = "private-encode-v1"
	EncodeEpisodeLifetime  = 24 * time.Hour
	EncodeStepLifetime     = 15 * time.Minute
	EncodeDeliveryLifetime = 120 * time.Second
	EncodeLeaseLifetime    = 130 * time.Second
	EncodeMaximumDelivery  = 5
)

type EncodeAction string

const (
	EncodeCapacity     EncodeAction = "capacity"
	EncodeCopy         EncodeAction = "copy"
	EncodeResolveCopy  EncodeAction = "resolve_copy"
	EncodePoll         EncodeAction = "poll"
	EncodePrepareProbe EncodeAction = "prepare_probe"
	EncodeDecode       EncodeAction = "decode"
	EncodePublish      EncodeAction = "publish"
)

// References require repository readback; their shape alone grants no authority.
type SourceVerificationReference struct {
	TaskID, ResultOperationID, ResultSHA256 string
	WriteOperationID, WriteReceiptSHA256    string
}

type EncodeEpisode struct {
	Version               int
	ID, AccountID, Policy string
	CopyOperationID       string
	Source                SourceVerificationReference
	Binding               Binding
	RecoveryEpoch         uint64
	AdmittedAt, Deadline  time.Time
}

type EncodeStep struct {
	Version                      int
	ID, EpisodeID                string
	ParentID, ParentResultSHA256 string
	RequestSHA256                string
	Action                       EncodeAction
	Ordinal                      int
	StartedAt, Deadline          time.Time
}

// The repository must match every field against the original current lease.
type EncodePermit struct {
	StepID, EpisodeID, RequestSHA256 string
	CopyOperationID                  string
	Message                          jobs.Message
	Generation, RecoveryEpoch        uint64
	Action                           EncodeAction
	AcquiredAt, ExpiresAt            time.Time
	LeaseExpiresAt                   time.Time
}

type EncodeDeliveryRepository interface {
	OriginalDeadline(context.Context, jobs.Message) (time.Time, error)
	AcquireEncode(context.Context, jobs.Message) (EncodeEpisode, EncodeStep, EncodePermit, error)
	RecheckEncode(context.Context, EncodePermit) error
	CompleteEncode(context.Context, EncodePermit) error
}

func EncodePollOffsets() []time.Duration {
	return []time.Duration{0, 15 * time.Second, 45 * time.Second, 2 * time.Minute, 5 * time.Minute, 15 * time.Minute,
		30 * time.Minute, time.Hour, 2 * time.Hour, 4 * time.Hour, 8 * time.Hour, 12 * time.Hour, 23 * time.Hour}
}

func ValidateEncodeEpisode(e EncodeEpisode) error {
	s := e.Source
	if e.Version != 1 || !canonicalID(e.ID) || !canonicalID(e.CopyOperationID) || !identifier(e.AccountID, 256) || e.Policy != EncodePolicy || !validBinding(e.Binding) ||
		!revision(e.RecoveryEpoch) || !canonicalID(s.TaskID) || !canonicalID(s.ResultOperationID) || !hexString(s.ResultSHA256, 64) ||
		!canonicalID(s.WriteOperationID) || !hexString(s.WriteReceiptSHA256, 64) || !timestamp(e.AdmittedAt) || !timestamp(e.Deadline) ||
		!e.Deadline.Equal(e.AdmittedAt.Add(EncodeEpisodeLifetime)) {
		return ErrValidation
	}
	return nil
}

func ValidateEncodeStep(e EncodeEpisode, s EncodeStep) error {
	if ValidateEncodeEpisode(e) != nil || s.Version != 1 || !canonicalID(s.ID) || s.EpisodeID != e.ID || !hexString(s.RequestSHA256, 64) ||
		!encodeAction(s.Action) || !timestamp(s.StartedAt) || !timestamp(s.Deadline) || s.StartedAt.Before(e.AdmittedAt) ||
		!s.StartedAt.Before(e.Deadline) || !s.Deadline.Equal(encodeEarlier(s.StartedAt.Add(EncodeStepLifetime), e.Deadline)) ||
		!canonicalID(s.ParentID) || !hexString(s.ParentResultSHA256, 64) {
		return ErrValidation
	}
	if s.Action == EncodeCapacity && (s.ParentID != e.Source.TaskID || s.ParentResultSHA256 != e.Source.ResultSHA256) {
		return ErrValidation
	}
	if s.Action == EncodePoll {
		offsets := EncodePollOffsets()
		if s.Ordinal < 0 || s.Ordinal >= len(offsets) || !s.StartedAt.Equal(e.AdmittedAt.Add(offsets[s.Ordinal])) {
			return ErrValidation
		}
	} else if s.Ordinal != 0 {
		return ErrValidation
	}
	return nil
}

func ValidateEncodePermit(e EncodeEpisode, s EncodeStep, p EncodePermit, message jobs.Message, now time.Time) error {
	if ValidateEncodeStep(e, s) != nil || !timestamp(now) || p.Message != message || message.ID <= 0 || message.ReadCount < 1 ||
		message.ReadCount > EncodeMaximumDelivery || message.Kind != EncodeQueue || message.OperationKey != s.ID ||
		p.StepID != s.ID || p.EpisodeID != e.ID || p.CopyOperationID != e.CopyOperationID || p.RequestSHA256 != s.RequestSHA256 || p.Action != s.Action ||
		p.Generation != e.Binding.Generation || p.RecoveryEpoch != e.RecoveryEpoch || !timestamp(p.AcquiredAt) ||
		p.AcquiredAt.Before(s.StartedAt) || p.AcquiredAt.After(now) || !timestamp(p.ExpiresAt) ||
		!p.ExpiresAt.Equal(encodeEarlier(p.AcquiredAt.Add(EncodeDeliveryLifetime), s.Deadline)) || !now.Before(p.ExpiresAt) ||
		!p.LeaseExpiresAt.Equal(encodeEarlier(p.AcquiredAt.Add(EncodeLeaseLifetime), s.Deadline)) || !now.Before(p.LeaseExpiresAt) {
		return ErrConflict
	}
	return nil
}

func encodeAction(a EncodeAction) bool {
	switch a {
	case EncodeCapacity, EncodeCopy, EncodeResolveCopy, EncodePoll, EncodePrepareProbe, EncodeDecode, EncodePublish:
		return true
	default:
		return false
	}
}

func encodeEarlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
