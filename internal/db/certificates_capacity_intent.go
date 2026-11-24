package db

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
)

type certificateCommandCapacityReference struct {
	Version           int    `json:"version"`
	RootID            string `json:"root_id"`
	RootIntentSHA256  string `json:"root_intent_sha256"`
	RootReceiptSHA256 string `json:"root_receipt_sha256"`
	Component         string `json:"component"`
	NodeID            string `json:"node_id"`
}

// The legacy proof does not account for unused graph obligations or protected heads.
func certificateLegacyHistory(h certificateHistory) error {
	for _, o := range h.Operations {
		var fields map[string]json.RawMessage
		if json.Unmarshal(o.Intent, &fields) != nil || fields == nil {
			return certificates.ErrRecovery
		}
		for field := range fields {
			if strings.EqualFold(field, "command") || strings.EqualFold(field, "capacity_graph") || strings.EqualFold(field, "capacity_v2") {
				return certificates.ErrRecovery
			}
		}
	}
	return nil
}

func decodeCertificateCommandIntent(o certificateOperation) (certificateIntent, error) {
	var in certificateIntent
	if recovery.DecodeCanonical(o.Intent, &in, certificates.MaxSnapshotBytes) != nil ||
		(o.State != "prepared" && o.State != "applied" && o.State != "confirmed") ||
		(o.State == "prepared") != (len(o.Result) == 0) ||
		len(o.Result) > certificates.MaxSnapshotBytes || (len(o.Result) != 0 && len(certificateReceipt(o)) > certificates.MaxSnapshotBytes) ||
		!certificateCapacityUUID(o.ID) || !certificateCapacityUUID(o.ActorID) || !certificateCapacityUUID(o.BatchID) || o.Epoch <= 0 ||
		in.ID != o.ID || in.Kind != o.Kind || in.ActorID != o.ActorID || in.BatchID != o.BatchID || in.TaskID != o.TaskID || in.Epoch != o.Epoch ||
		in.Authority.AccountID != o.ActorID || in.Authority.Issuer == "" || in.Authority.Subject == "" ||
		len(in.Request) == 0 || bytes.Equal(in.Request, []byte("null")) ||
		in.RequestSHA256 != certificateHash(in.Request) || !bytes.Equal(hashBytes(in.Request), o.Hash) ||
		len(in.Candidate) == 0 || bytes.Equal(in.Candidate, []byte("null")) ||
		!in.CreatedAt.Equal(o.CreatedAt) || !in.AdmittedAt.Equal(o.AdmittedAt) || !in.AdmissionUntil.Equal(o.AdmissionUntil) || !in.PreparedUntil.Equal(o.PreparedUntil) || !validCertificateWindow(in) ||
		(in.Command == nil) != (in.CapacityGraph == nil) ||
		(in.CapacityGraph == nil) == (in.CapacityV2 == nil) {
		return certificateIntent{}, certificates.ErrRecovery
	}
	if in.CapacityGraph != nil {
		var change certificates.Change
		g := in.CapacityGraph
		if recovery.DecodeCanonical(in.Request, &change, certificates.MaxSnapshotBytes) != nil || change.Validate() != nil || change.Key != o.ID || change.Kind != o.Kind || change.BatchID != o.BatchID || o.TaskID != "" {
			return certificateIntent{}, certificates.ErrRecovery
		}
		binding, err := certificateCommandBindingFor(*in.Command, o.ActorID, change)
		if err != nil || string(binding.Channel) != g.Channel || uint64(binding.ChannelGeneration) != g.ChannelGeneration {
			return certificateIntent{}, certificates.ErrRecovery
		}
		input := certificateCapacityInput{Change: change, ActorID: o.ActorID, SourceEpoch: o.Epoch, ChannelGeneration: g.ChannelGeneration, Enrollments: g.Enrollments, FinalizationID: g.FinalizationID}
		if checkCertificateCapacityGraph(*g, input) != nil || checkCertificateCommandCandidate(in, change) != nil {
			return certificateIntent{}, certificates.ErrRecovery
		}
	} else if checkCertificateCapacityReference(o, *in.CapacityV2) != nil {
		return certificateIntent{}, certificates.ErrRecovery
	}
	if o.State != "prepared" {
		var result certificateResult
		if recovery.DecodeCanonical(o.Result, &result, certificates.MaxSnapshotBytes) != nil || result.Receipt.OperationID != o.ID || result.Receipt.Revision > 1<<53-1 || (result.Receipt.ResourceID != "" && !certificateCapacityUUID(result.Receipt.ResourceID)) || !bytes.Equal(result.Data, in.Candidate) {
			return certificateIntent{}, certificates.ErrRecovery
		}
		if (result.Error == "" && result.Receipt.State != "confirmed") || (result.Error != "" && (result.Error != "operation_aborted" || result.Receipt.State != "rejected")) {
			return certificateIntent{}, certificates.ErrRecovery
		}
		if in.CapacityGraph != nil {
			var change certificates.Change
			if recovery.DecodeCanonical(in.Request, &change, certificates.MaxSnapshotBytes) != nil {
				return certificateIntent{}, certificates.ErrRecovery
			}
			resource := change.FamilyID
			if change.Kind == "finalize" {
				resource = change.Key
			}
			if result.Receipt.ResourceID != resource || result.Receipt.Revision != change.ExpectedRevision+1 {
				return certificateIntent{}, certificates.ErrRecovery
			}
		}
	}
	return in, nil
}

// These associations complement the original domain proof; they do not mint it.
func checkCertificateCommandCandidate(in certificateIntent, change certificates.Change) error {
	if change.ExpectedRevision == 1<<53-1 {
		return certificates.ErrRecovery
	}
	g := in.CapacityGraph
	if change.Kind == "finalize" {
		var f certificates.FinalizationSnapshot
		if recovery.DecodeCanonical(in.Candidate, &f, certificates.MaxSnapshotBytes) != nil || f.ID != in.ID || f.BatchID != in.BatchID || f.ActorID != in.ActorID || f.AuthorityRevision == 0 || f.Revision != change.ExpectedRevision+1 || f.CurriculumSHA256 != change.CurriculumSHA256 || f.CompletionDate != change.CompletionDate || f.ID != g.FinalizationID {
			return certificates.ErrRecovery
		}
		return nil
	}
	var c certificateCorrection
	if recovery.DecodeCanonical(in.Candidate, &c, certificates.MaxSnapshotBytes) != nil || c.FamilyID != change.FamilyID || c.FinalizationID != g.FinalizationID || c.Revision != change.ExpectedRevision || len(g.Enrollments) != 1 || c.StudentID != g.Enrollments[0].StudentID || !certificateCapacityUUID(c.IssueID) {
		return certificates.ErrRecovery
	}
	switch change.Kind {
	case "revoke":
		if c.Status == "valid" || c.Status == "pending" {
			return nil
		}
	case "reissue":
		if c.Status == "revoked" || c.Status == "held" {
			return nil
		}
	case "correct_name":
		if c.Status == "valid" || c.Status == "pending" || c.Status == "revoked" || c.Status == "held" {
			return nil
		}
	}
	return certificates.ErrRecovery
}

func checkCertificateCapacityReference(o certificateOperation, r certificateCommandCapacityReference) error {
	if r.Version != 2 || !certificateCapacityUUID(r.RootID) || r.RootID == o.ID || r.NodeID != o.ID || !certificateCapacityDigest(r.RootIntentSHA256) || !certificateCapacityDigest(r.RootReceiptSHA256) {
		return certificates.ErrRecovery
	}
	switch r.Component {
	case "domain":
		if certificateCapacityUUID(o.TaskID) && (o.Kind == "evaluate" || o.Kind == "render_reserve" || o.Kind == "render") {
			return nil
		}
	case "domain_completion":
		if o.Kind == "command_close" && o.TaskID == "" {
			return nil
		}
	case "arrival_fence":
		if o.Kind == "command_fence" && o.TaskID == "" {
			return nil
		}
	}
	return certificates.ErrRecovery
}

func decodeCertificateCommandCapacityUse(o certificateOperation) (certificateCommandCapacityReference, error) {
	in, err := decodeCertificateCommandIntent(o)
	if err != nil || in.CapacityV2 == nil {
		return certificateCommandCapacityReference{}, certificates.ErrRecovery
	}
	return *in.CapacityV2, nil
}

// The caller must separately prove this original's independent receipt membership.
func decodeConfirmedCertificateCommandGraph(o certificateOperation) (certificateCapacityGraph, error) {
	in, err := decodeCertificateCommandIntent(o)
	var result certificateResult
	if err != nil || in.CapacityGraph == nil || o.State != "confirmed" || recovery.DecodeCanonical(o.Result, &result, certificates.MaxSnapshotBytes) != nil || result.Error != "" || result.Receipt.OperationID != o.ID || result.Receipt.State != "confirmed" || !bytes.Equal(result.Data, in.Candidate) {
		return certificateCapacityGraph{}, certificates.ErrRecovery
	}
	return *in.CapacityGraph, nil
}
