package db_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/documentrender"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/google/uuid"
)

func TestAssessmentCommercialPreviewRoutes(t *testing.T) {
	f := newCommercialFixture(t)
	const origin = "http://127.0.0.1:3000"
	const address = "127.0.0.1:19193"
	image, manifest := "sha256:"+strings.Repeat("b", 64), strings.Repeat("c", 64)
	var renderer finance.DocumentRenderer
	if os.Getenv("DOCUMENTRENDER_TEST_RUNTIME") != "" {
		c := documentrender.Config{RuntimePath: os.Getenv("DOCUMENTRENDER_TEST_RUNTIME"), SocketPath: os.Getenv("DOCUMENTRENDER_TEST_SOCKET"), ImageID: os.Getenv("DOCUMENTRENDER_TEST_IMAGE"), ManifestSHA256: os.Getenv("DOCUMENTRENDER_TEST_MANIFEST"), SessionID: os.Getenv("AO_SESSION_ID")}
		runner, err := documentrender.New(c)
		if err != nil {
			t.Fatal(err)
		}
		renderer = runner
		image, manifest = c.ImageID, c.ManifestSHA256
	}
	var cancelSetup context.CancelFunc
	f.ctx, cancelSetup = context.WithCancel(f.ctx)
	h := assessmentCommercialPreview(t, f, origin, address, make(chan struct{}), renderer, image, manifest)
	cancelSetup()
	var cookie *http.Cookie
	request := func(method, path, key, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://"+address+path, strings.NewReader(body))
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-Token", "local")
		r.Header.Set("Idempotency-Key", key)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(&downloadWaitResponse{ResponseRecorder: w}, r)
		return w
	}
	processDocuments := func(name string) *httptest.ResponseRecorder {
		t.Helper()
		path := "/__test/commercial/documents/" + name
		w := request("POST", path, "", `{"delivery":"sent"}`)
		if w.Code != http.StatusAccepted {
			t.Fatal("start document control", w.Code, w.Body.String())
		}
		deadline := time.Now().Add(3*time.Minute + 5*time.Second)
		for time.Now().Before(deadline) {
			w = request("GET", path, "", "")
			var result previewDocumentResult
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.State == "failed" {
				t.Fatal("document control", w.Code, w.Body.String())
			}
			if result.State == "complete" {
				return w
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("document control exceeded bounded processing deadline")
		return nil
	}
	var fixture struct {
		Nonproduction bool
		Choices       map[string]assessments.Choice
		Scenarios     map[string]commercialPreviewScenario
	}
	w := request("GET", "/__test/commercial/fixture", "", "")
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &fixture) != nil || !fixture.Nonproduction || fixture.Choices["certificate"].TotalPaise != 29900 || fixture.Choices["resources"].TotalPaise != 39900 {
		t.Fatal("fixture metadata", w.Code, w.Body.String())
	}
	resourceOrder := fixture.Scenarios["resources"].OrderID
	resourceID := fixture.Choices["resources"].Commercial.Resources[0].ID
	path := "/v1/assessment-orders/" + resourceOrder
	if w = request("GET", path+"/resources", "", ""); w.Code != 401 {
		t.Fatal("anonymous resources", w.Code)
	}
	login := func(name string) {
		t.Helper()
		w = request("GET", fixture.Scenarios[name].SessionPath, "", "")
		if w.Code != 303 || len(w.Result().Cookies()) != 1 {
			t.Fatal("session", name, w.Code)
		}
		cookie = w.Result().Cookies()[0]
	}
	login("resources")
	if w = request("GET", path+"/resources", "", ""); w.Code != 200 {
		t.Fatal("resources", w.Code, w.Body.String())
	}
	key := uuid.NewString()
	w = request("POST", path+"/resources/"+resourceID+"/download-grants", key, "{}")
	var grant struct {
		Data struct{ Download assessments.ResourceGrant }
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &grant) != nil {
		t.Fatal("grant", w.Code, w.Body.String())
	}
	if w = request("GET", grant.Data.Download.DownloadPath, "", ""); w.Code != 200 || w.Body.String() != "The deed is recorded.\n" || w.Header().Get("Content-Type") != "application/octet-stream" {
		t.Fatal("download", w.Code, w.Body.String())
	}
	if w = request("GET", grant.Data.Download.DownloadPath, "", ""); w.Code != 409 {
		t.Fatal("consumed grant", w.Code, w.Body.String())
	}
	if w = request("GET", path+"/invoices", "", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"status":"pending"`) {
		t.Fatal("invoice", w.Code, w.Body.String())
	}
	if renderer != nil {
		w = processDocuments("resources")
		var rendered struct{ Invoices []assessments.Invoice }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &rendered) != nil || len(rendered.Invoices) != 1 || rendered.Invoices[0].Status != "ready" || rendered.Invoices[0].DeliveryState != "sent" {
			t.Fatal("pinned invoice and recording notification", w.Code, w.Body.String())
		}
		if w = request("GET", rendered.Invoices[0].DownloadPath, "", ""); w.Code != 200 || w.Header().Get("Content-Type") != "application/pdf" || !strings.HasPrefix(w.Body.String(), "%PDF-") {
			t.Fatal("mounted PDF download", w.Code)
		}
		w = request("GET", "/__test/commercial/notifications", "", "")
		var sent struct {
			Notifications []commercialPreviewNotification
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &sent) != nil || len(sent.Notifications) == 0 {
			t.Fatal("notification evidence", w.Code)
		}
		for _, n := range sent.Notifications {
			if n.ActionURL != origin+"/account" || !strings.Contains(n.Body, n.ActionURL) || !assessments.ID(n.DocumentID) {
				t.Fatal("notification action binding", n)
			}
		}
		if w = processDocuments("delivery_failure"); w.Code != 200 || !strings.Contains(w.Body.String(), `"delivery_state":"sent"`) {
			t.Fatal("durable notification retry", w.Code, w.Body.String())
		}
		t.Log("Pinned PDF, private download and recorded notification action verified")
	}
	login("outsider")
	if w = request("GET", path+"/resources", "", ""); w.Code != 404 {
		t.Fatal("foreign resources", w.Code)
	}
	login("single")
	w = request("GET", "/v1/assessment-orders/"+fixture.Scenarios["single"].OrderID+"/resources", "", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"resources":[]`) {
		t.Fatal("299 resource isolation", w.Code, w.Body.String())
	}
	for name, reason := range map[string]string{"missing_time": "capture_time_unavailable", "started": "assessment_started", "expired_refund": "refund_window_closed"} {
		login(name)
		w = request("GET", "/v1/assessment-orders/"+fixture.Scenarios[name].OrderID+"/refund", "", "")
		if w.Code != 200 || !strings.Contains(w.Body.String(), reason) {
			t.Fatal("refund eligibility", name, w.Code, w.Body.String())
		}
	}
	login("pending_refund")
	path = "/v1/assessment-orders/" + fixture.Scenarios["pending_refund"].OrderID
	var original assessments.Invoice
	var originalPDF string
	if renderer != nil {
		w = request("GET", path+"/invoices", "", "")
		var before struct {
			Data struct{ Invoices []assessments.Invoice }
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &before) != nil || len(before.Data.Invoices) != 1 || before.Data.Invoices[0].Status != "ready" {
			t.Fatal("original invoice before refund", w.Code, w.Body.String())
		}
		original = before.Data.Invoices[0]
		w = request("GET", original.DownloadPath, "", "")
		if w.Code != 200 {
			t.Fatal("original PDF before refund", w.Code)
		}
		originalPDF = w.Body.String()
	}
	refundKey := uuid.NewString()
	body := `{"reason":"change_of_mind","details":"Original local pending refund"}`
	if w = request("POST", path+"/refund", refundKey, body); w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"pending"`) {
		t.Fatal("pending refund", w.Code, w.Body.String())
	}
	if w = request("POST", path+"/refund", refundKey, body); w.Code != 200 {
		t.Fatal("refund replay", w.Code, w.Body.String())
	}
	if w = request("POST", "/__test/commercial/refund/pending_refund/processed", "", "{}"); w.Code != 204 {
		t.Fatal("provider completion", w.Code, w.Body.String())
	}
	if w = request("POST", path+"/refund/reconcile", "", "{}"); w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"processed"`) {
		t.Fatal("confirmed refund", w.Code, w.Body.String())
	}
	if renderer != nil {
		w = processDocuments("pending_refund")
		var after struct{ Invoices []assessments.Invoice }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &after) != nil || len(after.Invoices) != 2 {
			t.Fatal("rendered refund documents", w.Code, w.Body.String())
		}
		var credit assessments.Invoice
		for _, invoice := range after.Invoices {
			if invoice.Kind == "credit_note" {
				credit = invoice
			}
		}
		if credit.Status != "ready" || credit.DeliveryState != "sent" || credit.RelatedDocumentID != original.ID || credit.ID == original.ID || credit.Number == original.Number {
			t.Fatal("credit note identity", credit)
		}
		if w = request("GET", original.DownloadPath, "", ""); w.Code != 200 || w.Body.String() != originalPDF {
			t.Fatal("original PDF changed after refund", w.Code)
		}
		if w = request("GET", credit.DownloadPath, "", ""); w.Code != 200 || !strings.HasPrefix(w.Body.String(), "%PDF-") || w.Body.String() == originalPDF {
			t.Fatal("distinct credit PDF", w.Code)
		}
		if w = request("GET", path+"/resources", "", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"revoked"`) {
			t.Fatal("refunded resource access", w.Code, w.Body.String())
		}
	}
}
