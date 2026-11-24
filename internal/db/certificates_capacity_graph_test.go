package db

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
)

func certificateGraphFixture(n int) certificateCapacityInput {
	in := certificateCapacityInput{
		Change:  certificates.Change{Key: "10000000-0000-4000-8000-000000000001", Kind: "finalize", BatchID: "20000000-0000-4000-8000-000000000001", CurriculumSHA256: strings.Repeat("a", 64), CompletionDate: "2026-01-01"},
		ActorID: "30000000-0000-4000-8000-000000000001", SourceEpoch: 1, ChannelGeneration: 1,
		Enrollments: []certificates.Enrollment{}, FinalizationID: "10000000-0000-4000-8000-000000000001",
	}
	for i := 1; i <= n; i++ {
		id := fmt.Sprintf("40000000-0000-4000-8000-%012d", i)
		in.Enrollments = append(in.Enrollments, certificates.Enrollment{ID: id, OrderID: id, StudentID: fmt.Sprintf("50000000-0000-4000-8000-%012d", i), BatchID: in.Change.BatchID, CaptureSHA256: strings.Repeat("b", 64)})
	}
	return in
}

func TestCertificateCapacityGraphClosedCosts(t *testing.T) {
	for _, tc := range []struct{ n, operations, pages int }{{0, 4, 1}, {1, 7, 1}, {20, 64, 1}, {21, 68, 2}} {
		t.Run(fmt.Sprint(tc.n), func(t *testing.T) {
			in := certificateGraphFixture(tc.n)
			g, err := buildCertificateCapacityGraph(in)
			if err != nil || g.TotalOperations != tc.operations || g.TotalReceipts != 2*tc.operations || len(g.Nodes)+1 != tc.operations || g.SealedEnrollmentCount != tc.n {
				t.Fatal("complete graph cost", g.TotalOperations, g.TotalReceipts, err)
			}
			fixed, artifact, terminal, pages := 0, 0, 0, 0
			for _, node := range g.Nodes {
				switch node.Binding.Kind {
				case "fixed_request":
					fixed++
					if node.Binding.FixedRequest == nil || !certificateCapacityDigest(node.Binding.FixedRequest.RequestSHA256) || node.Binding.AllocatedArtifact != nil || node.Binding.TerminalInventory != nil {
						t.Fatal("open fixed request", node)
					}
					if node.Kind == "evaluate" {
						for _, after := range []string{"", "40000000-0000-4000-8000-000000000020"} {
							if node.Binding.FixedRequest.RequestSHA256 == certificateHash(certificateJSON(certificateTask{FinalizationID: in.Change.Key, After: after})) {
								pages++
								if after != "" && node.TaskID != certificateTaskID(in.Change.Key, "page", after) {
									t.Fatal("continuation lost original last member", node)
								}
							}
						}
					}
				case "allocated_artifact":
					artifact++
					b := node.Binding.AllocatedArtifact
					if b == nil || !certificateCapacityUUID(b.EvaluationOperationID) || !certificateCapacityUUID(b.IssueID) || node.Binding.FixedRequest != nil || node.Binding.TerminalInventory != nil || (node.Kind != "render_reserve" && node.Kind != "render") {
						t.Fatal("future bytes treated as root-known request", node)
					}
				case "terminal_inventory":
					terminal++
					if node.Kind != "command_close" || node.Component != "domain_completion" || node.Binding.TerminalInventory == nil || node.Binding.TerminalInventory.RootOperationID != in.Change.Key || node.Binding.FixedRequest != nil || node.Binding.AllocatedArtifact != nil {
						t.Fatal("terminal binding", node)
					}
				default:
					t.Fatal("unknown node binding", node)
				}
			}
			if fixed != 1+tc.pages+tc.n || artifact != 2*tc.n || terminal != 1 || pages != tc.pages {
				t.Fatal("missing or extra branch", fixed, artifact, terminal, pages)
			}
			if g.ArrivalFence != (certificateCapacityFence{Version: 1, Component: "arrival_fence", Kind: "command_fence", ActorID: in.ActorID, Channel: "certificate-finalize", ChannelGeneration: 1, Operations: 1, Receipts: 2}) {
				t.Fatal("single counted fence obligation", g.ArrivalFence)
			}
			original := certificateJSON(g)
			if tc.n > 0 {
				in.Enrollments[0].CaptureSHA256 = strings.Repeat("c", 64)
				if !bytes.Equal(original, certificateJSON(g)) {
					t.Fatal("input mutation changed retained graph")
				}
			}
		})
	}
	for _, kind := range []string{"revoke", "reissue", "correct_name"} {
		in := certificateGraphFixture(1)
		in.Change = certificates.Change{Key: in.Change.Key, Kind: kind, BatchID: in.Change.BatchID, FamilyID: certificateTaskID(in.Enrollments[0].ID, "family", certificates.CertificateType), ExpectedRevision: 4, Reason: "TEST ONLY", SourceRef: "TEST ONLY"}
		if kind == "correct_name" {
			in.Change.Name = "TEST ONLY corrected name"
		}
		g, err := buildCertificateCapacityGraph(in)
		want := 6
		if kind == "revoke" {
			want = 3
		}
		if err != nil || g.Channel != "certificate-family" || g.TotalOperations != want || g.TotalReceipts != 2*want {
			t.Fatal("family graph cost", kind, g.TotalOperations, err)
		}
		if kind != "revoke" {
			found := false
			for _, node := range g.Nodes {
				if node.Kind == "evaluate" {
					want := certificateHash(certificateJSON(certificateTask{FinalizationID: in.FinalizationID, EnrollmentID: in.Enrollments[0].ID, FamilyID: in.Change.FamilyID, Name: in.Change.Name, ExpectedRevision: 5}))
					found = node.Binding.FixedRequest != nil && node.Binding.FixedRequest.RequestSHA256 == want
				}
			}
			if !found {
				t.Fatal("replacement omitted original family revision or name", kind)
			}
		}
	}
}

func TestCertificateCapacityGraphRejectsAlteredMembershipAndBounds(t *testing.T) {
	for name, mutate := range map[string]func(*certificateCapacityInput){
		"nil vector":        func(in *certificateCapacityInput) { in.Enrollments = nil },
		"wrong batch":       func(in *certificateCapacityInput) { in.Enrollments[0].BatchID = in.ActorID },
		"wrong order":       func(in *certificateCapacityInput) { in.Enrollments[0].OrderID = in.ActorID },
		"nil member":        func(in *certificateCapacityInput) { in.Enrollments[0].ID = "00000000-0000-0000-0000-000000000000" },
		"duplicate student": func(in *certificateCapacityInput) { in.Enrollments[1].StudentID = in.Enrollments[0].StudentID },
		"duplicate order":   func(in *certificateCapacityInput) { in.Enrollments[1] = in.Enrollments[0] },
		"unsorted": func(in *certificateCapacityInput) {
			in.Enrollments[0], in.Enrollments[1] = in.Enrollments[1], in.Enrollments[0]
		},
		"unknown capture":      func(in *certificateCapacityInput) { in.Enrollments[0].CaptureSHA256 = "" },
		"noncanonical capture": func(in *certificateCapacityInput) { in.Enrollments[0].CaptureSHA256 = strings.Repeat("B", 64) },
		"wrong finalization":   func(in *certificateCapacityInput) { in.FinalizationID = in.ActorID },
		"unknown kind":         func(in *certificateCapacityInput) { in.Change.Kind = "restore" },
		"unknown actor":        func(in *certificateCapacityInput) { in.ActorID = "" },
		"source epoch":         func(in *certificateCapacityInput) { in.SourceEpoch = 0 },
		"generation zero":      func(in *certificateCapacityInput) { in.ChannelGeneration = 0 },
		"generation overflow":  func(in *certificateCapacityInput) { in.ChannelGeneration = 1 << 53 },
	} {
		t.Run(name, func(t *testing.T) {
			in := certificateGraphFixture(2)
			mutate(&in)
			if _, err := buildCertificateCapacityGraph(in); err == nil {
				t.Fatal("invalid original input accepted")
			}
			if _, err := buildCertificateCapacityGraph(certificateGraphFixture(2)); err != nil {
				t.Fatal("restored original refused", err)
			}
		})
	}
	for _, n := range []int{150, 165, 500, 501} {
		if _, err := buildCertificateCapacityGraph(certificateGraphFixture(n)); err == nil {
			t.Fatal("unchanged byte/count bounds exceeded", n)
		}
	}
	if _, err := buildCertificateCapacityGraph(certificateGraphFixture(1)); err != nil {
		t.Fatal("restored bounded input", err)
	}
	for _, invalid := range []string{"member", "family", "revision"} {
		in := certificateGraphFixture(1)
		in.Change = certificates.Change{Key: in.Change.Key, Kind: "reissue", BatchID: in.Change.BatchID, FamilyID: certificateTaskID(in.Enrollments[0].ID, "family", certificates.CertificateType), ExpectedRevision: 1, Reason: "TEST ONLY", SourceRef: "TEST ONLY"}
		switch invalid {
		case "member":
			in.Enrollments[0].ID = "not-a-uuid"
		case "family":
			in.Change.FamilyID = in.ActorID
		case "revision":
			in.Change.ExpectedRevision = 1<<53 - 1
		}
		if _, err := buildCertificateCapacityGraph(in); err == nil {
			t.Fatal("invalid family input accepted", invalid)
		}
	}
}

func TestCertificateCapacityGraphChecksExactOriginalVariants(t *testing.T) {
	in := certificateGraphFixture(1)
	original, err := buildCertificateCapacityGraph(in)
	if err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*certificateCapacityGraph){
		"root":            func(g *certificateCapacityGraph) { g.RootOperationID = in.ActorID },
		"finalization":    func(g *certificateCapacityGraph) { g.FinalizationID = in.ActorID },
		"epoch":           func(g *certificateCapacityGraph) { g.SourceEpoch++ },
		"generation":      func(g *certificateCapacityGraph) { g.ChannelGeneration++ },
		"seal":            func(g *certificateCapacityGraph) { g.SealedEnrollmentSHA256 = strings.Repeat("c", 64) },
		"member":          func(g *certificateCapacityGraph) { g.Enrollments[0].CaptureSHA256 = strings.Repeat("c", 64) },
		"count":           func(g *certificateCapacityGraph) { g.SealedEnrollmentCount++ },
		"missing node":    func(g *certificateCapacityGraph) { g.Nodes = g.Nodes[1:] },
		"duplicate node":  func(g *certificateCapacityGraph) { g.Nodes = append(g.Nodes, g.Nodes[0]) },
		"node ordering":   func(g *certificateCapacityGraph) { g.Nodes[0], g.Nodes[1] = g.Nodes[1], g.Nodes[0] },
		"unknown binding": func(g *certificateCapacityGraph) { g.Nodes[0].Binding.Kind = "unrestricted" },
		"mixed binding": func(g *certificateCapacityGraph) {
			g.Nodes[0].Binding.FixedRequest = &certificateCapacityRequest{RequestSHA256: strings.Repeat("c", 64)}
			g.Nodes[0].Binding.TerminalInventory = &certificateCapacityTerminal{RootOperationID: in.Change.Key}
		},
		"second fence":  func(g *certificateCapacityGraph) { g.ArrivalFence.Operations++ },
		"foreign fence": func(g *certificateCapacityGraph) { g.ArrivalFence.ActorID = in.Change.BatchID },
		"false credit":  func(g *certificateCapacityGraph) { g.TotalOperations--; g.TotalReceipts -= 2 },
	} {
		t.Run(name, func(t *testing.T) {
			var changed certificateCapacityGraph
			if err := certificateDecode(certificateJSON(original), &changed); err != nil {
				t.Fatal(err)
			}
			mutate(&changed)
			if err := checkCertificateCapacityGraph(changed, in); err == nil {
				t.Fatal("altered graph accepted")
			}
			if err := checkCertificateCapacityGraph(original, in); err != nil {
				t.Fatal("restored graph refused", err)
			}
		})
	}
}
