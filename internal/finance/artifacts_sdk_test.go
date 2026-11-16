package finance

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
)

type artifactTransport struct {
	target *url.URL
	base   http.RoundTripper
}

func (x artifactTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" || !strings.HasSuffix(r.URL.Host, ".r2.cloudflarestorage.com") {
		return nil, errors.New("unexpected origin")
	}
	clone := r.Clone(r.Context())
	address := *r.URL
	address.Scheme = x.target.Scheme
	address.Host = x.target.Host
	clone.URL = &address
	clone.Host = address.Host
	return x.base.RoundTrip(clone)
}
func TestArtifactRealSDKConditionalWriteAndNoMutationRetry(t *testing.T) {
	var mu sync.Mutex
	var stored []byte
	puts, gets := 0, 0
	fixture := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("Authorization") == "" {
			t.Error("unsigned storage request")
			w.WriteHeader(401)
			return
		}
		switch r.Method {
		case "PUT":
			puts++
			if r.Header.Get("If-None-Match") != "*" {
				t.Error("unconditional write")
			}
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			if stored == nil {
				stored = body
			}
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(503)
			io.WriteString(w, "<Error><Code>ServiceUnavailable</Code><Message>lost response fixture</Message></Error>")
		case "GET":
			gets++
			w.Write(stored)
		default:
			t.Errorf("unexpected method %s", r.Method)
			w.WriteHeader(405)
		}
	}))
	defer fixture.Close()
	u, _ := url.Parse(fixture.URL)
	s, err := NewArtifacts(ArtifactConfig{AccountID: strings.Repeat("a", 32), AccessKeyID: "fixture", SecretAccessKey: "fixture-secret", Bucket: "private-test"}, artifactTransport{u, fixture.Client().Transport})
	if err != nil {
		t.Fatal(err)
	}
	b := []byte("%PDF-1.7\nfixture")
	a, err := s.Put(context.Background(), "finance/documents/"+uuid.NewString()+".pdf", b)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(context.Background(), a)
	mu.Lock()
	defer mu.Unlock()
	if err != nil || !bytes.Equal(got, b) || puts != 1 || gets != 2 {
		t.Fatal(err, puts, gets, string(got))
	}
}
