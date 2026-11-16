package scheduling

import (
	"context"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"reflect"
	"time"
)

type HostRepository interface {
	LoadHostCheck(context.Context, string) (HostCheck, error)
	RecordHostFacts(context.Context, string, live.HostFacts) error
}

type HostProvider interface {
	ReadHost(context.Context, string) (live.HostFacts, error)
}

type HostService struct {
	repository HostRepository
	provider   HostProvider
}

func NewHostService(repo HostRepository, provider HostProvider) *HostService {
	return &HostService{repository: repo, provider: provider}
}

func (s *HostService) Process(ctx context.Context, id string) error {
	if ctx == nil {
		return live.ErrValidation
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if s == nil || nilServiceDependency(s.repository) || nilServiceDependency(s.provider) {
		return live.ErrUnavailable
	}
	if !canonicalID(id) {
		return live.ErrValidation
	}
	w, err := s.repository.LoadHostCheck(ctx, id)
	if stop := serviceContext(ctx, err); stop != nil {
		return stop
	}
	if err != nil {
		return serviceError(err)
	}
	if !encodedWithinLimit(w) || w.OperationID != id || !canonicalID(w.HostID) || w.HostRevision == 0 || !validAuthority(w.Authority) || !serviceProviderID(w.ProviderAccountID) || !serviceProviderID(w.ProviderUserID) {
		return live.ErrRecovery
	}
	facts, providerErr := s.provider.ReadHost(ctx, w.ProviderUserID)
	facts.Capacity = copyServiceValue(facts.Capacity)
	facts.CloudRecording = copyServiceValue(facts.CloudRecording)
	facts.AutomaticCloudRecording = copyServiceValue(facts.AutomaticCloudRecording)
	facts.ParticipantNotice = copyServiceValue(facts.ParticipantNotice)
	facts.HostConfirmation = copyServiceValue(facts.HostConfirmation)
	facts.VoiceNotice = copyServiceValue(facts.VoiceNotice)
	if stop := serviceContext(ctx, providerErr); stop != nil {
		return stop
	}
	current, err := s.repository.LoadHostCheck(ctx, id)
	if stop := serviceContext(ctx, err); stop != nil {
		return stop
	}
	if err != nil {
		return serviceError(err)
	}
	if !reflect.DeepEqual(w, current) {
		return live.ErrConflict
	}
	if providerErr != nil {
		return serviceError(providerErr)
	}
	if facts.AccountID != w.ProviderAccountID || facts.UserID != w.ProviderUserID || !serviceEmail(facts.Email) || !freshEvidence(facts.ObservedAt, time.Now().UTC()) || (facts.Capacity != nil && (*facts.Capacity < 1 || *facts.Capacity > 2147483647)) {
		return live.ErrRecovery
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	err = s.repository.RecordHostFacts(ctx, id, facts)
	if stop := serviceContext(ctx, err); stop != nil {
		return stop
	}
	if err != nil {
		return serviceError(err)
	}
	return nil
}
