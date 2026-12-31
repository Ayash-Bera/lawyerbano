package api

import (
	"embed"
	"encoding/base64"
	"html/template"
	"time"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
)

//go:embed assets/assessment-certificate/*
var assessmentCertificateAssets embed.FS

type assessmentCertificateDocument struct {
	assessments.Certificate
	Heading, AwardTitle, IssueDate, RecipientClass string
	Sample                                         bool
}

func assessmentCertificateData(c assessments.Certificate) assessmentCertificateDocument {
	d := assessmentCertificateDocument{Certificate: c, Heading: "Certificate of Assessment", AwardTitle: c.Title}
	d.IssueDate = c.IssuedAt.UTC().Format("2 January 2006") + " (UTC)"
	if c.AssessmentTitle != "" {
		d.Heading, d.AwardTitle = c.Title, c.AssessmentTitle
		d.IssueDate = c.IssuedAt.In(time.FixedZone("IST", 19800)).Format("2 January 2006") + " (IST)"
	}
	switch n := utf8.RuneCountInString(c.Name); {
	case n > 100:
		d.RecipientClass = "recipient-dense"
	case n > 40:
		d.RecipientClass = "recipient-compact"
	case n > 20:
		d.RecipientClass = "recipient-medium"
	}
	return d
}

func certificateAsset(name string) []byte {
	b, err := assessmentCertificateAssets.ReadFile("assets/assessment-certificate/" + name)
	if err != nil {
		panic(err)
	}
	return b
}

var assessmentCertificateTemplate = template.Must(template.New("certificate.html").Funcs(template.FuncMap{
	// Only embedded, build-time assets enter these URL contexts.
	"font": func(name string) template.URL {
		return template.URL("data:font/woff2;base64," + base64.StdEncoding.EncodeToString(certificateAsset(name)))
	},
	"logo": func() template.URL {
		return template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(certificateAsset("logo-white.png")))
	},
	"fontLicenses": func() string {
		return string(certificateAsset("playfair-display-OFL.txt")) + "\n" + string(certificateAsset("inter-OFL.txt"))
	},
}).ParseFS(assessmentCertificateAssets, "assets/assessment-certificate/certificate.html"))
