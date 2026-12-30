package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
)

type assessmentCertificateHTTPFixture struct {
	assessmentHTTPFixture
	certificate assessments.Certificate
}

func (f *assessmentCertificateHTTPFixture) Certificate(context.Context, identity.Session, string) (assessments.Certificate, error) {
	return f.certificate, nil
}

func TestAssessmentCertificateDownload(t *testing.T) {
	for _, status := range []string{"valid", "held", "revoked"} {
		t.Run(status, func(t *testing.T) {
			c := assessments.Certificate{ID: "7d072a5a-3ead-40c3-9ecb-5466f91bc983", Name: `<script>alert("learner")</script>`, Title: "Original practice & assessment", IssuedAt: time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC), Status: status}
			repo := &assessmentCertificateHTTPFixture{certificate: c}
			router := New(Options{Identity: assessmentTestAccount(), Assessments: &AssessmentOptions{Repository: repo, RateLimiter: repo}})
			r := httptest.NewRequest("GET", "/v1/assessment-certificates/"+c.ID+"/download", nil)
			r.AddCookie(&http.Cookie{Name: "lb_session", Value: "fixture"})
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			if status != "valid" {
				if w.Code != 409 || strings.Contains(w.Body.String(), "Certificate of Assessment") {
					t.Fatal("ineligible download", w.Code, w.Body.String())
				}
				return
			}
			if w.Code != 200 || w.Header().Get("Content-Type") != "text/html; charset=utf-8" || !strings.Contains(w.Header().Get("Content-Disposition"), "attachment") || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
				t.Fatal("download headers", w.Code, w.Header())
			}
			body := w.Body.String()
			for _, want := range []string{"@media print", "A4 landscape", "Doctem Infra LLP", "30 December 2026", ">http://localhost:3000/assessments/verify/" + c.ID + "</a>", "&lt;script&gt;", "Original practice &amp; assessment", "not a degree", "Certificate of Assessment", "Awarded to", "LEGAL LEARNING"} {
				if !strings.Contains(body, want) {
					t.Fatal("missing certificate content", want)
				}
			}
			if strings.Contains(body, c.Name) || strings.Contains(body, "<script>") || !strings.Contains(w.Header().Get("Content-Security-Policy"), "sandbox") {
				t.Fatal("unsafe certificate content")
			}
		})
	}
}

func TestQuizCertificateDocument(t *testing.T) {
	c := assessments.Certificate{ID: "7d072a5a-3ead-40c3-9ecb-5466f91bc983", Name: "Practice learner", Title: "NONPRODUCTION topic result", AssessmentTitle: "NONPRODUCTION topic exercise", CertificateNumber: "TEST-7d072a5a-3ead-40c3-9ecb-5466f91bc983", Result: &assessments.Result{Score: 8, Total: 15, Passed: true}, IssuedAt: time.Date(2026, 12, 30, 20, 0, 0, 0, time.UTC)}
	var out strings.Builder
	if err := assessmentCertificateTemplate.Execute(&out, assessmentCertificateData(c, "https://example.test")); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{c.Title, c.AssessmentTitle, c.CertificateNumber, "53.33%", "Date of issue", "31 December 2026 (IST)", "not a degree, licence or professional qualification", "does not entitle the holder to practise law", "/assessments/verify/" + c.ID} {
		if !strings.Contains(out.String(), want) {
			t.Fatal("missing quiz certificate content", want)
		}
	}
	for _, unsupported := range []string{"passed on", "completed on", "Pass date", "(UTC)"} {
		if strings.Contains(out.String(), unsupported) {
			t.Fatal("unsubstantiated completion date or wrong quiz time zone")
		}
	}
}
