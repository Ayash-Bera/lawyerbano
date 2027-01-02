package attachments

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
)

const ResourceParserVersion = "passive-resources-v1"

const (
	resourceMaxBytes   = 64 << 20
	archiveMemberBytes = 16 << 20
	archiveMembers     = 128
	archiveRatio       = 100
	pdfObjectLimit     = 10000
)

type formatInspector struct {
	pdf    func(context.Context, []byte) ([]byte, error)
	scan   func(context.Context, []byte) error
	budget *inspectionBudget
}

type inspectionBudget struct{ bytes, parts int }

func (p formatInspector) content(ctx context.Context, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(data) == 0 {
		return nil
	}
	p.budget.bytes += len(data)
	p.budget.parts++
	if p.budget.bytes > resourceMaxBytes || p.budget.parts > 1024 {
		return ErrValidation
	}
	if p.scan != nil {
		return p.scan(ctx, data)
	}
	return nil
}

func (p formatInspector) inspect(ctx context.Context, data []byte, archive bool) (string, error) {
	if p.budget == nil {
		p.budget = &inspectionBudget{}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if len(data) == 0 || len(data) > resourceMaxBytes {
		return "", ErrValidation
	}
	if bytes.HasPrefix(data, []byte("%PDF-")) {
		if p.pdf == nil || !bytes.HasSuffix(bytes.TrimSpace(data), []byte("%%EOF")) {
			return "", ErrValidation
		}
		// Include original comments that the object parser does not retain.
		for pos, b := range data {
			if b != '%' {
				continue
			}
			end := bytes.IndexAny(data[pos+1:], "\r\n")
			if end < 0 {
				end = len(data) - pos - 1
			}
			if err := p.content(ctx, data[pos+1:pos+1+end]); err != nil {
				return "", err
			}
		}
		encoded, err := p.pdf(ctx, data)
		if err != nil {
			return "", err
		}
		if err := passivePDF(encoded, func(data []byte) error { return p.content(ctx, data) }); err != nil {
			return "", err
		}
		return "application/pdf", nil
	}
	if bytes.HasPrefix(data, []byte("PK\x03\x04")) {
		if !archive {
			return "", ErrValidation
		}
		if err := p.zip(ctx, data); err != nil {
			return "", err
		}
		return "application/zip", nil
	}
	prose := textInspector{supported: true}
	prose.consume(data)
	if !prose.complete() {
		return "", ErrValidation
	}
	if err := p.content(ctx, data); err != nil {
		return "", err
	}
	return "text/plain", nil
}

var archiveName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 _./-]*$`)
var deviceName = regexp.MustCompile(`^(con|prn|aux|nul|com[0-9]|lpt[0-9])(?:\.|$)`)

func safeArchivePath(name string) bool {
	if len(name) > 200 || !archiveName.MatchString(name) || path.Clean(name) != strings.TrimSuffix(name, "/") {
		return false
	}
	for _, component := range strings.Split(strings.TrimSuffix(name, "/"), "/") {
		if component == "" || component == "." || component == ".." || strings.Trim(component, " .") != component || deviceName.MatchString(strings.ToLower(component)) {
			return false
		}
	}
	return true
}

// Only a contiguous single-disk ZIP with matching local and central records is supported.
func (p formatInspector) zip(ctx context.Context, data []byte) error {
	if len(data) < 22 {
		return ErrValidation
	}
	end := data[len(data)-22:]
	u16 := binary.LittleEndian.Uint16
	u32 := binary.LittleEndian.Uint32
	if u32(end) != 0x06054b50 || u16(end[4:]) != 0 || u16(end[6:]) != 0 || u16(end[20:]) != 0 {
		return ErrValidation
	}
	count, centralSize, centralOffset := int(u16(end[10:])), int(u32(end[12:])), int(u32(end[16:]))
	if count < 1 || count > archiveMembers || int(u16(end[8:])) != count || centralOffset+centralSize != len(data)-22 || centralOffset < 0 {
		return ErrValidation
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(zr.File) != count {
		return ErrValidation
	}
	local, central, expanded := 0, centralOffset, int64(0)
	paths := map[string]bool{}
	for _, member := range zr.File {
		if err := ctx.Err(); err != nil {
			return err
		}
		if central+46 > len(data)-22 || u32(data[central:]) != 0x02014b50 {
			return ErrValidation
		}
		c := data[central : central+46]
		nameLen, extraLen, commentLen := int(u16(c[28:])), int(u16(c[30:])), int(u16(c[32:]))
		if extraLen != 0 || commentLen != 0 || u16(c[34:]) != 0 || int(u32(c[42:])) != local || central+46+nameLen > len(data)-22 {
			return ErrValidation
		}
		name := string(data[central+46 : central+46+nameLen])
		if !safeArchivePath(name) || name != member.Name || member.Flags & ^uint16(0x0808) != 0 || (member.Method != zip.Store && member.Method != zip.Deflate) {
			return ErrValidation
		}
		key := strings.ToLower(strings.TrimSuffix(name, "/"))
		if _, found := paths[key]; found {
			return ErrValidation
		}
		directory := member.FileInfo().IsDir()
		if directory != strings.HasSuffix(name, "/") || (!directory && !member.Mode().IsRegular()) {
			return ErrValidation
		}
		for parent := path.Dir(key); parent != "."; parent = path.Dir(parent) {
			if isDir, found := paths[parent]; found && !isDir {
				return ErrValidation
			}
		}
		if !directory {
			for prior := range paths {
				if strings.HasPrefix(prior, key+"/") {
					return ErrValidation
				}
			}
		}
		paths[key] = directory
		if local+30 > centralOffset || u32(data[local:]) != 0x04034b50 {
			return ErrValidation
		}
		l := data[local : local+30]
		if u16(l[6:]) != member.Flags || u16(l[8:]) != member.Method || int(u16(l[26:])) != nameLen || u16(l[28:]) != 0 || local+30+nameLen > centralOffset || string(data[local+30:local+30+nameLen]) != name {
			return ErrValidation
		}
		if member.CompressedSize64 > resourceMaxBytes || member.UncompressedSize64 > archiveMemberBytes || member.UncompressedSize64 > uint64(archiveRatio)*max(member.CompressedSize64, 1) {
			return ErrValidation
		}
		if member.Flags&8 == 0 {
			if u32(l[14:]) != member.CRC32 || uint64(u32(l[18:])) != member.CompressedSize64 || uint64(u32(l[22:])) != member.UncompressedSize64 {
				return ErrValidation
			}
		} else if u32(l[14:]) != 0 || u32(l[18:]) != 0 || u32(l[22:]) != 0 {
			return ErrValidation
		}
		local += 30 + nameLen + int(member.CompressedSize64)
		if local > centralOffset {
			return ErrValidation
		}
		if member.Flags&8 != 0 {
			if local+16 > centralOffset || u32(data[local:]) != 0x08074b50 || u32(data[local+4:]) != member.CRC32 || uint64(u32(data[local+8:])) != member.CompressedSize64 || uint64(u32(data[local+12:])) != member.UncompressedSize64 {
				return ErrValidation
			}
			local += 16
		}
		body, err := member.Open()
		if err != nil {
			return ErrValidation
		}
		content, readErr := io.ReadAll(io.LimitReader(contextReader{ctx, body}, archiveMemberBytes+1))
		closeErr := body.Close()
		if readErr != nil || closeErr != nil || uint64(len(content)) != member.UncompressedSize64 || crc32.ChecksumIEEE(content) != member.CRC32 {
			return ErrValidation
		}
		if err := p.content(ctx, content); err != nil {
			return err
		}
		expanded += int64(len(content))
		if expanded > resourceMaxBytes {
			return ErrValidation
		}
		if directory {
			if len(content) != 0 {
				return ErrValidation
			}
		} else {
			ext := strings.ToLower(path.Ext(name))
			if ext != ".txt" && ext != ".pdf" {
				return ErrValidation
			}
			format, err := p.inspect(ctx, content, false)
			if err != nil || (ext == ".txt" && format != "text/plain") || (ext == ".pdf" && format != "application/pdf") {
				return ErrValidation
			}
		}
		central += 46 + nameLen
	}
	if local != centralOffset || central != len(data)-22 {
		return ErrValidation
	}
	return nil
}

var pdfRef = regexp.MustCompile(`^[1-9][0-9]* 0 R$`)
var pdfFontName = regexp.MustCompile(`^/[A-Za-z][A-Za-z0-9]{0,31}$`)
var passivePDFKeys = strings.Fields(`/Type /Pages /Kids /Count /Parent /MediaBox /CropBox /Rotate /Resources /Font /ProcSet /Contents /Subtype /BaseFont /Encoding /Name /Root /Size /Info /ID /Title /Author /Subject /Keywords /Creator /Producer /CreationDate /ModDate /Trapped`)

func passivePDF(encoded []byte, inspect func([]byte) error) error {
	var doc struct {
		QPDF    []json.RawMessage `json:"qpdf"`
		Encrypt struct {
			Encrypted bool `json:"encrypted"`
		} `json:"encrypt"`
	}
	if len(encoded) > 32<<20 || json.Unmarshal(encoded, &doc) != nil || len(doc.QPDF) != 2 || doc.Encrypt.Encrypted {
		return ErrValidation
	}
	var header struct {
		Version int    `json:"jsonversion"`
		PDF     string `json:"pdfversion"`
	}
	if json.Unmarshal(doc.QPDF[0], &header) != nil || header.Version != 2 || (header.PDF != "1.4" && header.PDF != "1.5" && header.PDF != "1.6" && header.PDF != "1.7" && header.PDF != "2.0") {
		return ErrValidation
	}
	var objects map[string]map[string]json.RawMessage
	if json.Unmarshal(doc.QPDF[1], &objects) != nil || len(objects) < 3 || len(objects) > pdfObjectLimit {
		return ErrValidation
	}
	allowed := map[string]bool{}
	for _, key := range passivePDFKeys {
		allowed[key] = true
	}
	contentRefs, streams := map[string]bool{}, map[string]bool{}
	pages := 0
	var inspectionErr error
	component := func(data []byte) error {
		inspectionErr = inspect(data)
		return inspectionErr
	}
	var visit func(any, string, int) error
	visit = func(value any, key string, depth int) error {
		if depth > 32 {
			return ErrValidation
		}
		switch v := value.(type) {
		case map[string]any:
			unsupported := false
			for _, k := range slices.Sorted(maps.Keys(v)) {
				x := v[k]
				if key == "/Font" {
					ref, ok := x.(string)
					if !pdfFontName.MatchString(k) || !ok || !pdfRef.MatchString(ref) {
						unsupported = true
					}
				} else if !allowed[k] {
					unsupported = true
				}
				if k == "/Type" {
					if x != "/Catalog" && x != "/Pages" && x != "/Page" && x != "/Font" {
						unsupported = true
					}
					if x == "/Page" {
						pages++
					}
				}
				if k == "/Subtype" && x != "/Type1" {
					unsupported = true
				}
				if k == "/BaseFont" && x != "/Helvetica" && x != "/Helvetica-Bold" && x != "/Times-Roman" && x != "/Courier" {
					unsupported = true
				}
				if k == "/Encoding" && x != "/WinAnsiEncoding" && x != "/MacRomanEncoding" && x != "/StandardEncoding" {
					unsupported = true
				}
				if err := visit(x, k, depth+1); err != nil {
					if inspectionErr != nil {
						return inspectionErr
					}
					unsupported = true
				}
			}
			if unsupported {
				return ErrValidation
			}
		case []any:
			if len(v) > pdfObjectLimit {
				return ErrValidation
			}
			unsupported := false
			for _, x := range v {
				if err := visit(x, key, depth+1); err != nil {
					if inspectionErr != nil {
						return inspectionErr
					}
					unsupported = true
				}
			}
			if unsupported {
				return ErrValidation
			}
		case string:
			if strings.HasPrefix(v, "u:") {
				if err := component([]byte(v[2:])); err != nil {
					return err
				}
				for _, b := range []byte(v[2:]) {
					if b != '\r' && b != '\n' && b != '\t' && (b < 32 || b > 126) {
						return ErrValidation
					}
				}
			}
			if strings.HasPrefix(v, "b:") {
				data, err := hex.DecodeString(v[2:])
				if err != nil {
					return ErrValidation
				}
				if err = component(data); err != nil {
					return err
				}
				return ErrValidation
			}
			if pdfRef.MatchString(v) {
				if _, ok := objects["obj:"+v]; !ok {
					return ErrValidation
				}
				if key == "/Contents" {
					contentRefs["obj:"+v] = true
				}
			}
		case float64, bool, nil:
		default:
			return ErrValidation
		}
		return nil
	}
	// Structural rejection must not hide a detected component in another object.
	unsupported := false
	for _, id := range slices.Sorted(maps.Keys(objects)) {
		obj := objects[id]
		if id != "trailer" && !strings.HasPrefix(id, "obj:") {
			unsupported = true
		}
		if len(obj) != 1 {
			unsupported = true
			continue
		}
		if raw, ok := obj["value"]; ok {
			var value any
			if json.Unmarshal(raw, &value) != nil {
				unsupported = true
				continue
			}
			if err := visit(value, "", 0); err != nil {
				if inspectionErr != nil {
					return inspectionErr
				}
				unsupported = true
			}
		} else if raw, ok := obj["stream"]; ok {
			var stream struct {
				Dict map[string]any `json:"dict"`
				Data []byte         `json:"data"`
			}
			if json.Unmarshal(raw, &stream) != nil || stream.Data == nil || len(stream.Data) > archiveMemberBytes || len(stream.Dict) != 0 {
				unsupported = true
				continue
			}
			if err := component(stream.Data); err != nil {
				return err
			}
			if !passiveContent(stream.Data, component) {
				if inspectionErr != nil {
					return inspectionErr
				}
				unsupported = true
			}
			streams[id] = true
		} else {
			unsupported = true
		}
	}
	if unsupported || pages < 1 || pages > 1000 || len(streams) == 0 || len(contentRefs) != len(streams) {
		return ErrValidation
	}
	for id := range streams {
		if !contentRefs[id] {
			return fmt.Errorf("unreferenced content stream: %w", ErrValidation)
		}
	}
	return nil
}

var pdfNumber = regexp.MustCompile(`^[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)$`)

func passiveContent(data []byte, inspect func([]byte) error) bool {
	for _, b := range data {
		if b != '\r' && b != '\n' && b != '\t' && (b < 32 || b > 126) {
			return false
		}
	}
	arity := map[string]int{"BT": 0, "ET": 0, "Tf": 2, "Td": 2, "TD": 2, "Tm": 6, "Tj": 1, "TJ": 1, "TL": 1, "Tc": 1, "Tw": 1, "Tz": 1, "Ts": 1, "Tr": 1, "T*": 0, "'": 1, "\"": 3, "q": 0, "Q": 0, "cm": 6, "re": 4, "m": 2, "l": 2, "c": 6, "v": 4, "y": 4, "h": 0, "S": 0, "s": 0, "f": 0, "f*": 0, "F": 0, "n": 0, "W": 0, "W*": 0, "B": 0, "B*": 0, "b": 0, "b*": 0, "RG": 3, "rg": 3, "G": 1, "g": 1, "K": 4, "k": 4, "w": 1, "J": 1, "j": 1, "M": 1, "d": 2}
	pos, operands, graphics := 0, 0, 0
	text := false
	inspectionFailed := false
	emit := func(data []byte) bool {
		if inspect(data) != nil {
			inspectionFailed = true
			return false
		}
		return true
	}
	space := func() {
		for pos < len(data) {
			if strings.ContainsRune(" \t\r\n", rune(data[pos])) {
				pos++
				continue
			}
			if data[pos] == '%' {
				start := pos + 1
				for pos < len(data) && data[pos] != '\n' && data[pos] != '\r' {
					pos++
				}
				if !emit(data[start:pos]) {
					return
				}
				continue
			}
			break
		}
	}
	var value func(int) bool
	value = func(depth int) bool {
		if depth > 16 || pos >= len(data) {
			return false
		}
		switch data[pos] {
		case '(':
			pos++
			nest := 1
			decoded := make([]byte, 0)
			for pos < len(data) {
				b := data[pos]
				pos++
				if b == '\\' {
					if pos == len(data) {
						return false
					}
					b = data[pos]
					pos++
					switch b {
					case '\n':
						continue
					case '\r':
						if pos < len(data) && data[pos] == '\n' {
							pos++
						}
						continue
					case 'n':
						b = '\n'
					case 'r':
						b = '\r'
					case 't':
						b = '\t'
					case 'b':
						b = '\b'
					case 'f':
						b = '\f'
					default:
						if b >= '0' && b <= '7' {
							value := int(b - '0')
							for n := 1; n < 3 && pos < len(data) && data[pos] >= '0' && data[pos] <= '7'; n++ {
								value = value*8 + int(data[pos]-'0')
								pos++
							}
							b = byte(value)
						}
					}
					decoded = append(decoded, b)
					continue
				}
				if b == '(' {
					nest++
					if nest > 16 {
						return false
					}
				}
				if b == ')' {
					nest--
					if nest == 0 {
						return emit(decoded)
					}
				}
				decoded = append(decoded, b)
			}
			return false
		case '<':
			pos++
			digits := 0
			encoded := make([]byte, 0)
			for pos < len(data) {
				b := data[pos]
				pos++
				if b == '>' {
					if digits%2 != 0 {
						return false
					}
					decoded, err := hex.DecodeString(string(encoded))
					return err == nil && emit(decoded)
				}
				if strings.ContainsRune(" \t\r\n", rune(b)) {
					continue
				}
				if !strings.ContainsRune("0123456789abcdefABCDEF", rune(b)) {
					return false
				}
				digits++
				encoded = append(encoded, b)
			}
			return false
		case '[':
			pos++
			count := 0
			for {
				space()
				if inspectionFailed {
					return false
				}
				if pos >= len(data) {
					return false
				}
				if data[pos] == ']' {
					pos++
					return true
				}
				count++
				if count > 10000 || !value(depth+1) {
					return false
				}
			}
		case '/':
			start := pos
			pos++
			for pos < len(data) && !strings.ContainsRune(" \t\r\n[]()<>/%", rune(data[pos])) {
				pos++
			}
			return pdfFontName.Match(data[start:pos])
		default:
			start := pos
			for pos < len(data) && !strings.ContainsRune(" \t\r\n[]()<>/%", rune(data[pos])) {
				pos++
			}
			return pos > start && pos-start <= 32 && pdfNumber.Match(data[start:pos])
		}
	}
	for {
		space()
		if inspectionFailed {
			return false
		}
		if pos == len(data) {
			return operands == 0 && graphics == 0 && !text
		}
		start := pos
		if value(0) {
			operands++
			if operands > 6 {
				return false
			}
			continue
		}
		pos = start
		for pos < len(data) && !strings.ContainsRune(" \t\r\n[]()<>/%", rune(data[pos])) {
			pos++
		}
		if pos == start || pos-start > 4 {
			return false
		}
		op := string(data[start:pos])
		n, ok := arity[op]
		if !ok || n != operands {
			return false
		}
		operands = 0
		switch op {
		case "BT":
			if text {
				return false
			}
			text = true
		case "ET":
			if !text {
				return false
			}
			text = false
		case "q":
			graphics++
			if graphics > 32 {
				return false
			}
		case "Q":
			graphics--
			if graphics < 0 {
				return false
			}
		}
		if strings.HasPrefix(op, "T") && op != "BT" && !text && op != "ET" {
			return false
		}
	}
}
