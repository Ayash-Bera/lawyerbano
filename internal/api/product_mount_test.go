package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestProductMountsWithoutDependencies(t *testing.T) {
	h := New(Options{})
	for _, path := range []string{"/v1/discussion-batches", "/v1/announcements", "/v1/staff/announcements", "/v1/staff/announcement-scopes?kind=batch", "/v1/coursework/batches", "/v1/materials/00000000-0000-4000-8000-000000000001", "/v1/uploads/00000000-0000-4000-8000-000000000001"} {
		t.Run(path, func(t *testing.T) {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
			if w.Code != http.StatusServiceUnavailable {
				t.Fatalf("unconfigured mounted workflow: %s status %d", path, w.Code)
			}
		})
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/capabilities", nil))
	var response struct {
		Data map[string]bool `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"discussions", "announcements", "coursework", "attachments"} {
		value, present := response.Data[key]
		if !present || value {
			t.Fatal("missing dependency advertised workflow", key, value, present)
		}
	}
}
