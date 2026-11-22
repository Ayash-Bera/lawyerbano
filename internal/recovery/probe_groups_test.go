package recovery

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"testing"
)

func probeGroupsFixture(t *testing.T, count int) ([]TableImage, []ProbeFieldPart) {
	t.Helper()
	schema, _ := probeRow(t, []byte{1})
	task := "3904b686-34fd-473b-8dfa-c7d10f858782"
	op := "5710f7f1-96dd-4cab-ad61-c41583c75a16"
	selected := make([]byte, count*MaxProbeFieldBytes-17)
	for i := range selected {
		selected[i] = byte(i/MaxProbeFieldBytes + 1)
	}
	presentation := []byte("original local presentation")
	descriptor := func(kind, domain string, body []byte) probeGroupDescriptor {
		d := probeGroupDescriptor{kind, strconv.Itoa(len(body)), DigestBytes(body), probeDomainHash(domain, body), []string{}}
		for start := 0; start < len(body); start += MaxProbeFieldBytes {
			d.ChunkSHA256 = append(d.ChunkSHA256, DigestBytes(body[start:min(start+MaxProbeFieldBytes, len(body))]))
		}
		return d
	}
	h := probeGroupHeader{SchemaVersion: "1", Selected: descriptor("selected_delivery", "selected-delivery-v1", selected), Presentation: descriptor("local_presentation", "local-presentation-v1", presentation)}
	header, err := Canonical(h, 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	commitment := probeGroupCommitment{Version: 1, ParentTaskID: task, ParentEnvelopeSHA256: DigestBytes([]byte("envelope")), ParentSHA256: DigestBytes([]byte("parent")), HeaderSHA256: probeDomainHash("probe-preparation-v1", header), HeaderBytesSHA256: DigestBytes(header), HeaderBytes: len(header), SelectedSHA256: h.Selected.DomainSHA256, PresentationSHA256: h.Presentation.DomainSHA256}
	request, _ := Canonical(commitment, MaxRowBytes)
	intent, _ := json.Marshal(map[string]any{"operation_id": op, "kind": "media_probe_preparation", "resource_kind": "media_task", "resource_id": task, "request": json.RawMessage(request)})
	result, _ := json.Marshal(map[string]any{"data": json.RawMessage(request)})
	operations := TableImage{Schema: TableSchema{Version: 1, Name: "live_operations", Domain: Live, Columns: []Column{{Name: "id", Type: UUIDColumn}, {Name: "kind", Type: TextColumn}, {Name: "resource_id", Type: UUIDColumn}, {Name: "state", Type: TextColumn}, {Name: "intent_body", Type: BytesColumn}, {Name: "result_body", Type: BytesColumn}}, PrimaryKey: []string{"id"}, ConstraintDigest: DigestBytes([]byte("constraints"))}, Rows: [][]Cell{{{Text: op}, {Text: "media_probe_preparation"}, {Text: task}, {Text: "confirmed"}, {Text: `\x` + hex.EncodeToString(intent)}, {Text: `\x` + hex.EncodeToString(result)}}}}
	progress := TableImage{Schema: schema, Rows: [][]Cell{}}
	parts := []ProbeFieldPart{}
	for _, item := range []struct {
		kind, chunk string
		body        []byte
	}{{"probe_header", "header", header}, {"probe_descriptor", "selected_delivery", selected}, {"probe_descriptor", "local_presentation", presentation}} {
		chunks := (len(item.body) + MaxProbeFieldBytes - 1) / MaxProbeFieldBytes
		for index, start := 0, 0; start < len(item.body); index, start = index+1, start+MaxProbeFieldBytes {
			body := item.body[start:min(start+MaxProbeFieldBytes, len(item.body))]
			_, row := probeRow(t, body)
			row[0].Text = DigestBytes([]byte(fmt.Sprintf("%s/%d", item.chunk, index)))
			row[3].Text = item.kind
			row[4].Text = item.chunk
			row[5].Text = strconv.Itoa(chunks)
			row[6].Text = strconv.Itoa(len(item.body))
			row[7].Text = strconv.Itoa(index)
			if item.kind == "probe_descriptor" {
				var ps []ProbeFieldPart
				row, ps, err = SplitProbeField(schema, row)
				if err != nil {
					t.Fatal(err)
				}
				parts = append(parts, ps...)
			}
			progress.Rows = append(progress.Rows, row)
		}
	}
	return []TableImage{operations, progress}, parts
}

func TestRecoveryProbeGroupsFullOriginalPreparation(t *testing.T) {
	for count := 1; count <= 8; count++ {
		t.Run(strconv.Itoa(count), func(t *testing.T) {
			tables, parts := probeGroupsFixture(t, count)
			if err := ValidateProbeGroups(tables, parts...); err != nil {
				t.Fatal("complete original preparation rejected", err)
			}
		})
	}
}
func TestRecoveryProbeGroupsOriginalMembershipRefusals(t *testing.T) {
	for _, mode := range []string{"missing_part", "duplicate", "reordered", "mixed_inline", "whole_group", "whole_preparation", "missing_operation", "changed_commitment", "missing_binary_part"} {
		t.Run(mode, func(t *testing.T) {
			tables, parts := probeGroupsFixture(t, 2)
			rows := tables[1].Rows
			switch mode {
			case "missing_part":
				tables[1].Rows = append(rows[:2], rows[3:]...)
			case "duplicate":
				tables[1].Rows = append(rows, rows[1])
			case "reordered":
				for _, index := range []int{1, 2} {
					original, err := JoinProbeField(tables[1].Schema, rows[index], func() []ProbeFieldPart {
						out := []ProbeFieldPart{}
						for _, p := range parts {
							if p.MetadataDigest == rows[index][8].Probe.MetadataDigest {
								out = append(out, p)
							}
						}
						return out
					}())
					if err != nil {
						t.Fatal(err)
					}
					original[7].Text = strconv.Itoa(2 - index)
					logical, ps, err := SplitProbeField(tables[1].Schema, original)
					if err != nil {
						t.Fatal(err)
					}
					rows[index] = logical
					parts = append(parts, ps...)
				}
			case "mixed_inline":
				original, err := JoinProbeField(tables[1].Schema, rows[3], parts[len(parts)-1:])
				if err != nil {
					t.Fatal(err)
				}
				rows[3] = original
			case "whole_group":
				tables[1].Rows = rows[:3]
			case "whole_preparation":
				tables[1].Rows = nil
			case "missing_operation":
				tables = tables[1:]
			case "changed_commitment":
				body, _ := hex.DecodeString(tables[0].Rows[0][4].Text[2:])
				body = bytes.ReplaceAll(body, []byte("HeaderBytesSHA256"), []byte("UnknownHeaderBytes"))
				tables[0].Rows[0][4].Text = `\x` + hex.EncodeToString(body)
			case "missing_binary_part":
				parts = parts[1:]
			}
			if err := ValidateProbeGroups(tables, parts...); err == nil {
				t.Fatal("accepted", mode)
			}
		})
	}
}
