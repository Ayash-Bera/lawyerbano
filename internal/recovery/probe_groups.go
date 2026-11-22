package recovery

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
)

type probeGroupDescriptor struct {
	Kind           string   `json:"kind"`
	PreimageBytes  string   `json:"preimage_bytes"`
	PreimageSHA256 string   `json:"preimage_sha256"`
	DomainSHA256   string   `json:"domain_sha256"`
	ChunkSHA256    []string `json:"chunk_sha256"`
}
type probeGroupReceipt struct {
	OperationID string `json:"operation_id"`
	BodySHA256  string `json:"body_sha256"`
}
type probeGroupBinding struct {
	Environment      string `json:"environment"`
	RecordingID      string `json:"recording_id"`
	PartID           string `json:"part_id"`
	SourceKey        string `json:"source_key"`
	SourceSHA256     string `json:"source_sha256"`
	SourceGeneration string `json:"source_generation"`
	StreamGeneration string `json:"stream_generation"`
}
type probeGroupHeader struct {
	SchemaVersion      string               `json:"schema_version"`
	SourceResult       probeGroupReceipt    `json:"source_result"`
	AssetResult        probeGroupReceipt    `json:"asset_result"`
	Binding            probeGroupBinding    `json:"binding"`
	SourceBytes        string               `json:"source_bytes"`
	AssetSHA256        string               `json:"asset_sha256"`
	SourceDurationMS   string               `json:"source_duration_ms"`
	DeliveryDurationMS string               `json:"delivery_duration_ms"`
	ProbePolicy        string               `json:"probe_policy"`
	SelectionPolicy    string               `json:"selection_policy"`
	Selected           probeGroupDescriptor `json:"selected"`
	Presentation       probeGroupDescriptor `json:"presentation"`
}
type probeGroupCommitment struct {
	Version                                                                           int
	ParentTaskID, ParentEnvelopeSHA256, ParentSHA256, HeaderSHA256, HeaderBytesSHA256 string
	HeaderBytes                                                                       int
	SelectedSHA256, PresentationSHA256                                                string
}
type retainedProbeChunk struct {
	body         []byte
	count, total int
}

func recoveryRowFields(t TableImage, row []Cell) (map[string]Cell, error) {
	if len(row) != len(t.Schema.Columns) {
		return nil, ErrHeld
	}
	out := map[string]Cell{}
	for i, c := range t.Schema.Columns {
		if _, ok := out[c.Name]; ok {
			return nil, ErrHeld
		}
		out[c.Name] = row[i]
	}
	return out, nil
}
func probeCellBytes(c Cell, max int) ([]byte, error) {
	if c.Null || c.Probe != nil || len(c.Text) < 2 || c.Text[:2] != `\x` || len(c.Text) > 2*max+2 {
		return nil, ErrHeld
	}
	b, err := hex.DecodeString(c.Text[2:])
	if err != nil || len(b) == 0 || len(b) > max || hex.EncodeToString(b) != c.Text[2:] {
		return nil, ErrHeld
	}
	return b, nil
}
func probeDomainHash(domain string, b []byte) string {
	return DigestBytes(append([]byte(domain+"\x00"), b...))
}

func validateProbePreparationGroups(tables []TableImage, parts []ProbeFieldPart) error {
	if len(tables) > MaxTables || len(parts) > 2*MaxRows {
		return ErrHeld
	}
	pieces := map[string][]ProbeFieldPart{}
	totalBytes := 0
	for _, p := range parts {
		totalBytes += len(p.Data)
		if totalBytes > MaxSnapshotBytes || len(p.Data) > MaxProbePartBytes {
			return ErrHeld
		}
		pieces[p.MetadataDigest] = append(pieces[p.MetadataDigest], p)
	}
	expected := map[string]probeGroupCommitment{}
	for _, t := range tables {
		if t.Schema.Name != "live_operations" {
			continue
		}
		if t.Validate() != nil {
			return ErrHeld
		}
		for _, row := range t.Rows {
			f, err := recoveryRowFields(t, row)
			if err != nil {
				return err
			}
			if f["kind"].Text != "media_probe_preparation" {
				continue
			}
			intent, err := probeCellBytes(f["intent_body"], MaxRowBytes)
			if err != nil {
				return err
			}
			result, err := probeCellBytes(f["result_body"], MaxRowBytes)
			if err != nil {
				return err
			}
			var in struct {
				OperationID  string          `json:"operation_id"`
				Kind         string          `json:"kind"`
				ResourceKind string          `json:"resource_kind"`
				ResourceID   string          `json:"resource_id"`
				Request      json.RawMessage `json:"request"`
			}
			var out struct {
				Error string          `json:"error"`
				Data  json.RawMessage `json:"data"`
			}
			if json.Unmarshal(intent, &in) != nil || json.Unmarshal(result, &out) != nil || f["state"].Text != "confirmed" || in.OperationID != f["id"].Text || in.Kind != "media_probe_preparation" || in.ResourceKind != "media_task" || in.ResourceID != f["resource_id"].Text {
				return ErrHeld
			}
			if out.Error != "" {
				continue
			}
			var c probeGroupCommitment
			if !bytes.Equal(in.Request, out.Data) || DecodeCanonical(in.Request, &c, MaxRowBytes) != nil || c.Version != 1 || c.ParentTaskID != in.ResourceID || !validID(c.ParentTaskID) || !validID(in.OperationID) || c.HeaderBytes < 1 || c.HeaderBytes > 64<<10 || !validDigest(c.ParentEnvelopeSHA256) || !validDigest(c.ParentSHA256) || !validDigest(c.HeaderSHA256) || !validDigest(c.HeaderBytesSHA256) || !validDigest(c.SelectedSHA256) || !validDigest(c.PresentationSHA256) {
				return ErrHeld
			}
			key := c.ParentTaskID + "/" + in.OperationID
			if _, ok := expected[key]; ok {
				return ErrHeld
			}
			expected[key] = c
		}
	}
	headers := map[string]probeGroupHeader{}
	groups := map[string]map[int]retainedProbeChunk{}
	for _, t := range tables {
		if t.Schema.Name != "media_source_progress" {
			continue
		}
		if t.Validate() != nil {
			return ErrHeld
		}
		for _, row := range t.Rows {
			f, err := recoveryRowFields(t, row)
			if err != nil {
				return err
			}
			kind := f["kind"].Text
			if kind != "probe_header" && kind != "probe_descriptor" && kind != "probe_evidence" {
				continue
			}
			key := f["task_id"].Text + "/" + f["candidate_operation_id"].Text
			var body []byte
			if kind == "probe_header" {
				body, err = probeCellBytes(f["body"], 64<<10)
			} else {
				if f["body"].Probe == nil {
					return ErrHeld
				}
				original, e := JoinProbeField(t.Schema, row, pieces[f["body"].Probe.MetadataDigest])
				if e != nil {
					return e
				}
				restored, e := recoveryRowFields(t, original)
				if e != nil {
					return e
				}
				body, err = probeCellBytes(restored["body"], MaxProbeFieldBytes)
			}
			if err != nil || f["body_sha256"].Text != `\x`+DigestBytes(body) {
				return ErrHeld
			}
			count, e1 := strconv.Atoi(f["chunk_count"].Text)
			total, e2 := strconv.Atoi(f["total_bytes"].Text)
			index, e3 := strconv.Atoi(f["part_number"].Text)
			if e1 != nil || e2 != nil || e3 != nil {
				return ErrHeld
			}
			if kind == "probe_evidence" {
				if count != 1 || index != 0 || total != len(body) {
					return ErrHeld
				}
				continue
			}
			c, ok := expected[key]
			if !ok {
				return ErrHeld
			}
			if kind == "probe_header" {
				var h probeGroupHeader
				if _, duplicate := headers[key]; duplicate || count != 1 || index != 0 || total != len(body) || f["chunk_kind"].Text != "header" || len(body) != c.HeaderBytes || DigestBytes(body) != c.HeaderBytesSHA256 || probeDomainHash("probe-preparation-v1", body) != c.HeaderSHA256 || DecodeCanonical(body, &h, 64<<10) != nil || h.SchemaVersion != "1" || h.Selected.DomainSHA256 != c.SelectedSHA256 || h.Presentation.DomainSHA256 != c.PresentationSHA256 {
					return ErrHeld
				}
				headers[key] = h
				continue
			}
			groupKey := key + "/" + f["chunk_kind"].Text
			if groups[groupKey] == nil {
				groups[groupKey] = map[int]retainedProbeChunk{}
			}
			if _, duplicate := groups[groupKey][index]; duplicate {
				return ErrHeld
			}
			groups[groupKey][index] = retainedProbeChunk{body, count, total}
		}
	}
	if len(headers) != len(expected) || len(groups) != 2*len(expected) {
		return ErrHeld
	}
	for key := range expected {
		h, ok := headers[key]
		if !ok {
			return ErrHeld
		}
		for i, d := range []probeGroupDescriptor{h.Selected, h.Presentation} {
			kind, domain := "selected_delivery", "selected-delivery-v1"
			if i == 1 {
				kind, domain = "local_presentation", "local-presentation-v1"
			}
			size, err := strconv.Atoi(d.PreimageBytes)
			if err != nil || strconv.Itoa(size) != d.PreimageBytes || size < 1 || size > 8*MaxProbeFieldBytes || d.Kind != kind || !validDigest(d.PreimageSHA256) || !validDigest(d.DomainSHA256) || len(d.ChunkSHA256) != (size+MaxProbeFieldBytes-1)/MaxProbeFieldBytes {
				return ErrHeld
			}
			chunks := groups[key+"/"+kind]
			if len(chunks) != len(d.ChunkSHA256) {
				return ErrHeld
			}
			plainHash, domainHash := sha256.New(), sha256.New()
			domainHash.Write([]byte(domain + "\x00"))
			for index, want := range d.ChunkSHA256 {
				part, ok := chunks[index]
				wantBytes := MaxProbeFieldBytes
				if index == len(d.ChunkSHA256)-1 {
					wantBytes = size - index*MaxProbeFieldBytes
				}
				if !ok || part.count != len(d.ChunkSHA256) || part.total != size || len(part.body) != wantBytes || DigestBytes(part.body) != want {
					return ErrHeld
				}
				plainHash.Write(part.body)
				domainHash.Write(part.body)
			}
			if hex.EncodeToString(plainHash.Sum(nil)) != d.PreimageSHA256 || hex.EncodeToString(domainHash.Sum(nil)) != d.DomainSHA256 {
				return ErrHeld
			}
		}
	}
	return nil
}
