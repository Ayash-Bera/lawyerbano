package identity

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/url"
	"reflect"
	"testing"

	"golang.org/x/oauth2"
)

type managedProvider struct {
	*serviceProvider
	address func(Authorization) (string, error)
}

func (p *managedProvider) AuthorizationURL(a Authorization) (string, error) { return p.address(a) }

func TestManagedSecurityOriginalTransaction(t *testing.T) {
	s, repo, p, now := serviceFixture(t)
	repo.session.ID = "8b7d8a83-1dc0-496b-bba0-2b074f2f5eb5"
	actual := &Auth0{config: ProviderConfig{Issuer: s.config.Issuer, ClientID: "client", Audience: "audience", RedirectURL: "https://api.example/auth/callback"}}
	s.provider = &managedProvider{serviceProvider: p, address: actual.AuthorizationURL}
	for i := 0; i < 2; i++ {
		original := repo.session
		exchanges := p.exchanges
		start, err := s.BeginSecurity(context.Background(), &original)
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(start.URL)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		if u.Scheme+"://"+u.Host+u.Path != "https://issuer.example/authorize" || q.Get("prompt") != "login" || q.Get("state") == "" || q.Get("nonce") == "" || q.Get("code_challenge_method") != "S256" {
			t.Fatalf("missing reauthentication binding")
		}
		if repo.tx == nil || repo.tx.ReturnPath != "/account/security" || repo.tx.StateHash != sha256.Sum256([]byte(q.Get("state"))) || repo.tx.BrowserHash != sha256.Sum256([]byte(start.BrowserToken)) || repo.tx.Nonce != q.Get("nonce") || q.Get("code_challenge") != oauth2.S256ChallengeFromVerifier(repo.tx.Verifier) || !start.ExpiresAt.Equal(now.Add(TransactionTTL)) {
			t.Fatal("transaction changed")
		}
		want := ReauthenticationBinding{SessionID: original.ID, Generation: original.Generation, Key: original.Key}
		if repo.tx.Reauthentication == nil || *repo.tx.Reauthentication != want {
			t.Fatal("original session binding was not persisted")
		}
		if repo.session.AccessHash != original.AccessHash || repo.session.Account.EmailVerified != original.Account.EmailVerified || p.exchanges != exchanges {
			t.Fatal("begin changed current session")
		}
		// The existing callback consumes the original transaction exactly once.
		result, err := s.Complete(context.Background(), q.Get("state"), start.BrowserToken, "code", "")
		if err != nil {
			t.Fatal(err)
		}
		if result.ReturnPath != "/account/security" {
			t.Fatal("return escaped fixed path")
		}
		if _, err := s.Complete(context.Background(), q.Get("state"), start.BrowserToken, "code", ""); !errors.Is(err, ErrTransaction) {
			t.Fatal("transaction replay accepted")
		}
	}
}

func TestManagedSecurityRejectsUntrustedAuthorizationURL(t *testing.T) {
	for _, value := range []string{"https://evil.example/authorize?state=a", "http://issuer.example/authorize?state=a", "https://issuer.example/other?state=a", "https://user@issuer.example/authorize?state=a", "https://issuer.example/%61uthorize?state=a", "https://issuer.example/authorize?state=a#fragment", "https://issuer.example/authorize?state=a&state=b", "https://issuer.example/authorize?state=%zz", "https://issuer.example/authorize?state=a"} {
		t.Run(value, func(t *testing.T) {
			s, _, p, _ := serviceFixture(t)
			s.provider = &managedProvider{serviceProvider: p, address: func(Authorization) (string, error) { return value, nil }}
			start, err := s.BeginSecurity(context.Background(), nil)
			if err == nil || start.URL != "" || start.BrowserToken != "" {
				t.Fatal("untrusted authorization accepted")
			}
		})
	}
}

func TestManagedSecurityCancellation(t *testing.T) {
	s, _, _, _ := serviceFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.BeginSecurity(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

type managedRepository struct {
	*serviceRepository
	created int
}

func (r *managedRepository) CreateSession(ctx context.Context, input LoginSession) (Session, error) {
	r.created++
	return r.serviceRepository.CreateSession(ctx, input)
}

func TestManagedSecurityRejectsChangedCallbackIdentity(t *testing.T) {
	for _, field := range []string{"subject", "issuer"} {
		t.Run(field, func(t *testing.T) {
			s, repo, p, _ := serviceFixture(t)
			repo.session.ID = "8b7d8a83-1dc0-496b-bba0-2b074f2f5eb5"
			original := repo.session
			tracked := &managedRepository{serviceRepository: repo}
			s.repository = tracked
			actual := &Auth0{config: ProviderConfig{Issuer: s.config.Issuer, ClientID: "client", Audience: "audience", RedirectURL: "https://api.example/auth/callback"}}
			s.provider = &managedProvider{serviceProvider: p, address: actual.AuthorizationURL}
			start, err := s.BeginSecurity(context.Background(), &original)
			if err != nil {
				t.Fatal(err)
			}
			address, err := url.Parse(start.URL)
			if err != nil {
				t.Fatal(err)
			}
			if field == "subject" {
				p.tokens.Claims.Key.Subject = "auth0|different"
			} else {
				p.tokens.Claims.Key.Issuer = "https://different.example/"
			}
			p.tokens.Profile.Key = p.tokens.Claims.Key
			p.tokens.AccessToken = "different-access"
			result, err := s.Complete(context.Background(), address.Query().Get("state"), start.BrowserToken, "code", "")
			if err == nil || result.AccessToken != "" || result.Session.ID != "" {
				t.Error("changed callback identity returned replacement credentials")
			}
			if tracked.created != 0 || !reflect.DeepEqual(repo.session, original) {
				t.Error("changed callback identity created or replaced a session")
			}
			if repo.tx != nil || p.exchanges != 1 {
				t.Error("callback did not consume the original transaction and exchange")
			}
			if _, err := s.Complete(context.Background(), address.Query().Get("state"), start.BrowserToken, "code", ""); !errors.Is(err, ErrTransaction) {
				t.Error("mismatched callback transaction replayed")
			}
		})
	}
}

func TestManagedSecuritySignedOut(t *testing.T) {
	s, repo, p, _ := serviceFixture(t)
	repo.session = Session{}
	actual := &Auth0{config: ProviderConfig{Issuer: s.config.Issuer, ClientID: "client", Audience: "audience", RedirectURL: "https://api.example/auth/callback"}}
	s.provider = &managedProvider{serviceProvider: p, address: actual.AuthorizationURL}
	start, err := s.BeginSecurity(context.Background(), nil)
	if err != nil || repo.tx == nil || repo.tx.Reauthentication != nil {
		t.Fatal("signed-out recovery did not preserve an unbound transaction", err)
	}
	address, err := url.Parse(start.URL)
	if err != nil {
		t.Fatal(err)
	}
	p.tokens.Claims.Key.Subject = "auth0|signed-out-choice"
	p.tokens.Profile.Key = p.tokens.Claims.Key
	result, err := s.Complete(context.Background(), address.Query().Get("state"), start.BrowserToken, "code", "")
	if err != nil || result.Session.Key != p.tokens.Claims.Key || result.ReturnPath != "/account/security" || repo.tx != nil {
		t.Fatal("signed-out recovery rejected validated identity", err)
	}
}

func TestManagedSecurityCopiesOriginalBinding(t *testing.T) {
	s, repo, p, _ := serviceFixture(t)
	actual := &Auth0{config: ProviderConfig{Issuer: s.config.Issuer, ClientID: "client", Audience: "audience", RedirectURL: "https://api.example/auth/callback"}}
	s.provider = &managedProvider{serviceProvider: p, address: actual.AuthorizationURL}
	original := repo.session
	original.ID = "8b7d8a83-1dc0-496b-bba0-2b074f2f5eb5"
	want := ReauthenticationBinding{SessionID: original.ID, Generation: original.Generation, Key: original.Key}
	if _, err := s.BeginSecurity(context.Background(), &original); err != nil {
		t.Fatal(err)
	}
	original.ID = "different-session"
	original.Generation++
	original.Key.Subject = "auth0|different"
	if repo.tx == nil || repo.tx.Reauthentication == nil || *repo.tx.Reauthentication != want {
		t.Fatal("caller mutation changed original transaction binding")
	}
}

func TestManagedSecurityRejectsInvalidOriginalBinding(t *testing.T) {
	for _, field := range []string{"session", "generation", "issuer", "subject"} {
		t.Run(field, func(t *testing.T) {
			s, repo, _, _ := serviceFixture(t)
			original := repo.session
			original.ID = "8b7d8a83-1dc0-496b-bba0-2b074f2f5eb5"
			switch field {
			case "session":
				original.ID = ""
			case "generation":
				original.Generation = 0
			case "issuer":
				original.Key.Issuer = "https://different.example/"
			case "subject":
				original.Key.Subject = ""
			}
			start, err := s.BeginSecurity(context.Background(), &original)
			if !errors.Is(err, ErrTransaction) || start.URL != "" || start.BrowserToken != "" || repo.tx != nil {
				t.Fatal("invalid original binding became a signed-out transaction", err)
			}
		})
	}
}
