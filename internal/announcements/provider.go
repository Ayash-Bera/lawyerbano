package announcements

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"html"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/discussions"
	onesignal "github.com/OneSignal/onesignal-go-api/v5"
)

type ProviderConfig struct {
	EmailAppID, EmailAPIKey string
	PushAppID, PushAPIKey   string
}

type Provider struct {
	config ProviderConfig
	client *onesignal.APIClient
}

func NewProvider(c ProviderConfig, transport http.RoundTripper) (*Provider, error) {
	if !discussions.ValidID(c.EmailAppID) || !discussions.ValidID(c.PushAppID) || c.EmailAPIKey == "" || c.PushAPIKey == "" {
		return nil, ErrDelivery
	}
	if transport == nil {
		transport = http.DefaultTransport
	}
	sdk := onesignal.NewConfiguration()
	sdk.HTTPClient = &http.Client{Timeout: 10 * time.Second, Transport: boundedTransport{transport}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &Provider{config: c, client: onesignal.NewAPIClient(sdk)}, nil
}

func (p *Provider) Binding() string {
	hash := sha256.Sum256([]byte("onesignal:v1:" + p.config.EmailAppID + ":" + p.config.PushAppID))
	return hex.EncodeToString(hash[:])
}

func (p *Provider) Send(ctx context.Context, in SendRequest) (string, error) {
	if p == nil || !discussions.ValidID(in.AccountID) || !discussions.ValidID(in.IdempotencyKey) ||
		!discussions.ValidText(in.Notice.Title, 160) || !discussions.ValidText(in.Notice.Body, 4000) || !ValidCategory(in.Notice.Category) {
		return "", ErrDelivery
	}
	app, key := p.config.EmailAppID, p.config.EmailAPIKey
	if in.Channel == "push" {
		app, key = p.config.PushAppID, p.config.PushAPIKey
	} else if in.Channel != "email" {
		return "", ErrDelivery
	}
	n := onesignal.NewNotification(app)
	n.SetIncludeAliases(map[string][]string{"external_id": {in.AccountID}})
	n.SetTargetChannel(in.Channel)
	n.SetIdempotencyKey(in.IdempotencyKey)
	if in.Channel == "email" {
		n.SetEmailSubject(in.Notice.Title)
		n.SetEmailBody("<p>" + strings.ReplaceAll(html.EscapeString(in.Notice.Body), "\n", "<br>") + "</p>")
	} else {
		n.SetIsAnyWeb(true)
		n.SetHeadings(onesignal.LanguageStringMap{En: &in.Notice.Title})
		n.SetContents(onesignal.LanguageStringMap{En: &in.Notice.Body})
	}
	ctx = context.WithValue(ctx, onesignal.RestApiKey, key)
	result, response, err := p.client.DefaultApi.CreateNotification(ctx).Notification(*n).Execute()
	if response != nil {
		defer response.Body.Close()
	}
	if err != nil || response == nil || response.StatusCode < 200 || response.StatusCode >= 300 ||
		!onesignal.IsMessageSent(result) || !discussions.ValidID(result.GetId()) || result.Errors != nil {
		delay := time.Minute
		if response != nil {
			raw := response.Header.Get("Retry-After")
			if seconds, e := strconv.ParseInt(raw, 10, 32); e == nil && seconds > 0 {
				delay = time.Duration(seconds) * time.Second
			} else if at, e := http.ParseTime(raw); e == nil && time.Until(at) > delay {
				delay = time.Until(at)
			}
		}
		return "", &RetryError{After: delay}
	}
	return result.GetId(), nil
}

type boundedTransport struct{ next http.RoundTripper }
type boundedBody struct {
	io.Reader
	io.Closer
}

func (t boundedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	response, err := t.next.RoundTrip(r)
	if err == nil && response != nil && response.Body != nil {
		response.Body = boundedBody{Reader: io.LimitReader(response.Body, 64<<10), Closer: response.Body}
	}
	return response, err
}
