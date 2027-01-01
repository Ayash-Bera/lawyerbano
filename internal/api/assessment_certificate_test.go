package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"html/template"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"golang.org/x/net/html"
)

type assessmentCertificateHTTPFixture struct {
	assessmentHTTPFixture
	certificate assessments.Certificate
	err         error
}

func (f *assessmentCertificateHTTPFixture) Certificate(_ context.Context, session identity.Session, _ string) (assessments.Certificate, error) {
	f.calls++
	f.session = session
	return f.certificate, f.err
}

func TestAssessmentCertificateDownload(t *testing.T) {
	for _, status := range []string{"valid", "held", "revoked"} {
		t.Run(status, func(t *testing.T) {
			c := assessments.Certificate{ID: "7d072a5a-3ead-40c3-9ecb-5466f91bc983", Name: `<script>alert("learner")</script>`, Title: "Original practice & assessment", IssuedAt: time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC), Status: status}
			repo := &assessmentCertificateHTTPFixture{certificate: c}
			router := New(Options{Identity: assessmentTestAccount(), Assessments: &AssessmentOptions{Repository: repo, RateLimiter: repo}})
			r := httptest.NewRequest("GET", "/v1/assessment-certificates/"+c.ID+"/download?sample=true&name=FORGED&signatory=FORGED", nil)
			r.AddCookie(&http.Cookie{Name: "lb_session", Value: "fixture"})
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			if repo.calls != 1 || repo.session.Account.ID != "account-fixture" {
				t.Fatal("download did not use current account")
			}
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
			assertCertificateSignatories(t, body)
			csp := w.Header().Get("Content-Security-Policy")
			for _, directive := range []string{"default-src 'none'", "style-src 'unsafe-inline'", "img-src data:", "font-src data:", "sandbox"} {
				if !strings.Contains(csp, directive) {
					t.Fatal("missing download isolation", directive)
				}
			}
			if strings.Contains(csp, "allow-scripts") || strings.Contains(csp, "https:") {
				t.Fatal("download enabled scripts or external resources")
			}
			for _, want := range []string{"@media print", "A4 landscape", "Doctem Infra LLP", "30 December 2026", c.ID, "&lt;script&gt;", "Original practice &amp; assessment", "Certificate of Assessment", "data-sample=\"false\"", "For successful completion of"} {
				if !strings.Contains(body, want) {
					t.Fatal("missing certificate content", want)
				}
			}
			if strings.Contains(body, "FORGED") || strings.Contains(body, ">SAMPLE<") || strings.Contains(body, c.Name) || strings.Contains(body, "<script>") || !strings.Contains(w.Header().Get("Content-Security-Policy"), "sandbox") {
				t.Fatal("unsafe certificate content")
			}
		})
	}
}

func TestAssessmentCertificateDownloadRequiresEvidence(t *testing.T) {
	for _, tt := range []struct {
		name   string
		err    error
		status int
	}{
		{"foreign owner", assessments.ErrNotFound, 404},
		{"recovery hold", checkout.ErrRecovery, 503},
	} {
		t.Run(tt.name, func(t *testing.T) {
			repo := &assessmentCertificateHTTPFixture{certificate: assessments.Certificate{Status: "valid", Name: "Denied fixture"}, err: tt.err}
			router := New(Options{Identity: assessmentTestAccount(), Assessments: &AssessmentOptions{Repository: repo, RateLimiter: repo}})
			r := httptest.NewRequest("GET", "/v1/assessment-certificates/7d072a5a-3ead-40c3-9ecb-5466f91bc983/download", nil)
			r.AddCookie(&http.Cookie{Name: "lb_session", Value: "fixture"})
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			if w.Code != tt.status || strings.Contains(w.Body.String(), "Denied fixture") || strings.Contains(w.Body.String(), "<article") {
				t.Fatal("download ignored repository denial", w.Code)
			}
		})
	}
}

func TestQuizCertificateDocument(t *testing.T) {
	c := assessments.Certificate{ID: "7d072a5a-3ead-40c3-9ecb-5466f91bc983", Name: "Practice learner", Title: "NONPRODUCTION topic result", AssessmentTitle: "NONPRODUCTION topic exercise", CertificateNumber: "TEST-7d072a5a-3ead-40c3-9ecb-5466f91bc983", Result: &assessments.Result{Score: 8, Total: 15, Passed: true}, IssuedAt: time.Date(2026, 12, 30, 20, 0, 0, 0, time.UTC)}
	var out strings.Builder
	if err := assessmentCertificateTemplate.Execute(&out, assessmentCertificateData(c)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{c.Title, c.AssessmentTitle, c.CertificateNumber, "Issue date", "31 December 2026"} {
		if !strings.Contains(out.String(), want) {
			t.Fatal("missing quiz certificate content", want)
		}
	}
	for _, unsupported := range []string{"passed on", "completed on", "Pass date", "30 December 2026", "(UTC)", "(IST)", "53.33%", "/assessments/verify/", "not a degree", "#ZgotmplZ", "Rohan Malhotra", "Kavya Menon"} {
		if strings.Contains(out.String(), unsupported) {
			t.Fatal("unsubstantiated completion date or wrong quiz time zone")
		}
	}
}

func TestAssessmentCertificateSampleAndEscaping(t *testing.T) {
	for _, name := range []string{strings.Repeat("W", 160), "अदिति देशमुख", "<img src=x onerror=alert(1)> & \"name\""} {
		c := assessments.Certificate{ID: "7d072a5a-3ead-40c3-9ecb-5466f91bc983", Name: name, Title: "<result> & title", AssessmentTitle: "<exercise> & subject", IssuedAt: time.Date(2026, 12, 30, 20, 0, 0, 0, time.UTC)}
		d := assessmentCertificateData(c)
		var final, sample strings.Builder
		if err := assessmentCertificateTemplate.Execute(&final, d); err != nil {
			t.Fatal(err)
		}
		assertCertificateSignatories(t, final.String())
		for _, want := range []string{template.HTMLEscapeString(c.Title), template.HTMLEscapeString(c.AssessmentTitle), c.ID, "31 December 2026"} {
			if !strings.Contains(final.String(), want) {
				t.Fatal("lost metadata", want)
			}
		}
		doc, err := html.Parse(strings.NewReader(final.String()))
		if err != nil {
			t.Fatal(err)
		}
		recipient := ""
		var walk func(*html.Node)
		walk = func(n *html.Node) {
			if n.Type == html.ElementNode {
				if n.Data == "script" || n.Data == "input" || n.Data == "iframe" {
					t.Fatal("active certificate content")
				}
				for _, a := range n.Attr {
					if strings.HasPrefix(a.Key, "on") {
						t.Fatal("event handler in document")
					}
					if a.Key == "src" && !strings.HasPrefix(a.Val, "data:image/png;base64,") {
						t.Fatal("untrusted resource")
					}
				}
				if n.Data == "h2" {
					for c := n.FirstChild; c != nil; c = c.NextSibling {
						if c.Type == html.TextNode {
							recipient += c.Data
						}
					}
				}
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c)
			}
		}
		walk(doc)
		if recipient != name {
			t.Fatal("lost or interpreted learner name")
		}
		d.Sample = true
		if err := assessmentCertificateTemplate.Execute(&sample, d); err != nil {
			t.Fatal(err)
		}
		marker := "<div class=\"lb-sample\" aria-hidden=\"true\">SAMPLE</div>"
		if strings.Count(sample.String(), marker) != 1 {
			t.Fatal("sample watermark count")
		}
		normalized := strings.Replace(sample.String(), marker, "", 1)
		normalized = strings.Replace(normalized, "data-sample=\"true\" aria-label=", "data-sample=\"false\" aria-label=", 1)
		if normalized != final.String() {
			t.Fatal("sample changed certificate metadata")
		}
	}
}

func TestAssessmentCertificateOfflinePolicyAndSignatories(t *testing.T) {
	c := assessments.Certificate{Name: "Practice Learner", Title: "Original fixture assessment", IssuedAt: time.Date(2026, 12, 30, 20, 0, 0, 0, time.UTC)}
	d := assessmentCertificateData(c)
	if d.RecipientScale != "1.000000" || d.Certificate != c {
		t.Fatal("issuer presentation changed recipient scale or certificate data")
	}
	var out strings.Builder
	if err := assessmentCertificateTemplate.Execute(&out, d); err != nil {
		t.Fatal(err)
	}
	doc, err := html.Parse(strings.NewReader(out.String()))
	if err != nil {
		t.Fatal(err)
	}
	policy := ""
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "meta" {
			attrs := map[string]string{}
			for _, attr := range n.Attr {
				attrs[attr.Key] = attr.Val
			}
			if attrs["http-equiv"] == "Content-Security-Policy" {
				policy = attrs["content"]
			}
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(doc)
	if policy != assessmentCertificatePolicy || strings.Contains(policy, "script-src") || strings.Contains(out.String(), "<script") {
		t.Fatal("offline document lost its script-free policy")
	}
	assertCertificateSignatories(t, out.String())
}

func assertCertificateSignatories(t *testing.T, body string) {
	t.Helper()
	section := regexp.MustCompile(`<section class="lb-signatures"[^>]*>([\s\S]*?)</section>`).FindStringSubmatch(body)
	if len(section) != 2 {
		t.Fatal("missing issuer presentation")
	}
	for _, want := range []string{
		`<p class="lb-signatory">Somdutta Biswas</p><p class="lb-role">Founder</p>`,
		`<p class="lb-signatory">Soumyabrata Ghosh</p><p class="lb-role">CEO</p>`,
	} {
		if strings.Count(section[1], want) != 1 {
			t.Fatal("incorrect issuer name or title")
		}
	}
	if strings.Count(section[1], `<div class="lb-signature">`) != 2 || strings.Contains(section[1], "<img") || strings.Contains(section[1], "<svg") || strings.Contains(section[1], "<canvas") {
		t.Fatal("unexpected signature blocks or signature graphics")
	}
}

func TestAssessmentCertificateEmbeddedAssets(t *testing.T) {
	var out strings.Builder
	if err := assessmentCertificateTemplate.Execute(&out, assessmentCertificateData(assessments.Certificate{Name: "Fixture"})); err != nil {
		t.Fatal(err)
	}
	matches := regexp.MustCompile("data:(font/woff2|image/png);base64,([A-Za-z0-9+/=]+)").FindAllStringSubmatch(out.String(), -1)
	if len(matches) != 4 {
		t.Fatal("missing self-contained logo or fonts", len(matches))
	}
	for _, m := range matches {
		raw, err := base64.StdEncoding.DecodeString(m[2])
		if err != nil {
			t.Fatal(err)
		}
		magic := []byte("wOF2")
		if m[1] == "image/png" {
			magic = []byte{137, 80, 78, 71, 13, 10, 26, 10}
		}
		if !bytes.HasPrefix(raw, magic) {
			t.Fatal("invalid embedded asset")
		}
	}
	if !strings.Contains(out.String(), "SIL OPEN FONT LICENSE Version 1.1") {
		t.Fatal("missing font license")
	}
}
