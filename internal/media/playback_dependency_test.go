package media

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestPlaybackConstructorRejectsMissingDependencies(t *testing.T) {
	session, request, repository := playbackFixture()
	calls := 0
	signer := playbackSignerFunc(func(_ context.Context, uid string, expires time.Time) (SignedPlayback, error) {
		calls++
		return SignedPlayback{UID: uid, Value: "e30.e30.YQ", ExpiresAt: expires.Truncate(time.Second)}, nil
	})
	config := PlaybackConfig{Available: true, CustomerOrigin: "https://customer-example.cloudflarestream.com"}
	clock := func() time.Time { return observed }
	var nilRepository *playbackRepositoryDouble
	var nilSigner playbackSignerFunc
	for _, tc := range []struct {
		name       string
		repository PlaybackRepository
		signer     PlaybackSigner
	}{
		{"nil-repository", nil, signer},
		{"typed-nil-repository", nilRepository, signer},
		{"nil-signer", repository, nil},
		{"typed-nil-signer", repository, nilSigner},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service, err := NewPlaybackService(config, tc.repository, tc.signer, clock)
			if !errors.Is(err, ErrValidation) || service != nil || calls != 0 || repository.reads != 0 || repository.confirmations != 0 {
				t.Fatal("missing dependency escaped construction")
			}
		})
	}
	service, err := NewPlaybackService(config, repository, signer, clock)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := service.Grant(context.Background(), session, recordingID, request)
	if err != nil || calls != 1 || repository.reads != 1 || repository.confirmations != 1 || grant.PlayerURL != config.CustomerOrigin+"/e30.e30.YQ/iframe" {
		t.Fatal("valid dependencies no longer complete signing and confirmation")
	}
}
