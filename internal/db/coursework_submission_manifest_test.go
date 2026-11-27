package db

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
)

func TestSubmissionOriginalManifestProvenance(t *testing.T) {
	id := "10000000-0000-4000-8000-000000000001"
	second := "10000000-0000-4000-8000-000000000002"
	now := time.Now().UTC()
	out := coursework.Submission{ID: id, AssignmentID: id, BatchID: id, OwnerID: id, Revision: 2, AssignmentRevision: 7, ReceivedAt: now, OpensAt: now.Add(-time.Hour), DueAt: now.Add(time.Hour), Files: []coursework.SubmissionFile{{ReceiptID: id, Bytes: 3, ReceivedAt: now.Add(-time.Minute)}, {ReceiptID: second, Bytes: 4, ReceivedAt: now.Add(-time.Minute)}}}
	input := coursework.SubmissionInput{ExpectedRevision: 1, AssignmentRevision: 7, Receipts: []string{id, second}}
	digest, err := courseworkHash("submission_commit", id, input)
	if err != nil {
		t.Fatal(err)
	}
	result := coursework.SubmissionOperation{ID: id, Status: "confirmed", SubmissionID: id, AssignmentID: id, BatchID: id, Revision: 2, AssignmentRevision: 7}
	body, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if !submissionManifestMatches(out, id, 2, 7, digest, body) {
		t.Fatal("complete original manifest refused")
	}
	for _, name := range []string{"assignment", "revision", "pinned_assignment", "position", "receipt", "bytes", "count", "window", "future_receipt", "operation", "result", "digest"} {
		t.Run(name, func(t *testing.T) {
			v := out
			v.Files = append([]coursework.SubmissionFile{}, out.Files...)
			op, count, hash, response := id, 2, digest, body
			switch name {
			case "assignment":
				v.AssignmentID = second
			case "revision":
				v.Revision++
			case "pinned_assignment":
				v.AssignmentRevision++
			case "position":
				v.Files[0], v.Files[1] = v.Files[1], v.Files[0]
			case "receipt":
				v.Files[1].ReceiptID = id
			case "bytes":
				v.Files[0].Bytes++
			case "count":
				count++
			case "window":
				v.ReceivedAt = v.DueAt
			case "future_receipt":
				v.Files[0].ReceivedAt = v.ReceivedAt.Add(time.Second)
			case "operation":
				op = second
			case "result":
				response = []byte(`{}`)
			case "digest":
				hash = make([]byte, 32)
			}
			if submissionManifestMatches(v, op, count, 7, hash, response) {
				t.Fatal("changed original manifest accepted")
			}
		})
	}
	// Historical validation uses the pinned admission window, never the current clock.
	out.OpensAt = out.OpensAt.Add(-24 * time.Hour)
	out.DueAt = out.DueAt.Add(-24 * time.Hour)
	out.ReceivedAt = out.ReceivedAt.Add(-24 * time.Hour)
	for i := range out.Files {
		out.Files[i].ReceivedAt = out.Files[i].ReceivedAt.Add(-24 * time.Hour)
	}
	if !submissionManifestMatches(out, id, 2, 7, digest, body) {
		t.Fatal("restored historical original refused")
	}
}

func TestSubmissionGrantSessionAndSourceIdentity(t *testing.T) {
	now := time.Now()
	id := "10000000-0000-4000-8000-000000000001"
	session := identity.Session{ID: id, Generation: 2, AccessHash: [32]byte{3}, PasswordResetBaseline: "reset"}
	session.Account.ID = id
	source := attachments.DownloadSource{SubmissionID: id, SubmissionRevision: 4, Receipt: attachments.Receipt{ID: id, Binding: attachments.Binding{Purpose: attachments.Submission, OwnerID: id, BatchID: id, AssignmentID: id, AssignmentRevision: 7}}}
	g := submissionGrantRecord{account: id, session: id, batch: id, assignment: id, owner: id, reset: "reset", generation: 2, assignmentRevision: 7, sessionHash: append([]byte{}, session.AccessHash[:]...), outcome: attachments.SubmissionGrantOutcome{OperationID: id, SubmissionID: id, SubmissionRevision: 4, ReceiptID: id, IssuedAt: now, ExpiresAt: now.Add(time.Minute)}}
	if !g.matchesSession(session) || !submissionGrantSource(g, source) {
		t.Fatal("original grant refused")
	}
	for _, name := range []string{"session", "account", "generation", "hash", "reset", "assignment", "assignment_revision", "owner", "batch", "submission", "revision", "receipt", "purpose"} {
		t.Run(name, func(t *testing.T) {
			s, v := session, source
			switch name {
			case "session":
				s.ID = "other"
			case "account":
				s.Account.ID = "other"
			case "generation":
				s.Generation++
			case "hash":
				s.AccessHash[0]++
			case "reset":
				s.PasswordResetBaseline = "other"
			case "assignment":
				v.Receipt.Binding.AssignmentID = "other"
			case "assignment_revision":
				v.Receipt.Binding.AssignmentRevision++
			case "owner":
				v.Receipt.Binding.OwnerID = "other"
			case "batch":
				v.Receipt.Binding.BatchID = "other"
			case "submission":
				v.SubmissionID = "other"
			case "revision":
				v.SubmissionRevision++
			case "receipt":
				v.Receipt.ID = "other"
			case "purpose":
				v.Receipt.Binding.Purpose = attachments.Material
			}
			if g.matchesSession(s) && submissionGrantSource(g, v) {
				t.Fatal("changed grant identity accepted")
			}
		})
	}
	if g.outcomeAt(now).State != "issued" || g.outcomeAt(g.outcome.ExpiresAt).State != "expired" {
		t.Fatal("incorrect expiry boundary")
	}
	g.consumed = &now
	if g.outcomeAt(g.outcome.ExpiresAt).State != "consumed" {
		t.Fatal("recovery lost consumed outcome")
	}
	body, err := json.Marshal(g.outcomeAt(now))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if json.Unmarshal(body, &fields) != nil || len(fields) != 7 {
		t.Fatal("recovery exposed credential fields", string(body))
	}
}
