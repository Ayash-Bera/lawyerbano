package db

import (
	"bytes"
	"encoding/json"
	"io"

	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
)

func decodeCertificateBrowserBody(raw string, required []string, optional string, out any) error {
	d := json.NewDecoder(bytes.NewReader([]byte(raw)))
	first, err := d.Token()
	if err != nil || first != json.Delim('{') {
		return certificates.ErrRecovery
	}
	allowed := map[string]bool{}
	for _, key := range required {
		allowed[key] = true
	}
	if optional != "" {
		allowed[optional] = true
	}
	seen := map[string]bool{}
	for d.More() {
		token, err := d.Token()
		key, ok := token.(string)
		if err != nil || !ok || !allowed[key] || seen[key] {
			return certificates.ErrRecovery
		}
		seen[key] = true
		var value json.RawMessage
		if d.Decode(&value) != nil || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return certificates.ErrRecovery
		}
	}
	last, err := d.Token()
	if err != nil || last != json.Delim('}') {
		return certificates.ErrRecovery
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return certificates.ErrRecovery
	}
	for _, key := range required {
		if !seen[key] {
			return certificates.ErrRecovery
		}
	}
	d = json.NewDecoder(bytes.NewReader([]byte(raw)))
	d.DisallowUnknownFields()
	if d.Decode(out) != nil || d.Decode(&extra) != io.EOF {
		return certificates.ErrRecovery
	}
	return nil
}

func decodeCertificateCommandChange(command recovery.CertificateCommandRequestV2) (certificates.Change, error) {
	if _, err := command.EnvelopeSHA256(); err != nil {
		return certificates.Change{}, certificates.ErrRecovery
	}
	c := certificates.Change{Key: command.OperationID, Kind: command.Kind, BatchID: command.BatchID, FamilyID: command.FamilyID}
	if command.Kind == "finalize" {
		var body struct {
			ExpectedRevision uint64 `json:"expected_revision"`
			CurriculumSHA256 string `json:"curriculum_sha256"`
			CompletionDate   string `json:"completion_date"`
		}
		if decodeCertificateBrowserBody(command.RequestBody, []string{"expected_revision", "curriculum_sha256", "completion_date"}, "", &body) != nil {
			return certificates.Change{}, certificates.ErrRecovery
		}
		c.ExpectedRevision, c.CurriculumSHA256, c.CompletionDate = body.ExpectedRevision, body.CurriculumSHA256, body.CompletionDate
	} else {
		var body struct {
			ExpectedRevision uint64 `json:"expected_revision"`
			Reason           string `json:"reason"`
			SourceRef        string `json:"source_ref"`
			Name             string `json:"name,omitempty"`
		}
		if decodeCertificateBrowserBody(command.RequestBody, []string{"expected_revision", "reason", "source_ref"}, "name", &body) != nil {
			return certificates.Change{}, certificates.ErrRecovery
		}
		c.ExpectedRevision, c.Reason, c.SourceRef, c.Name = body.ExpectedRevision, body.Reason, body.SourceRef, body.Name
	}
	if c.Validate() != nil {
		return certificates.Change{}, certificates.ErrRecovery
	}
	if _, err := recovery.Canonical(c, 32<<10); err != nil {
		return certificates.Change{}, certificates.ErrRecovery
	}
	return c, nil
}

// The raw body digest excludes header/path fields; the Change digest includes them.
func certificateCommandBindingFor(command recovery.CertificateCommandRequestV2, actor string, change certificates.Change) (recovery.ArrivalCommandBinding, error) {
	decoded, err := decodeCertificateCommandChange(command)
	if err != nil || actor != command.ActorID || decoded != change {
		return recovery.ArrivalCommandBinding{}, certificates.ErrRecovery
	}
	digest, err := command.EnvelopeSHA256()
	if err != nil {
		return recovery.ArrivalCommandBinding{}, err
	}
	binding := recovery.ArrivalCommandBinding{Version: 2, ActorID: actor, OperationID: command.OperationID, Channel: command.Channel, ChannelGeneration: command.ChannelGeneration, EnvelopeSHA256: digest}
	if binding.Validate() != nil {
		return recovery.ArrivalCommandBinding{}, certificates.ErrRecovery
	}
	return binding, nil
}
