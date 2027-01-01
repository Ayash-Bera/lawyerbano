package db_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
)

func TestAssessmentPreviewDocumentsSurviveResponseDeadline(t *testing.T) {
	release := make(chan struct{})
	var calls atomic.Int32
	control := newPreviewDocumentControl(context.Background(), 5*time.Second, func(ctx context.Context, name, delivery string) ([]assessments.Invoice, error) {
		calls.Add(1)
		select {
		case <-release:
			return []assessments.Invoice{{ID: "original-fixture-invoice", Status: "ready", DeliveryState: delivery}}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	t.Cleanup(control.close)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		control.serve(w, r, strings.TrimPrefix(r.URL.Path, "/"))
	}))
	server.Config.WriteTimeout = 100 * time.Millisecond
	server.Start()
	t.Cleanup(server.Close)
	client := server.Client()
	client.Timeout = time.Second
	request := func(method, name, body string, status int) previewDocumentResult {
		t.Helper()
		r, err := http.NewRequest(method, server.URL+"/"+name, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(r)
		if err != nil {
			t.Fatal("fixture response lost while document work is pending", err)
		}
		defer response.Body.Close()
		if response.StatusCode != status {
			t.Fatalf("control status %d, want %d", response.StatusCode, status)
		}
		var result previewDocumentResult
		if status == 200 || status == 202 {
			if err = json.NewDecoder(response.Body).Decode(&result); err != nil {
				t.Fatal(err)
			}
		}
		return result
	}
	request("GET", "resources", "", 404)
	if result := request("POST", "resources", `{"delivery":"sent"}`, 202); result.State != "pending" {
		t.Fatal("initial state", result)
	}
	// The start request has ended; processing must survive its response deadline.
	time.Sleep(150 * time.Millisecond)
	if result := request("GET", "resources", "", 200); result.State != "pending" {
		t.Fatal("pending operation unavailable after response deadline", result)
	}
	request("POST", "resources", `{"delivery":"sent"}`, 202)
	request("POST", "resources", `{"delivery":"failed"}`, 409)
	request("POST", "pending_refund", `{"delivery":"sent"}`, 409)
	if calls.Load() != 1 {
		t.Fatal("duplicate document worker", calls.Load())
	}
	close(release)
	deadline := time.Now().Add(time.Second)
	for {
		result := request("GET", "resources", "", 200)
		if result.State == "complete" {
			if len(result.Invoices) != 1 || result.Invoices[0].DeliveryState != "sent" {
				t.Fatal("completed invoice snapshot", result)
			}
			break
		}
		if result.State != "pending" || time.Now().After(deadline) {
			t.Fatal("operation did not complete", result)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestAssessmentPreviewDocumentsCancelAndRetry(t *testing.T) {
	for _, shutdown := range []bool{false, true} {
		name := "deadline"
		if shutdown {
			name = "shutdown"
		}
		t.Run(name, func(t *testing.T) {
			finished := make(chan struct{}, 2)
			timeout := 20 * time.Millisecond
			if shutdown {
				timeout = time.Minute
			}
			control := newPreviewDocumentControl(context.Background(), timeout, func(ctx context.Context, _, _ string) ([]assessments.Invoice, error) {
				<-ctx.Done()
				finished <- struct{}{}
				return nil, ctx.Err()
			})
			t.Cleanup(control.close)
			start := func() int {
				w := httptest.NewRecorder()
				control.serve(w, httptest.NewRequest("POST", "/", strings.NewReader(`{"delivery":"sent"}`)), "resources")
				return w.Code
			}
			if start() != 202 {
				t.Fatal("start rejected")
			}
			if shutdown {
				control.close()
			}
			select {
			case <-finished:
			case <-time.After(time.Second):
				t.Fatal("worker did not stop on cancellation")
			}
			if shutdown {
				if start() != 503 {
					t.Fatal("worker restarted after shutdown")
				}
				return
			}
			deadline := time.Now().Add(time.Second)
			for {
				w := httptest.NewRecorder()
				control.serve(w, httptest.NewRequest("GET", "/", nil), "resources")
				var result previewDocumentResult
				if json.Unmarshal(w.Body.Bytes(), &result) != nil {
					t.Fatal("invalid result")
				}
				if result.State == "failed" {
					if result.ErrorStage != "deadline" {
						t.Fatal("missing deadline diagnosis", result)
					}
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("deadline not recorded")
				}
				time.Sleep(time.Millisecond)
			}
			if start() != 202 {
				t.Fatal("explicit retry rejected after bounded failure")
			}
		})
	}
}

func TestAssessmentPreviewDocumentsFailureStage(t *testing.T) {
	control := newPreviewDocumentControl(t.Context(), time.Second, func(context.Context, string, string) ([]assessments.Invoice, error) {
		return nil, &previewDocumentFailure{"render", errors.New("private diagnostic detail")}
	})
	t.Cleanup(control.close)
	w := httptest.NewRecorder()
	control.serve(w, httptest.NewRequest("POST", "/", strings.NewReader(`{"delivery":"sent"}`)), "resources")
	deadline := time.Now().Add(time.Second)
	for {
		w = httptest.NewRecorder()
		control.serve(w, httptest.NewRequest("GET", "/", nil), "resources")
		var result previewDocumentResult
		if json.Unmarshal(w.Body.Bytes(), &result) != nil {
			t.Fatal("invalid result")
		}
		if result.State == "failed" {
			if result.ErrorStage != "render" || strings.Contains(w.Body.String(), "private diagnostic detail") {
				t.Fatal("unsafe or missing stage", w.Body.String())
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("failure not recorded")
		}
		time.Sleep(time.Millisecond)
	}
}
