package config

import (
	"errors"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Ayash-Bera/lawyerbano/internal/documentrender"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
)

type Finance struct {
	Refunds, Reports, Assets bool
	Storage                  finance.ArtifactConfig
	Renderer                 documentrender.Config
}

func parseFinance(get func(string) string, payments Payments, assessment ...Cashfree) (Finance, error) {
	c := Finance{Storage: finance.ArtifactConfig{AccountID: get("FINANCE_R2_ACCOUNT_ID"), AccessKeyID: get("FINANCE_R2_ACCESS_KEY_ID"), SecretAccessKey: get("FINANCE_R2_SECRET_ACCESS_KEY"), Bucket: get("FINANCE_R2_BUCKET")}, Renderer: documentrender.Config{RuntimePath: get("FINANCE_RENDER_RUNTIME"), SocketPath: get("FINANCE_RENDER_SOCKET"), ImageID: get("FINANCE_RENDER_IMAGE"), ManifestSHA256: get("FINANCE_RENDER_MANIFEST_SHA256"), SessionID: get("FINANCE_RENDER_SESSION_ID")}}
	invalid := errors.New("finance requires explicit release settings and complete approved storage and runtime pins")
	for key, target := range map[string]*bool{"FINANCE_REFUNDS_RELEASE_APPROVED": &c.Refunds, "FINANCE_REPORTS_RELEASE_APPROVED": &c.Reports, "FINANCE_ASSETS_RELEASE_APPROVED": &c.Assets} {
		value := get(key)
		if value != "" && value != "false" && value != "true" {
			return Finance{}, invalid
		}
		*target = value == "true"
	}
	paymentEnabled := payments.Configured && payments.Enabled
	assessmentEnabled := len(assessment) == 1 && assessment[0].Configured && assessment[0].Enabled
	if (c.Reports && !paymentEnabled) || ((c.Refunds || c.Assets) && !paymentEnabled && !assessmentEnabled) {
		return Finance{}, invalid
	}
	values := []string{c.Storage.AccountID, c.Storage.AccessKeyID, c.Storage.SecretAccessKey, c.Storage.Bucket, c.Renderer.RuntimePath, c.Renderer.SocketPath, c.Renderer.ImageID, c.Renderer.ManifestSHA256, c.Renderer.SessionID}
	any := c.Assets
	for _, v := range values {
		any = any || v != ""
	}
	if !any {
		return c, nil
	}
	for _, v := range values {
		if v == "" || strings.ContainsRune(v, 0) {
			return Finance{}, invalid
		}
	}
	if _, err := finance.NewArtifacts(c.Storage, nil); err != nil {
		return Finance{}, invalid
	}
	digest := regexp.MustCompile(`^[a-f0-9]{64}$`)
	if !filepath.IsAbs(c.Renderer.RuntimePath) || !filepath.IsAbs(c.Renderer.SocketPath) || !strings.HasPrefix(c.Renderer.ImageID, "sha256:") || !digest.MatchString(strings.TrimPrefix(c.Renderer.ImageID, "sha256:")) || !digest.MatchString(c.Renderer.ManifestSHA256) || !regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`).MatchString(c.Renderer.SessionID) {
		return Finance{}, invalid
	}
	return c, nil
}
