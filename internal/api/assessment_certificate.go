package api

import (
	"embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html/template"
	"math"
	"strconv"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
)

//go:embed assets/assessment-certificate/*
var assessmentCertificateAssets embed.FS

type assessmentCertificateDocument struct {
	assessments.Certificate
	Heading, AwardTitle, IssueDate, RecipientScale string
	Signatories                                    []assessmentCertificateSignatory
	Sample                                         bool
}

type assessmentCertificateSignatory struct {
	Name, Title string
}

func assessmentCertificateData(c assessments.Certificate) assessmentCertificateDocument {
	d := assessmentCertificateDocument{
		Certificate: c, Heading: "Certificate of Assessment", AwardTitle: c.Title, RecipientScale: certificateRecipientScale(c.Name),
		Signatories: []assessmentCertificateSignatory{
			{Name: "Somdutta Biswas", Title: "Founder"},
			{Name: "Soumyabrata Ghosh", Title: "CEO"},
		},
	}
	d.IssueDate = c.IssuedAt.UTC().Format("2 January 2006")
	if c.AssessmentTitle != "" {
		d.Heading, d.AwardTitle = c.Title, c.AssessmentTitle
		d.IssueDate = c.IssuedAt.In(time.FixedZone("IST", 19800)).Format("2 January 2006")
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

type certificateFontMetrics struct {
	UnitsPerEm      int            `json:"units_per_em"`
	FallbackAdvance int            `json:"fallback_advance"`
	Advances        map[string]int `json:"advances"`
}

var assessmentRecipientMetrics = func() certificateFontMetrics {
	var metrics certificateFontMetrics
	if err := json.Unmarshal(certificateAsset("recipient-metrics.json"), &metrics); err != nil {
		panic(err)
	}
	if metrics.UnitsPerEm != 1000 || metrics.FallbackAdvance < 1000 || len(metrics.Advances) == 0 {
		panic("invalid certificate font metrics")
	}
	return metrics
}()

func certificateRecipientScale(name string) string {
	advance := 0
	for _, r := range name {
		width, ok := assessmentRecipientMetrics.Advances[strconv.Itoa(int(r))]
		if !ok {
			width = assessmentRecipientMetrics.FallbackAdvance
		}
		advance += width
	}
	// A small reserve covers kerning and keeps offline layout script-free.
	width := float64(advance) / float64(assessmentRecipientMetrics.UnitsPerEm) * 7.304995 * 1.02
	scale := 1.0
	if width > 83.4 {
		scale = math.Floor(83.4/width*1e6) / 1e6
	}
	return fmt.Sprintf("%.6f", scale)
}

const assessmentCertificatePolicy = "default-src 'none'; style-src 'unsafe-inline'; img-src data:; font-src data:; base-uri 'none'; form-action 'none'"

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
	"stylesheet":    func() template.CSS { return template.CSS(certificateAsset("certificate.css")) },
	"contentPolicy": func() string { return assessmentCertificatePolicy },
}).ParseFS(assessmentCertificateAssets, "assets/assessment-certificate/certificate.html"))
