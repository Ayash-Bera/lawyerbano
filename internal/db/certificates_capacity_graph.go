package db

import (
	"bytes"
	"sort"

	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/google/uuid"
)

type certificateCapacityGraph struct {
	Version                int                       `json:"version"`
	RootOperationID        string                    `json:"root_operation_id"`
	ActorID                string                    `json:"actor_id"`
	BatchID                string                    `json:"batch_id"`
	FinalizationID         string                    `json:"finalization_id"`
	Kind                   string                    `json:"kind"`
	SourceEpoch            int64                     `json:"source_epoch"`
	Channel                string                    `json:"channel"`
	ChannelGeneration      uint64                    `json:"channel_generation"`
	SealedEnrollmentSHA256 string                    `json:"sealed_enrollment_sha256"`
	SealedEnrollmentCount  int                       `json:"sealed_enrollment_count"`
	Enrollments            []certificates.Enrollment `json:"enrollments"`
	Nodes                  []certificateCapacityNode `json:"nodes"`
	ArrivalFence           certificateCapacityFence  `json:"arrival_fence"`
	TotalOperations        int                       `json:"total_operations"`
	TotalReceipts          int                       `json:"total_receipts"`
}

type certificateCapacityNode struct {
	OriginalID string                     `json:"original_id"`
	Kind       string                     `json:"kind"`
	TaskID     string                     `json:"task_id"`
	Component  string                     `json:"component"`
	Binding    certificateCapacityBinding `json:"binding"`
}

type certificateCapacityBinding struct {
	Kind              string                       `json:"kind"`
	FixedRequest      *certificateCapacityRequest  `json:"fixed_request,omitempty"`
	AllocatedArtifact *certificateCapacityArtifact `json:"allocated_artifact,omitempty"`
	TerminalInventory *certificateCapacityTerminal `json:"terminal_inventory,omitempty"`
}

type certificateCapacityRequest struct {
	RequestSHA256 string `json:"request_sha256"`
}

type certificateCapacityArtifact struct {
	EvaluationOperationID string `json:"evaluation_operation_id"`
	IssueID               string `json:"issue_id"`
}

type certificateCapacityTerminal struct {
	RootOperationID string `json:"root_operation_id"`
}

type certificateCapacityFence struct {
	Version           int    `json:"version"`
	Component         string `json:"component"`
	Kind              string `json:"kind"`
	ActorID           string `json:"actor_id"`
	Channel           string `json:"channel"`
	ChannelGeneration uint64 `json:"channel_generation"`
	Operations        int    `json:"operations"`
	Receipts          int    `json:"receipts"`
}

type certificateCapacityInput struct {
	Change            certificates.Change
	ActorID           string
	SourceEpoch       int64
	ChannelGeneration uint64
	Enrollments       []certificates.Enrollment
	FinalizationID    string
}

// The caller must independently prove this complete vector under the original
// purchase and current domain guards. Canonical encoding supplies no authority.
func buildCertificateCapacityGraph(in certificateCapacityInput) (certificateCapacityGraph, error) {
	var g certificateCapacityGraph
	c := in.Change
	if c.Validate() != nil || !certificateCapacityUUID(c.Key) || !certificateCapacityUUID(c.BatchID) || !certificateCapacityUUID(in.ActorID) || in.SourceEpoch <= 0 || in.ChannelGeneration == 0 || in.ChannelGeneration > 1<<53-1 || in.Enrollments == nil || len(in.Enrollments) > 500 {
		return g, certificates.ErrValidation
	}
	if c.Kind == "finalize" {
		if in.FinalizationID != c.Key {
			return g, certificates.ErrValidation
		}
	} else if len(in.Enrollments) != 1 || !certificateCapacityUUID(in.FinalizationID) {
		return g, certificates.ErrValidation
	}
	if (c.Kind == "reissue" || c.Kind == "correct_name") && c.ExpectedRevision == 1<<53-1 {
		return g, certificates.ErrValidation
	}
	members := append([]certificates.Enrollment{}, in.Enrollments...)
	students := make(map[string]bool, len(members))
	previous := ""
	for _, e := range members {
		if !certificateCapacityUUID(e.ID) || e.ID != e.OrderID || e.ID <= previous || e.BatchID != c.BatchID || !certificateCapacityUUID(e.StudentID) || students[e.StudentID] || !certificateCapacityDigest(e.CaptureSHA256) {
			return g, certificates.ErrValidation
		}
		previous = e.ID
		students[e.StudentID] = true
	}
	if c.Kind != "finalize" && c.FamilyID != certificateTaskID(members[0].ID, "family", certificates.CertificateType) {
		return g, certificates.ErrValidation
	}
	seal := certificateJSON(struct {
		Version         int                       `json:"version"`
		RootOperationID string                    `json:"root_operation_id"`
		BatchID         string                    `json:"batch_id"`
		Enrollments     []certificates.Enrollment `json:"enrollments"`
	}{1, c.Key, c.BatchID, members})
	channel := "certificate-family"
	if c.Kind == "finalize" {
		channel = "certificate-finalize"
	}
	g = certificateCapacityGraph{Version: 1, RootOperationID: c.Key, ActorID: in.ActorID, BatchID: c.BatchID, FinalizationID: in.FinalizationID, Kind: c.Kind, SourceEpoch: in.SourceEpoch, Channel: channel, ChannelGeneration: in.ChannelGeneration, SealedEnrollmentSHA256: certificateHash(seal), SealedEnrollmentCount: len(members), Enrollments: members}
	g.ArrivalFence = certificateCapacityFence{Version: 1, Component: "arrival_fence", Kind: "command_fence", ActorID: g.ActorID, Channel: channel, ChannelGeneration: in.ChannelGeneration, Operations: 1, Receipts: 2}
	addFixed := func(id, kind, task string, request any) {
		g.Nodes = append(g.Nodes, certificateCapacityNode{OriginalID: id, Kind: kind, TaskID: task, Component: "domain", Binding: certificateCapacityBinding{Kind: "fixed_request", FixedRequest: &certificateCapacityRequest{RequestSHA256: certificateHash(certificateJSON(request))}}})
	}
	addLearner := func(task string, body certificateTask) {
		evaluation := certificateTaskID(task, "operation", "evaluate")
		addFixed(evaluation, "evaluate", task, body)
		issue := certificateTaskID(evaluation, "issue", certificates.CertificateType)
		render := certificateTaskID(evaluation, "render", issue)
		for _, kind := range []string{"render_reserve", "render"} {
			g.Nodes = append(g.Nodes, certificateCapacityNode{OriginalID: certificateTaskID(render, "operation", kind), Kind: kind, TaskID: render, Component: "domain", Binding: certificateCapacityBinding{Kind: "allocated_artifact", AllocatedArtifact: &certificateCapacityArtifact{EvaluationOperationID: evaluation, IssueID: issue}}})
		}
	}
	addFixed(c.Key, c.Kind, "", c)
	if c.Kind == "finalize" {
		pages := (len(members) + 19) / 20
		if pages == 0 {
			pages = 1
		}
		for page := 0; page < pages; page++ {
			task, after := c.Key, ""
			if page > 0 {
				after = members[page*20-1].ID
				task = certificateTaskID(c.Key, "page", after)
			}
			addFixed(certificateTaskID(task, "operation", "evaluate"), "evaluate", task, certificateTask{FinalizationID: c.Key, After: after})
		}
		for _, e := range members {
			addLearner(certificateTaskID(c.Key, "enrollment", e.ID), certificateTask{FinalizationID: c.Key, EnrollmentID: e.ID})
		}
	} else if c.Kind != "revoke" {
		addLearner(certificateTaskID(c.Key, "replacement", c.FamilyID), certificateTask{FinalizationID: in.FinalizationID, EnrollmentID: members[0].ID, FamilyID: c.FamilyID, Name: c.Name, ExpectedRevision: c.ExpectedRevision + 1})
	}
	g.Nodes = append(g.Nodes, certificateCapacityNode{OriginalID: certificateTaskID(c.Key, "operation", "command_close"), Kind: "command_close", Component: "domain_completion", Binding: certificateCapacityBinding{Kind: "terminal_inventory", TerminalInventory: &certificateCapacityTerminal{RootOperationID: c.Key}}})
	sort.Slice(g.Nodes, func(i, j int) bool { return g.Nodes[i].OriginalID < g.Nodes[j].OriginalID })
	for i, node := range g.Nodes {
		if i > 0 && node.OriginalID == g.Nodes[i-1].OriginalID {
			return certificateCapacityGraph{}, certificates.ErrConflict
		}
	}
	g.TotalOperations = len(g.Nodes) + g.ArrivalFence.Operations
	g.TotalReceipts = g.TotalOperations * 2
	if g.TotalOperations > 500 || len(certificateJSON(g)) > certificates.MaxSnapshotBytes {
		return certificateCapacityGraph{}, certificates.ErrUnavailable
	}
	return g, nil
}

func checkCertificateCapacityGraph(g certificateCapacityGraph, in certificateCapacityInput) error {
	expected, err := buildCertificateCapacityGraph(in)
	if err != nil {
		return err
	}
	if !bytes.Equal(certificateJSON(g), certificateJSON(expected)) {
		return certificates.ErrRecovery
	}
	return nil
}

func certificateCapacityUUID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id != uuid.Nil && id.String() == value
}

func certificateCapacityDigest(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' && r < 'a' || r > 'f' {
			return false
		}
	}
	return true
}
