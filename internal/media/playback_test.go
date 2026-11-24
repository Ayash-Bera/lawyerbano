package media

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
)

type playbackRepositoryDouble struct {
	work                 PlaybackWork
	confirm              func(PlaybackWork) (PlaybackWork, error)
	reads, confirmations int
}

func (r *playbackRepositoryDouble) AuthorizePlayback(context.Context, identity.Session, string, PlaybackRequest) (PlaybackWork, error) {
	r.reads++
	return r.work, nil
}

func (r *playbackRepositoryDouble) ConfirmPlayback(_ context.Context, _ identity.Session, w PlaybackWork) (PlaybackWork, error) {
	r.confirmations++
	if r.confirm != nil {
		return r.confirm(w)
	}
	return w, nil
}

type playbackSignerFunc func(context.Context, string, time.Time) (SignedPlayback, error)

func (f playbackSignerFunc) Sign(ctx context.Context, uid string, expiry time.Time) (SignedPlayback, error) {
	return f(ctx, uid, expiry)
}

func playbackFixture() (identity.Session, PlaybackRequest, *playbackRepositoryDouble) {
	s := identity.Session{ID: operationID, Account: identity.Account{ID: recordingID, EmailVerified: true, ProfileComplete: true}, Generation: 1,
		Key: identity.Key{Issuer: "https://identity.example", Subject: "subject"}, PasswordResetBaseline: "baseline",
		AccessExpiresAt: observed.Add(time.Hour), AbsoluteExpiresAt: observed.Add(24 * time.Hour), IdleExpiresAt: observed.Add(time.Hour)}
	r := PlaybackRequest{ExpectedRevision: 2, PartID: partID, ExpectedGeneration: 3}
	w := PlaybackWork{RecordingID: recordingID, PartID: partID, SessionID: s.ID, UID: strings.Repeat("a", 32), Revision: 2, Generation: 3,
		VisibilityRevision: 4, Authority: live.Authority{AccountID: s.Account.ID, Issuer: "https://identity.example", Subject: "subject", PasswordReset: "baseline"},
		CheckedAt: observed, AccessExpiresAt: observed.Add(2 * time.Hour)}
	return s, r, &playbackRepositoryDouble{work: w}
}

func TestPlaybackRejectsCrossIdentityWorkBeforeSigning(t *testing.T) {
	for _, field := range []string{"issuer", "subject", "password_reset"} {
		t.Run(field, func(t *testing.T) {
			s, req, repo := playbackFixture()
			switch field {
			case "issuer":
				repo.work.Authority.Issuer = "https://foreign.example"
			case "subject":
				repo.work.Authority.Subject = "other"
			case "password_reset":
				repo.work.Authority.PasswordReset = "older"
			}
			calls := 0
			signer := playbackSignerFunc(func(_ context.Context, uid string, expiry time.Time) (SignedPlayback, error) {
				calls++
				return SignedPlayback{uid, "e30.e30.YQ", expiry}, nil
			})
			service, _ := NewPlaybackService(PlaybackConfig{true, "https://customer-example.cloudflarestream.com"}, repo, signer, func() time.Time { return observed })
			grant, err := service.Grant(context.Background(), s, recordingID, req)
			if err == nil || grant != (PlaybackGrant{}) || calls != 0 {
				t.Fatal("foreign identity reached signer")
			}
		})
	}
}

func TestPlaybackGrantCapsExpiryAndUsesCustomerIframe(t *testing.T) {
	for _, limit := range []string{"policy", "access", "session_access", "session_absolute", "session_idle"} {
		t.Run(limit, func(t *testing.T) {
			s, req, repo := playbackFixture()
			cap := observed.Add(73*time.Second + 123*time.Millisecond)
			switch limit {
			case "access":
				repo.work.AccessExpiresAt = cap
			case "session_access":
				s.AccessExpiresAt = cap
			case "session_absolute":
				s.AbsoluteExpiresAt = cap
			case "session_idle":
				s.IdleExpiresAt = cap
			default:
				cap = observed.Add(PlaybackLifetime)
			}
			called := 0
			signer := playbackSignerFunc(func(_ context.Context, uid string, expiry time.Time) (SignedPlayback, error) {
				called++
				if !expiry.Equal(cap) {
					t.Fatal("expiry did not honor earliest endpoint")
				}
				return SignedPlayback{UID: uid, Value: "e30.e30.YQ", ExpiresAt: expiry.Truncate(time.Second)}, nil
			})
			service, err := NewPlaybackService(PlaybackConfig{true, "https://customer-example.cloudflarestream.com"}, repo, signer, func() time.Time { return observed })
			if err != nil {
				t.Fatal(err)
			}
			grant, err := service.Grant(context.Background(), s, recordingID, req)
			if err != nil || called != 1 || repo.confirmations != 1 || grant.PlayerURL != "https://customer-example.cloudflarestream.com/e30.e30.YQ/iframe" || !grant.ExpiresAt.Equal(cap.Truncate(time.Second)) || !grant.RenewAfter.Before(grant.ExpiresAt) {
				t.Fatalf("grant unavailable or incorrectly bound: %v", err)
			}
		})
	}
}

func TestPlaybackDiscardsSignatureWhenConfirmationChanges(t *testing.T) {
	cases := map[string]func(*PlaybackWork){
		"generation": func(w *PlaybackWork) { w.Generation++ }, "visibility": func(w *PlaybackWork) { w.VisibilityRevision++ },
		"revision": func(w *PlaybackWork) { w.Revision++ }, "uid": func(w *PlaybackWork) { w.UID = strings.Repeat("b", 32) },
		"session": func(w *PlaybackWork) { w.SessionID = partID }, "authority": func(w *PlaybackWork) { w.Authority.PasswordReset = "changed" },
		"access_shrinks": func(w *PlaybackWork) { w.AccessExpiresAt = observed.Add(time.Minute) }, "stale_check": func(w *PlaybackWork) { w.CheckedAt = observed.Add(-time.Second) },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			s, req, repo := playbackFixture()
			repo.confirm = func(w PlaybackWork) (PlaybackWork, error) { change(&w); return w, nil }
			signer := playbackSignerFunc(func(_ context.Context, uid string, expiry time.Time) (SignedPlayback, error) {
				return SignedPlayback{uid, "e30.e30.YQ", expiry}, nil
			})
			service, _ := NewPlaybackService(PlaybackConfig{true, "https://customer-example.cloudflarestream.com"}, repo, signer, func() time.Time { return observed })
			grant, err := service.Grant(context.Background(), s, recordingID, req)
			if !errors.Is(err, ErrPlayback) || grant != (PlaybackGrant{}) || repo.confirmations != 1 {
				t.Fatal("stale signature escaped confirmation")
			}
		})
	}
}

func TestPlaybackConfirmationMustFollowSigning(t *testing.T) {
	for _, kind := range []string{"echo", "during_sign", "fresh", "later", "future", "rollback", "expired"} {
		t.Run(kind, func(t *testing.T) {
			s, req, repo := playbackFixture()
			clock := observed
			repo.confirm = func(w PlaybackWork) (PlaybackWork, error) {
				if w != repo.work {
					t.Fatal("confirmation lost the original authorization snapshot")
				}
				switch kind {
				case "during_sign":
					w.CheckedAt = observed.Add(2 * time.Second)
				case "fresh":
					w.CheckedAt = clock
				case "later":
					clock = clock.Add(time.Second)
					w.CheckedAt = clock
				case "future":
					w.CheckedAt = clock.Add(time.Second)
				}
				return w, nil
			}
			signer := playbackSignerFunc(func(_ context.Context, uid string, expiry time.Time) (SignedPlayback, error) {
				clock = observed.Add(5 * time.Second)
				if kind == "rollback" {
					clock = observed.Add(-time.Second)
				}
				if kind == "expired" {
					clock = expiry
				}
				return SignedPlayback{uid, "e30.e30.YQ", expiry}, nil
			})
			service, err := NewPlaybackService(PlaybackConfig{true, "https://customer-example.cloudflarestream.com"}, repo, signer, func() time.Time { return clock })
			if err != nil {
				t.Fatal(err)
			}
			grant, err := service.Grant(context.Background(), s, recordingID, req)
			if kind == "fresh" || kind == "later" {
				if err != nil || grant.PlayerURL == "" || !grant.ServerNow.Equal(clock) || repo.confirmations != 1 {
					t.Fatal("fresh unchanged authority was rejected")
				}
			} else if !errors.Is(err, ErrPlayback) || grant != (PlaybackGrant{}) {
				t.Fatal("confirmation did not follow signing")
			}
			if (kind == "rollback" || kind == "expired") && repo.confirmations != 0 {
				t.Fatal("invalid post-sign endpoint reached confirmation")
			}
		})
	}
}

func TestPlaybackCancellationAndDisabledServiceDoNotIssue(t *testing.T) {
	s, req, repo := playbackFixture()
	ctx, cancel := context.WithCancel(context.Background())
	signer := playbackSignerFunc(func(_ context.Context, uid string, expiry time.Time) (SignedPlayback, error) {
		cancel()
		return SignedPlayback{uid, "e30.e30.YQ", expiry}, nil
	})
	service, _ := NewPlaybackService(PlaybackConfig{false, "https://customer-example.cloudflarestream.com"}, repo, signer, func() time.Time { return observed })
	if _, err := service.Grant(ctx, s, recordingID, req); !errors.Is(err, ErrUnavailable) || repo.reads != 0 {
		t.Fatal("disabled playback performed work")
	}
	service.config.Available = true
	if grant, err := service.Grant(ctx, s, recordingID, req); !errors.Is(err, context.Canceled) || grant != (PlaybackGrant{}) || repo.confirmations != 0 {
		t.Fatal("canceled signing produced grant")
	}
}

func TestPlaybackRejectsUnsafeSignerOutput(t *testing.T) {
	for _, value := range []string{"", "https://example.test/a", "a/b.c.d", "e30.e30.YQ?download=1", "e30.e30.YQ/iframe", "e30.e30.YQ="} {
		s, req, repo := playbackFixture()
		signer := playbackSignerFunc(func(_ context.Context, uid string, expiry time.Time) (SignedPlayback, error) {
			return SignedPlayback{uid, value, expiry}, nil
		})
		service, _ := NewPlaybackService(PlaybackConfig{true, "https://customer-example.cloudflarestream.com"}, repo, signer, func() time.Time { return observed })
		if grant, err := service.Grant(context.Background(), s, recordingID, req); err == nil || grant != (PlaybackGrant{}) {
			t.Fatal("unsafe token reached URL")
		}
	}
}
