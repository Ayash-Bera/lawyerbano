package finance

import (
	"errors"
	"time"
)

var ErrDownloadExpired = errors.New("download grant expired")

const DownloadLifetime = 120 * time.Second

type DownloadGrant struct {
	DownloadID  string    `json:"download_id"`
	ExpiresAt   time.Time `json:"expires_at"`
	ContentPath string    `json:"content_path"`
}

type DownloadWork struct {
	Grant                    DownloadGrant
	ResourceKind, ResourceID string
	Artifact                 Artifact
}

type DownloadContent struct {
	Body           []byte
	MIME, Filename string
}
