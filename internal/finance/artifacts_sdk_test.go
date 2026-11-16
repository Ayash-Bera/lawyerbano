package finance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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

type artifactResponseFunc func(*http.Request) (*http.Response, error)

func (f artifactResponseFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type measuredArtifactBody struct {
	io.Reader
	reads, closes int
	closeErr      error
}

func (b *measuredArtifactBody) Read(p []byte) (int, error) {
	n, e := b.Reader.Read(p)
	b.reads += n
	return n, e
}
func (b *measuredArtifactBody) Close() error { b.closes++; return b.closeErr }

func TestArtifactSDKBoundsEveryResponseAndHidesDiagnostics(t *testing.T) {
	for _, oversized := range []bool{false, true} {
		t.Run(map[bool]string{false: "private diagnostic", true: "oversized diagnostic"}[oversized], func(t *testing.T) {
			marker := "private-object-diagnostic"
			message := marker
			if oversized {
				message += strings.Repeat("x", 256<<10)
			}
			var bodies []*measuredArtifactBody
			puts, gets := 0, 0
			tr := artifactResponseFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method == "PUT" {
					puts++
					if r.Header.Get("If-None-Match") != "*" {
						t.Error("unconditional write")
					}
				} else {
					gets++
				}
				b := &measuredArtifactBody{Reader: strings.NewReader("<Error><Code>Unavailable</Code><Message>" + message + "</Message></Error>")}
				bodies = append(bodies, b)
				return &http.Response{StatusCode: 503, Header: http.Header{"Content-Type": []string{"application/xml"}}, Body: b, Request: r}, nil
			})
			s, err := NewArtifacts(ArtifactConfig{AccountID: strings.Repeat("a", 32), AccessKeyID: "fixture", SecretAccessKey: "fixture", Bucket: "private-test"}, tr)
			if err != nil {
				t.Fatal(err)
			}
			v, err := s.Put(context.Background(), "finance/documents/"+uuid.NewString()+".pdf", []byte("body"))
			if v != (Artifact{}) || !errors.Is(err, ErrArtifactUnavailable) || puts != 1 || gets != 1 {
				t.Fatal(v, err, puts, gets)
			}
			for _, b := range bodies {
				if b.closes != 1 || oversized && b.reads > 64<<10+1 {
					t.Fatal("unbounded/unclosed SDK body", b.reads, b.closes)
				}
			}
			assertArtifactErrorPrivate(t, err, marker)
		})
	}
}

type artifactReadError struct{ marker string }

func (e artifactReadError) Read([]byte) (int, error) { return 0, errors.New(e.marker) }
func TestArtifactSDKReadCloseErrorsRemainPrivate(t *testing.T) {
	for _, closeFailure := range []bool{false, true} {
		marker := "private-read-close-marker"
		b := &measuredArtifactBody{Reader: artifactReadError{marker}}
		if closeFailure {
			b.Reader = strings.NewReader("body")
			b.closeErr = errors.New(marker)
		}
		s, err := NewArtifacts(ArtifactConfig{AccountID: strings.Repeat("a", 32), AccessKeyID: "fixture", SecretAccessKey: "fixture", Bucket: "private-test"}, artifactResponseFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: b, Request: r}, nil
		}))
		if err != nil {
			t.Fatal(err)
		}
		h := sha256.Sum256([]byte("body"))
		got, err := s.Get(context.Background(), Artifact{ObjectKey: "finance/documents/" + uuid.NewString() + ".pdf", SHA256: hex.EncodeToString(h[:]), Size: 4})
		if len(got) != 0 || !errors.Is(err, ErrArtifactUnavailable) || b.closes != 1 {
			t.Fatal(got, err, b.closes)
		}
		assertArtifactErrorPrivate(t, err, marker)
	}
}
func assertArtifactErrorPrivate(t *testing.T, err error, marker string) {
	t.Helper()
	if err == nil {
		t.Fatal("missing error")
	}
	if strings.Contains(err.Error(), marker) {
		t.Fatal("private diagnostic escaped")
	}
	if e, ok := err.(interface{ Unwrap() []error }); ok {
		for _, v := range e.Unwrap() {
			assertArtifactErrorPrivate(t, v, marker)
		}
	} else if v := errors.Unwrap(err); v != nil {
		assertArtifactErrorPrivate(t, v, marker)
	}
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
