package recovery

import (
	"encoding/json"
	"unicode/utf8"
)

type CertificateCommandRequestV2 struct {
	Version           int            `json:"version"`
	ActorID           string         `json:"actor_id"`
	Channel           CommandChannel `json:"channel"`
	OperationID       string         `json:"operation_id"`
	BatchID           string         `json:"batch_id"`
	FamilyID          string         `json:"family_id,omitempty"`
	Kind              string         `json:"kind"`
	ChannelGeneration int64          `json:"channel_generation"`
	RequestSHA256     string         `json:"request_sha256"`
	RequestBody       string         `json:"request_body"`
}

func (v CertificateCommandRequestV2) Validate() error {
	if v.Version != 2 || !validID(v.ActorID) || !validID(v.OperationID) || !validID(v.BatchID) || v.ChannelGeneration < 1 || v.ChannelGeneration > MaxCommandGeneration || !validDigest(v.RequestSHA256) || len(v.RequestBody) == 0 || len(v.RequestBody) > 16<<10 || !utf8.ValidString(v.RequestBody) || !json.Valid([]byte(v.RequestBody)) || DigestBytes([]byte(v.RequestBody)) != v.RequestSHA256 {
		return ErrHeld
	}
	if v.Channel == CertificateFinalize && v.Kind == "finalize" && v.FamilyID == "" {
		return nil
	}
	if v.Channel == CertificateFamily && validID(v.FamilyID) && (v.Kind == "revoke" || v.Kind == "reissue" || v.Kind == "correct_name") {
		return nil
	}
	return ErrHeld
}

func (v CertificateCommandRequestV2) EnvelopeSHA256() (string, error) {
	if v.Validate() != nil {
		return "", ErrHeld
	}
	raw, err := Canonical(v, 32<<10)
	if err != nil {
		return "", err
	}
	return DigestBytes(raw), nil
}

func DecodeCertificateCommandRequestV2(raw []byte) (CertificateCommandRequestV2, error) {
	var v CertificateCommandRequestV2
	if DecodeCanonical(raw, &v, 32<<10) != nil || v.Validate() != nil {
		return CertificateCommandRequestV2{}, ErrHeld
	}
	return v, nil
}
