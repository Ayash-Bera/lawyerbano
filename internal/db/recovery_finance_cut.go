package db

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
)

type reviewHistoryCut struct {
	VerificationEpoch int64  `json:"verification_epoch"`
	FinancialRevision int64  `json:"financial_revision"`
	HistorySHA256     string `json:"history_sha256"`
}

func (p reviewProof) historyCut() (reviewHistoryCut, error) {
	if !p.verified || p.security.Epoch < 1 || p.security.Epoch != p.financial.Epoch || p.financial.Revision < 1 {
		return reviewHistoryCut{}, checkout.ErrRecovery
	}
	for _, o := range p.financial.Operations {
		if o.State != "confirmed" {
			return reviewHistoryCut{}, checkout.ErrRecovery
		}
	}
	bytes, err := json.Marshal(struct {
		Version   string
		Security  securityHistory
		Financial financialHistory
	}{"lawyerbano.financial-history-cut.v1", p.security, p.financial})
	if err != nil {
		return reviewHistoryCut{}, checkout.ErrRecovery
	}
	digest := sha256.Sum256(bytes)
	return reviewHistoryCut{p.financial.Epoch, p.financial.Revision, hex.EncodeToString(digest[:])}, nil
}
