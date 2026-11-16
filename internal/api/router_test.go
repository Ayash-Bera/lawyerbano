package api

import (
	"context"
	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type batchCatalog struct{}

func (batchCatalog) List(context.Context, catalog.Query) (catalog.Page, error) {
	return catalog.Page{}, nil
}
func (batchCatalog) Find(context.Context, string) (catalog.Course, error) {
	return catalog.Course{}, catalog.ErrNotFound
}
func (batchCatalog) FindBatch(context.Context, string) (catalog.BatchOffer, error) {
	return catalog.BatchOffer{Course: catalog.CourseSummary{ID: "course", Slug: "law", Title: "Law"}, Batch: catalog.Batch{ID: "a85d9161-56ac-48e4-9928-9092d31dcf9a"}}, nil
}
func TestPublicBatchLookup(t *testing.T) {
	h := New(Options{Catalog: batchCatalog{}})
	for _, tc := range []struct {
		path   string
		status int
	}{{"a85d9161-56ac-48e4-9928-9092d31dcf9a", 200}, {"A85D9161-56AC-48E4-9928-9092D31DCF9A", 404}, {"00000000-0000-0000-0000-000000000000", 404}} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/v1/batches/"+tc.path, nil))
		if w.Code != tc.status {
			t.Fatalf("%s: %d %s", tc.path, w.Code, w.Body.String())
		}
	}
}

func TestPublicMutationBoundaryAndPrivateDenial(t *testing.T) {
	h := New(Options{Origins: []string{"http://127.0.0.1:3104"}, Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)), Ready: func(context.Context) error { return nil }})
	for _, tc := range []struct {
		name, method, path, origin, content, body string
		status                                    int
	}{
		{"private", "GET", "/v1/me", "", "", "", 503},
		{"checkout", "POST", "/v1/checkouts", "http://127.0.0.1:3104", "application/json", "{}", 503},
		{"missing origin", "POST", "/v1/callback-requests", "", "application/json", "{}", 403},
		{"bad origin", "POST", "/v1/callback-requests", "https://attacker.example", "application/json", "{}", 403},
		{"wrong media", "POST", "/v1/callback-requests", "http://127.0.0.1:3104", "text/plain", "{}", 415},
		{"unknown field", "POST", "/v1/callback-requests", "http://127.0.0.1:3104", "application/json", `{"admin":true}`, 422},
		{"too large", "POST", "/v1/callback-requests", "http://127.0.0.1:3104", "application/json", `{"message":"` + strings.Repeat("a", 17000) + `"}`, 413},
		{"trailing json", "POST", "/v1/callback-requests", "http://127.0.0.1:3104", "application/json", "{} {}", 422},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			r.Header.Set("Origin", tc.origin)
			r.Header.Set("Content-Type", tc.content)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("status %d: %s", w.Code, w.Body.String())
			}
			if !strings.Contains(w.Body.String(), `"request_id"`) || !strings.Contains(w.Body.String(), `"error"`) {
				t.Fatal("missing envelope")
			}
			if w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("private cache permitted")
			}
		})
	}
	r := httptest.NewRequest(http.MethodOptions, "/v1/callback-requests", nil)
	r.Header.Set("Origin", "http://127.0.0.1:3104")
	r.Header.Set("Access-Control-Request-Method", "POST")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 204 || w.Header().Get("Access-Control-Allow-Origin") != "http://127.0.0.1:3104" {
		t.Fatal("preflight denied")
	}
}
