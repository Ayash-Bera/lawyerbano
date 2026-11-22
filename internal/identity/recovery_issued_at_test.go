package identity

import (
	"context"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
)

type recoveryIdentityRepository struct {
	*serviceRepository
	created                     int
	loginIssued, rotationIssued time.Time
	binding                     *ReauthenticationBinding
}

func (r *recoveryIdentityRepository) CreateSession(ctx context.Context, in LoginSession) (Session, error) {
	r.created++
	r.loginIssued = in.AccessIssuedAt
	r.binding = in.Reauthentication
	return r.serviceRepository.CreateSession(ctx, in)
}
func (r *recoveryIdentityRepository) FinishRotation(ctx context.Context, claim Rotation, in SessionTokens) (Session, error) {
	r.rotationIssued = in.AccessIssuedAt
	return r.serviceRepository.FinishRotation(ctx, claim, in)
}

func TestRecoveryCallbackIdentityBinding(t *testing.T) {
	for _, kind := range []string{"same", "subject", "issuer"} {
		t.Run(kind, func(t *testing.T) {
			s, base, p, _ := serviceFixture(t)
			r := &recoveryIdentityRepository{serviceRepository: base}
			s.repository = r
			start, err := s.Begin(context.Background(), "/account/security")
			if err != nil {
				t.Fatal(err)
			}
			u, _ := url.Parse(start.URL)
			binding := ReauthenticationBinding{SessionID: uuid.NewString(), Generation: 2, Key: p.tokens.Claims.Key}
			if kind == "subject" {
				binding.Key.Subject = "auth0|another"
			}
			if kind == "issuer" {
				binding.Key.Issuer = "https://another.example/"
			}
			base.tx.Reauthentication = &binding
			_, err = s.Complete(context.Background(), u.Query().Get("state"), start.BrowserToken, "code", "")
			if kind != "same" {
				if err == nil || r.created != 0 {
					t.Fatal("foreign identity reached session creation", r.created, err)
				}
			} else if err != nil || r.created != 1 || r.binding == nil || *r.binding != binding {
				t.Fatal("original binding not forwarded", r.created, err)
			}
			if base.tx != nil {
				t.Fatal("original transaction remained reusable")
			}
		})
	}
}

func TestRecoveryOriginalIssuedAtForwarded(t *testing.T) {
	s, base, p, _ := serviceFixture(t)
	r := &recoveryIdentityRepository{serviceRepository: base}
	s.repository = r
	want := p.tokens.Claims.IssuedAt
	start, err := s.Begin(context.Background(), "/account")
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(start.URL)
	if _, err = s.Complete(context.Background(), u.Query().Get("state"), start.BrowserToken, "code", ""); err != nil {
		t.Fatal(err)
	}
	if !r.loginIssued.Equal(want) {
		t.Fatal("login lost original token issue time")
	}
	s, base, p, _ = serviceFixture(t)
	r = &recoveryIdentityRepository{serviceRepository: base}
	s.repository = r
	want = p.tokens.Claims.IssuedAt
	if _, err = s.Refresh(context.Background(), "old-access", Proof{Origin: "https://app.example", CSRF: "csrf"}); err != nil {
		t.Fatal(err)
	}
	if !r.rotationIssued.Equal(want) {
		t.Fatal("rotation lost original token issue time")
	}
}
