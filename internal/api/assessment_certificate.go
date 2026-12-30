package api

import (
	"fmt"
	"html/template"
	"strings"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
)

type assessmentCertificateDocument struct {
	assessments.Certificate
	VerificationURL string
	ScorePercent    string
	IssueDate       string
}

func assessmentCertificateData(c assessments.Certificate, origin string) assessmentCertificateDocument {
	d := assessmentCertificateDocument{Certificate: c, VerificationURL: strings.TrimRight(origin, "/") + "/assessments/verify/" + c.ID}
	d.IssueDate = c.IssuedAt.UTC().Format("2 January 2006") + " (UTC)"
	if c.AssessmentTitle != "" {
		d.IssueDate = c.IssuedAt.In(time.FixedZone("IST", 19800)).Format("2 January 2006") + " (IST)"
	}
	if c.Result != nil && c.Result.Total > 0 {
		d.ScorePercent = fmt.Sprintf("%.2f", 100*float64(c.Result.Score)/float64(c.Result.Total))
	}
	return d
}

var assessmentCertificateTemplate = template.Must(template.New("certificate").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>LawyerBano Certificate of Assessment | {{.Name}}</title>
<style>
:root{color-scheme:light;--ink:#14263D;--gold:#C9A961;--paper:#FFFDF9;--muted:#526074}
*{box-sizing:border-box}body{margin:0;padding:40px 24px;background:#e9edf0;color:var(--ink);font:16px/1.55 Arial,sans-serif}
.certificate{position:relative;max-width:1120px;margin:auto;padding:46px 60px 34px;background:var(--paper);border:1px solid var(--gold);box-shadow:0 12px 40px #14263D18}
.certificate:before{content:"";position:absolute;inset:10px;border:1px solid var(--gold);opacity:.45;pointer-events:none}
header{display:flex;justify-content:space-between;align-items:center;gap:24px;padding-bottom:25px;border-bottom:1px solid #d8ccb7}
.brand{font:700 26px Georgia,serif;letter-spacing:-.6px}.brand small{display:block;margin-top:3px;font:10px/1.5 Arial,sans-serif;letter-spacing:2px;text-transform:uppercase}
.record{margin:0;font-size:11px;letter-spacing:1.5px;text-transform:uppercase;color:var(--muted)}
main{text-align:center;padding:35px 0 30px}
h1{font:400 clamp(28px,4vw,40px)/1.15 Georgia,serif;margin:0 0 26px}.intro{font-size:13px;margin:0 0 8px;color:var(--muted)}
.name{margin:0 auto 20px;font:400 clamp(34px,5vw,52px)/1.2 Georgia,serif;overflow-wrap:anywhere}
.achievement{font-size:14px;margin:0 auto 9px;max-width:640px}.subject{font:700 clamp(20px,3vw,27px)/1.3 Georgia,serif;max-width:760px;margin:0 auto;overflow-wrap:anywhere}
.rule{width:56px;height:2px;background:var(--gold);margin:25px auto 0}
.details{display:grid;grid-template-columns:1fr 2fr;gap:24px;padding:21px 0;border-top:1px solid #d8ccb7;border-bottom:1px solid #d8ccb7}
dt{font-size:10px;letter-spacing:1.5px;text-transform:uppercase;color:var(--muted)}dd{margin:5px 0 0;font-size:13px}.identifier{font-family:monospace;overflow-wrap:anywhere}
footer{display:flex;justify-content:space-between;gap:28px;align-items:flex-start;padding-top:21px}.operator{font-size:12px;margin:0}.operator strong{display:block;font-size:13px}
.verify{max-width:410px;text-align:right;font-size:11px;margin:0}a{color:var(--ink);text-decoration-thickness:1px;text-underline-offset:3px;overflow-wrap:anywhere}
.disclaimer{font-size:10px;line-height:1.6;margin:23px 0 0;color:var(--muted);max-width:860px}
@media(max-width:620px){body{padding:14px}.certificate{padding:30px 25px}.record{display:none}main{padding:28px 0}.details{grid-template-columns:1fr;gap:15px}footer{display:block}.verify{text-align:left;margin-top:16px}}
@page{size:A4 landscape;margin:12mm}@media print{body{padding:0;background:white;print-color-adjust:exact;-webkit-print-color-adjust:exact}.certificate{max-width:none;box-shadow:none;padding:18px 28px;break-inside:avoid}header{padding-bottom:12px}main{padding:16px 0 14px}h1{font-size:30px;margin-bottom:16px}.intro{font-size:12px;margin-bottom:6px}.name{font-size:40px;line-height:1.15;margin-bottom:12px}.achievement{font-size:13px;margin-bottom:6px}.subject{font-size:20px}.rule{margin-top:14px}.details{padding:12px 0}footer{padding-top:12px}.verify{font-size:10px;line-height:1.4}.disclaimer{margin-top:12px;line-height:1.4}a{color:var(--ink)}}
</style></head><body><article class="certificate" aria-label="Certificate of Assessment">
<header><div class="brand">LAWYERBANO<small>LEGAL LEARNING</small></div><p class="record">Assessment achievement</p></header>
<main><h1>Certificate of Assessment</h1><p class="intro">Awarded to</p>
<p class="name">{{.Name}}</p>{{if .AssessmentTitle}}<h2 class="subject">{{.Title}}</h2><p class="achievement">This certifies that the named learner passed the LawyerBano online assessment in {{.AssessmentTitle}} with a score of {{.ScorePercent}}%.</p>{{else}}<p class="achievement">has successfully passed the assessment for</p><h2 class="subject">{{.Title}}</h2>{{end}}<div class="rule"></div></main>
<dl class="details"><div><dt>Date of issue</dt><dd>{{.IssueDate}}</dd></div><div><dt>Certificate ID</dt><dd class="identifier">{{if .CertificateNumber}}{{.CertificateNumber}}{{else}}{{.ID}}{{end}}</dd></div></dl>
<footer><p class="operator">Issued by LawyerBano<strong>Operated by Doctem Infra LLP</strong></p><p class="verify">Verify current status<br><a href="{{.VerificationURL}}">{{.VerificationURL}}</a><br>This downloaded copy records the achievement at issue; its current status may change.</p></footer>
<p class="disclaimer">{{if .AssessmentTitle}}This certificate records an online assessment by LawyerBano. It is not a degree, licence or professional qualification, and it does not entitle the holder to practise law.{{else}}This training certificate is not a degree or a licence to practise law and makes no claim of BCI or university recognition.{{end}}</p>
</article></body></html>`))
