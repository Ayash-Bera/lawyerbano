package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMediaCompositionRemainsHeldWithoutRepository(t *testing.T) {
	router := New(Options{})
	for _, route := range []struct{ method, path string }{
		{"GET", "/v1/batches/00000000-0000-4000-8000-000000000001/recordings"},
		{"GET", "/v1/recordings/00000000-0000-4000-8000-000000000001"},
		{"POST", "/v1/recordings/00000000-0000-4000-8000-000000000001/playback-tokens"},
		{"GET", "/v1/staff/recordings"},
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(route.method, route.path, nil))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("uncomposed media route %s returned %d", route.path, w.Code)
		}
	}
}
