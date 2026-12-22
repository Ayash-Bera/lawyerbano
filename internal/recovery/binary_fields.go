package recovery

import (
	"bytes"
	"encoding/hex"
	"slices"
	"sort"
)

const MaxBinaryFieldBytes = 16 << 20
const MaxBinaryPartBytes = 64 << 10

type BinaryFieldRef struct {
	Version        int            `json:"version"`
	MetadataDigest string         `json:"metadata_digest"`
	Column         string         `json:"column"`
	Bytes          int            `json:"bytes"`
	Digest         string         `json:"digest"`
	Parts          []ProbePartRef `json:"parts"`
}

type BinaryFieldPart struct {
	Version        int    `json:"version"`
	MetadataDigest string `json:"metadata_digest"`
	Column         string `json:"column"`
	Index          int    `json:"index"`
	Data           []byte `json:"data"`
}

func binaryLimit(s TableSchema, column Column) int {
	if s.Version != 2 || column.Type != BytesColumn {
		return 0
	}
	if slices.Contains(s.PrimaryKey, column.Name) {
		return 0
	}
	switch s.Name + "." + column.Name {
	case "certificate_issues.snapshot", "document_allocations.snapshot":
		return 256 << 10
	case "attendance_page_candidates.raw_ciphertext", "live_webhook_receipts.raw_ciphertext":
		return (1 << 20) + 28
	case "media_work_requests.body", "media_work_requests.claim_body", "media_work_requests.result_body", "media_work_claims.body", "media_work_results.body", "media_source_progress.body", "media_ingest_steps.body", "media_ingest_selections.body":
		return 4 << 20
	case "attendance_command_candidates.body", "attendance_manifests.body":
		return MaxBinaryFieldBytes
	}
	return 128 << 10
}

func binaryMetadata(s TableSchema, row []Cell) (string, error) {
	if len(row) != len(s.Columns) {
		return "", ErrHeld
	}
	copyRow := append([]Cell(nil), row...)
	for i, c := range s.Columns {
		if binaryLimit(s, c) > 0 && !row[i].Null {
			copyRow[i] = Cell{}
		}
	}
	b, err := Canonical(struct {
		Schema TableSchema `json:"schema"`
		Row    []Cell      `json:"row"`
	}{s, copyRow}, MaxRowBytes)
	if err != nil {
		return "", err
	}
	return DigestBytes(b), nil
}

func validateBinaryReference(s TableSchema, row []Cell, index int) error {
	if index < 0 || index >= len(row) || len(row) != len(s.Columns) {
		return ErrHeld
	}
	c, column := row[index], s.Columns[index]
	r := c.Binary
	if r == nil || r.Version != 2 || c.Probe != nil || c.Null || c.Text != "" || r.Column != column.Name || r.Bytes < 0 || r.Bytes > binaryLimit(s, column) || binaryLimit(s, column) == 0 || !validDigest(r.Digest) || len(r.Parts) != (r.Bytes+MaxBinaryPartBytes-1)/MaxBinaryPartBytes {
		return ErrHeld
	}
	meta, err := binaryMetadata(s, row)
	if err != nil || r.MetadataDigest != meta {
		return ErrHeld
	}
	total := 0
	for i, p := range r.Parts {
		if p.Index != i || p.Bytes < 1 || p.Bytes > MaxBinaryPartBytes || !validDigest(p.Digest) || (i < len(r.Parts)-1 && p.Bytes != MaxBinaryPartBytes) {
			return ErrHeld
		}
		total += p.Bytes
	}
	if total != r.Bytes {
		return ErrHeld
	}
	return nil
}

// SplitBinaryFields keeps row envelopes bounded without expanding document limits.
func SplitBinaryFields(s TableSchema, row []Cell) ([]Cell, []BinaryFieldPart, error) {
	if s.Version != 2 || len(row) != len(s.Columns) {
		return nil, nil, ErrHeld
	}
	meta, err := binaryMetadata(s, row)
	if err != nil {
		return nil, nil, err
	}
	out := append([]Cell(nil), row...)
	parts := []BinaryFieldPart{}
	for i, c := range s.Columns {
		if row[i].Binary != nil || row[i].Probe != nil {
			return nil, nil, ErrHeld
		}
		limit := binaryLimit(s, c)
		if limit == 0 || row[i].Null {
			continue
		}
		raw := row[i].Text
		if len(raw) < 2 || len(raw) > 2+2*limit || raw[:2] != `\x` {
			return nil, nil, ErrHeld
		}
		data, err := hex.DecodeString(raw[2:])
		if err != nil || hex.EncodeToString(data) != raw[2:] {
			return nil, nil, ErrHeld
		}
		ref := &BinaryFieldRef{Version: 2, MetadataDigest: meta, Column: c.Name, Bytes: len(data), Digest: DigestBytes(data), Parts: []ProbePartRef{}}
		for offset := 0; offset < len(data); offset += MaxBinaryPartBytes {
			chunk := bytes.Clone(data[offset:min(offset+MaxBinaryPartBytes, len(data))])
			index := len(ref.Parts)
			parts = append(parts, BinaryFieldPart{2, meta, c.Name, index, chunk})
			ref.Parts = append(ref.Parts, ProbePartRef{index, len(chunk), DigestBytes(chunk)})
		}
		out[i] = Cell{Binary: ref}
	}
	for i, c := range out {
		if c.Binary != nil && validateBinaryReference(s, out, i) != nil {
			return nil, nil, ErrHeld
		}
	}
	if _, err = Canonical(out, MaxRowBytes); err != nil {
		return nil, nil, err
	}
	return out, parts, nil
}

func JoinBinaryFields(s TableSchema, row []Cell, parts []BinaryFieldPart) ([]Cell, error) {
	out := append([]Cell(nil), row...)
	used := map[string]bool{}
	for i, c := range row {
		if c.Binary == nil {
			continue
		}
		if validateBinaryReference(s, row, i) != nil {
			return nil, ErrHeld
		}
		r := c.Binary
		selected := []BinaryFieldPart{}
		for _, p := range parts {
			if p.MetadataDigest == r.MetadataDigest && p.Column == r.Column {
				selected = append(selected, p)
			}
		}
		sort.Slice(selected, func(i, j int) bool { return selected[i].Index < selected[j].Index })
		if len(selected) != len(r.Parts) {
			return nil, ErrHeld
		}
		data := make([]byte, 0, r.Bytes)
		for j, p := range selected {
			ref := r.Parts[j]
			if p.Version != 2 || p.Index != j || len(p.Data) != ref.Bytes || DigestBytes(p.Data) != ref.Digest {
				return nil, ErrHeld
			}
			data = append(data, p.Data...)
		}
		if len(data) != r.Bytes || DigestBytes(data) != r.Digest {
			return nil, ErrHeld
		}
		used[r.MetadataDigest+"/"+r.Column] = true
		out[i] = Cell{Text: `\x` + hex.EncodeToString(data)}
	}
	for _, p := range parts {
		if !used[p.MetadataDigest+"/"+p.Column] {
			return nil, ErrHeld
		}
	}
	return out, nil
}
