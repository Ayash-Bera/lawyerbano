package assessments

import (
	"context"
	"encoding/hex"
	"path"
	"strings"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
)

type Resource struct {
	ID            string `json:"id"`
	Version       int    `json:"version"`
	Title         string `json:"title"`
	Kind          string `json:"kind"`
	ReceiptID     string `json:"receipt_id"`
	Filename      string `json:"filename"`
	MediaType     string `json:"media_type"`
	Bytes         int64  `json:"bytes"`
	SHA256        string `json:"sha256"`
	Nonproduction bool   `json:"nonproduction"`
}

type ResourceInclusion struct {
	Resource
	AmountPaise int64 `json:"amount_paise"`
}

type Commercial struct {
	Version   int                 `json:"version"`
	Tier      string              `json:"tier"`
	Resources []ResourceInclusion `json:"resources"`
}

func (r Resource) Validate() error {
	hash, err := hex.DecodeString(r.SHA256)
	if !ID(r.ID) || r.Version < 1 || !ID(r.ReceiptID) || !bounded(r.Title, 200) || !bounded(r.Filename, 200) || path.Base(r.Filename) != r.Filename || strings.ContainsAny(r.Filename, "\\\r\n\x00") || r.Bytes < 1 || r.Bytes > 64<<20 || err != nil || len(hash) != 32 || strings.ToLower(r.SHA256) != r.SHA256 {
		return ErrValidation
	}
	if r.Kind != "legal_bundle" && r.Kind != "dictionary" && r.Kind != "bare_acts" {
		return ErrValidation
	}
	if r.MediaType != "application/pdf" && r.MediaType != "text/plain" && r.MediaType != "application/zip" {
		return ErrValidation
	}
	return nil
}

func (v Commercial) Validate(c Choice) error {
	if v.Version != 1 || c.Kind != "single" || len(c.Items) != 1 || c.Items[0].AmountPaise != 29900 {
		return ErrValidation
	}
	if v.Tier == "certificate" {
		if c.TotalPaise != 29900 || len(v.Resources) != 0 {
			return ErrValidation
		}
		return nil
	}
	if v.Tier != "resources" || c.TotalPaise != 39900 || len(v.Resources) != 3 {
		return ErrValidation
	}
	ids, kinds := map[string]bool{}, map[string]bool{}
	var sum int64
	for _, r := range v.Resources {
		if r.Resource.Validate() != nil || r.Nonproduction != c.Nonproduction || ids[r.ID] || kinds[r.Kind] || r.AmountPaise < 1 || r.AmountPaise > 10000 {
			return ErrValidation
		}
		ids[r.ID], kinds[r.Kind] = true, true
		sum += r.AmountPaise
	}
	if sum != 10000 {
		return ErrValidation
	}
	return nil
}

type ResourceAccess struct {
	Resource ResourceInclusion `json:"resource"`
	State    string            `json:"state"`
}

type ResourceGrant struct {
	ID           string    `json:"id"`
	DownloadPath string    `json:"download_path"`
	ExpiresAt    time.Time `json:"expires_at"`
}

type RefundInput struct {
	Reason  string `json:"reason"`
	Details string `json:"details"`
}

func (r RefundInput) Validate() error {
	if (r.Reason != "change_of_mind" && r.Reason != "duplicate" && r.Reason != "platform_failure") || !bounded(r.Details, 1000) {
		return ErrValidation
	}
	return nil
}

type RefundDecision struct {
	Approve bool   `json:"approve"`
	Reason  string `json:"reason"`
}

type Refund struct {
	ID          string     `json:"id,omitempty"`
	OrderID     string     `json:"order_id"`
	State       string     `json:"state"`
	Eligible    bool       `json:"eligible"`
	Reason      string     `json:"reason"`
	RequestedAt *time.Time `json:"requested_at,omitempty"`
}

type Invoice struct {
	ID                string `json:"id"`
	Kind              string `json:"kind"`
	Number            string `json:"number"`
	Status            string `json:"status"`
	DownloadPath      string `json:"download_path,omitempty"`
	DeliveryState     string `json:"delivery_state"`
	RelatedDocumentID string `json:"related_document_id,omitempty"`
}

type ResourceRepository interface {
	RegisterResource(context.Context, identity.Session, string, Resource) error
	Resources(context.Context, identity.Session, string) ([]ResourceAccess, error)
	GrantResource(context.Context, identity.Session, string, string, string) (ResourceGrant, error)
	RedeemResource(context.Context, identity.Session, string) (attachments.DownloadSource, error)
	RevalidateResource(context.Context, identity.Session, string, attachments.DownloadSource) error
}
