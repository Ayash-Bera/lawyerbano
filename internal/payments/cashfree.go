package payments

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const CashfreeAPIVersion = "2026-01-01"

type CashfreeConfig struct {
	Enabled                                                                       bool
	ClientID, ClientSecret, MerchantAccountID, Environment, APIVersion, ReturnURL string
	Timeout                                                                       time.Duration
	MaxResponseBytes                                                              int64
}

type Cashfree struct {
	config   CashfreeConfig
	client   *http.Client
	baseURL  string
	merchant string
	requests chan struct{}
}

var cashfreeMerchant = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)

func NewCashfree(config CashfreeConfig, transport http.RoundTripper) (*Cashfree, error) {
	if !config.Enabled {
		return &Cashfree{}, nil
	}
	if config.Timeout == 0 {
		config.Timeout = 10 * time.Second
	}
	if config.MaxResponseBytes == 0 {
		config.MaxResponseBytes = 1 << 20
	}
	if !cashfreeHeader(config.ClientID) || !cashfreeHeader(config.ClientSecret) || !cashfreeMerchant.MatchString(config.MerchantAccountID) || config.APIVersion != CashfreeAPIVersion || config.Timeout <= 0 || config.Timeout > time.Minute || config.MaxResponseBytes < 1024 || config.MaxResponseBytes > 4<<20 {
		return nil, ErrInvalidProviderConfig
	}
	u, err := url.Parse(config.ReturnURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || strings.Count(config.ReturnURL, "{local_order_id}") != 1 || strings.ContainsAny(config.ReturnURL, "\r\n") || strings.Contains(u.Host, "{") {
		return nil, ErrInvalidProviderConfig
	}
	base := ""
	switch config.Environment {
	case "sandbox":
		base = "https://sandbox.cashfree.com/pg"
	case "production":
		base = "https://api.cashfree.com/pg"
	default:
		return nil, ErrInvalidProviderConfig
	}
	if transport == nil {
		transport = http.DefaultTransport
	}
	return &Cashfree{config: config, baseURL: base, merchant: "cashfree:" + config.MerchantAccountID + ":" + config.Environment + ":" + config.APIVersion, requests: make(chan struct{}, 1), client: &http.Client{Transport: transport, Timeout: config.Timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

func (p *Cashfree) call(ctx context.Context, method, path, key string, body any) ([]byte, int, error) {
	if !p.config.Enabled {
		return nil, 0, unsent(ErrProviderDisabled)
	}
	if ctx == nil {
		return nil, 0, unsent(ErrInvalidProviderRequest)
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, unsent(err)
	}
	mutation := method != http.MethodGet
	if mutation && !canonicalRefundUUID(key) {
		return nil, 0, unsent(ErrInvalidProviderRequest)
	}
	var raw []byte
	var err error
	if body != nil {
		raw, err = json.Marshal(body)
		if err != nil {
			return nil, 0, unsent(ErrInvalidProviderRequest)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, p.config.Timeout)
	defer cancel()
	select {
	case p.requests <- struct{}{}:
		defer func() { <-p.requests }()
	case <-ctx.Done():
		return nil, 0, unsent(ctx.Err())
	}
	req, err := http.NewRequestWithContext(ctx, method, p.baseURL+path, bytes.NewReader(raw))
	if err != nil {
		return nil, 0, unsent(ErrInvalidProviderRequest)
	}
	req.Header.Set("x-client-id", p.config.ClientID)
	req.Header.Set("x-client-secret", p.config.ClientSecret)
	req.Header.Set("x-api-version", p.config.APIVersion)
	req.Header.Set("Accept", "application/json")
	if mutation {
		req.Header.Set("x-idempotency-key", key)
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := p.client.Do(req)
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		cause := ErrInvalidProviderResponse
		if ctx.Err() != nil {
			cause = ctx.Err()
		}
		return nil, 0, &ProviderError{Kind: OutcomeUnknown, Cause: cause, RetryableRead: !mutation}
	}
	if resp.Body == nil {
		return nil, resp.StatusCode, responseError(resp.StatusCode, mutation, ErrInvalidProviderResponse)
	}
	raw, err = io.ReadAll(io.LimitReader(resp.Body, p.config.MaxResponseBytes+1))
	closeErr := resp.Body.Close()
	if err != nil || closeErr != nil || int64(len(raw)) > p.config.MaxResponseBytes {
		return nil, resp.StatusCode, responseError(resp.StatusCode, mutation, ErrInvalidProviderResponse)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		kind := OutcomeUnknown
		if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != 408 && resp.StatusCode != 409 && resp.StatusCode != 422 && resp.StatusCode != 429 {
			kind = Rejected
		}
		e := &ProviderError{Kind: kind, HTTPStatus: resp.StatusCode, Cause: ErrInvalidProviderResponse, RetryableRead: !mutation && (resp.StatusCode == 408 || resp.StatusCode == 429 || resp.StatusCode >= 500)}
		if obj, e2 := cashfreeObject(raw); e2 == nil {
			code := str(obj, "code")
			if len(code) <= 80 && identifier.MatchString(code) {
				e.Code = code
			}
		}
		return nil, resp.StatusCode, e
	}
	if (resp.StatusCode != http.StatusOK && (!mutation || resp.StatusCode != http.StatusCreated)) || resp.Header.Get("Content-Range") != "" || strings.Contains(strings.ToLower(resp.Header.Get("Link")), "next") {
		return nil, resp.StatusCode, responseError(resp.StatusCode, mutation, ErrInvalidProviderResponse)
	}
	return raw, resp.StatusCode, nil
}

func cashfreeNotFound(err error) bool {
	var e *ProviderError
	return errors.As(err, &e) && e.HTTPStatus == 404 && (e.Code == "order_not_found" || e.Code == "order_id_not_found")
}

func (p *Cashfree) VerifyCheckout(_, _, _ string) error {
	if !p.config.Enabled {
		return ErrProviderDisabled
	}
	return ErrInvalidSignature
}

func (p *Cashfree) FetchPayment(context.Context, string) (ProviderPayment, error) {
	return ProviderPayment{}, unsent(ErrInvalidProviderRequest)
}

func (p *Cashfree) ListPaymentRefunds(context.Context, string, PageQuery) (RefundPage, error) {
	return RefundPage{}, unsent(ErrInvalidProviderRequest)
}
