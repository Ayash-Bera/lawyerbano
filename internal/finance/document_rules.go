package finance

import (
	"bytes"
	"encoding/json"
	"io"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

const DocumentContentLimit = 64 * 1024
const DocumentPaiseLimit int64 = 9000000000000000

func documentText(v string, min, max int) bool {
	n := utf8.RuneCountInString(v)
	return utf8.ValidString(v) && !strings.ContainsRune(v, 0) && n >= min && n <= max
}

func documentPaise(v int64) bool { return v >= 0 && v <= DocumentPaiseLimit }

func documentAdd(a, b int64) (int64, bool) {
	if !documentPaise(a) || !documentPaise(b) || a > DocumentPaiseLimit-b {
		return 0, false
	}
	return a + b, true
}

func documentParty(v DocumentParty) bool {
	if !documentText(v.Name, 1, 200) || !documentText(v.TaxIdentifier, 0, 80) || v.AddressLines == nil || len(v.AddressLines) > 8 {
		return false
	}
	for _, line := range v.AddressLines {
		if !documentText(line, 0, 300) {
			return false
		}
	}
	return true
}

type documentTaxKey struct{ label, rate string }

func documentTaxes(lines []DocumentTaxLine, groups map[documentTaxKey]int64, unique bool) (int64, bool) {
	if lines == nil || len(lines) > 10 {
		return 0, false
	}
	var sum int64
	for _, tax := range lines {
		if !documentText(tax.Label, 1, 80) || !documentText(tax.RateDisplay, 0, 40) || !documentPaise(tax.AmountPaise) {
			return 0, false
		}
		key := documentTaxKey{tax.Label, tax.RateDisplay}
		if _, exists := groups[key]; exists && unique {
			return 0, false
		}
		var ok bool
		groups[key], ok = documentAdd(groups[key], tax.AmountPaise)
		if !ok {
			return 0, false
		}
		sum, ok = documentAdd(sum, tax.AmountPaise)
		if !ok {
			return 0, false
		}
	}
	return sum, true
}

func ValidateDocumentContent(v DocumentContent) error {
	if !documentParty(v.Seller) || !documentParty(v.Buyer) || len(v.Lines) < 1 || len(v.Lines) > 100 || v.Notes == nil || len(v.Notes) > 10 || v.Currency != "INR" || !documentPaise(v.SubtotalPaise) || !documentPaise(v.TotalPaise) {
		return ErrValidation
	}
	for _, note := range v.Notes {
		if !documentText(note, 0, 1000) {
			return ErrValidation
		}
	}
	groups := map[documentTaxKey]int64{}
	var subtotal, total int64
	for _, line := range v.Lines {
		if !documentText(line.Description, 1, 1000) || !documentText(line.QuantityDisplay, 1, 40) || !documentPaise(line.UnitPricePaise) || !documentPaise(line.NetPaise) || !documentPaise(line.TotalPaise) {
			return ErrValidation
		}
		tax, ok := documentTaxes(line.TaxLines, groups, false)
		if !ok {
			return ErrValidation
		}
		lineTotal, ok := documentAdd(line.NetPaise, tax)
		if !ok || lineTotal != line.TotalPaise {
			return ErrValidation
		}
		subtotal, ok = documentAdd(subtotal, line.NetPaise)
		if !ok {
			return ErrValidation
		}
		total, ok = documentAdd(total, line.TotalPaise)
		if !ok {
			return ErrValidation
		}
	}
	declared := map[documentTaxKey]int64{}
	tax, ok := documentTaxes(v.TaxLines, declared, true)
	if !ok || !reflect.DeepEqual(groups, declared) {
		return ErrValidation
	}
	grand, ok := documentAdd(subtotal, tax)
	if !ok || subtotal != v.SubtotalPaise || total != v.TotalPaise || grand != total {
		return ErrValidation
	}
	raw, err := json.Marshal(v)
	if err != nil || len(raw) > DocumentContentLimit {
		return ErrValidation
	}
	return nil
}

// The standard decoder repairs invalid surrogate escapes, which would alter approved names.
func documentEscapes(raw []byte) bool {
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		i++
		if i >= len(raw) {
			return false
		}
		if raw[i] != 'u' {
			continue
		}
		if i+4 >= len(raw) {
			return false
		}
		n, err := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
		if err != nil {
			return false
		}
		i += 4
		if n >= 0xdc00 && n <= 0xdfff {
			return false
		}
		if n >= 0xd800 && n <= 0xdbff {
			if i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
				return false
			}
			low, err := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
			if err != nil || low < 0xdc00 || low > 0xdfff {
				return false
			}
			i += 6
		}
	}
	return true
}

func documentJSONValue(d *json.Decoder, depth int) (any, error) {
	if depth > 12 {
		return nil, ErrValidation
	}
	t, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch t {
	case json.Delim('{'):
		v := map[string]any{}
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return nil, err
			}
			k, ok := key.(string)
			if !ok {
				return nil, ErrValidation
			}
			if _, exists := v[k]; exists {
				return nil, ErrValidation
			}
			v[k], err = documentJSONValue(d, depth+1)
			if err != nil {
				return nil, err
			}
		}
		end, err := d.Token()
		if err != nil || end != json.Delim('}') {
			return nil, ErrValidation
		}
		return v, nil
	case json.Delim('['):
		v := []any{}
		for d.More() {
			item, err := documentJSONValue(d, depth+1)
			if err != nil {
				return nil, err
			}
			v = append(v, item)
		}
		end, err := d.Token()
		if err != nil || end != json.Delim(']') {
			return nil, ErrValidation
		}
		return v, nil
	default:
		if _, ok := t.(json.Delim); ok {
			return nil, ErrValidation
		}
		return t, nil
	}
}

func documentJSONShape(v any, typ reflect.Type) bool {
	switch typ.Kind() {
	case reflect.Struct:
		m, ok := v.(map[string]any)
		if !ok || len(m) != typ.NumField() {
			return false
		}
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			item, exists := m[f.Tag.Get("json")]
			if !exists || !documentJSONShape(item, f.Type) {
				return false
			}
		}
		return true
	case reflect.Slice:
		a, ok := v.([]any)
		if !ok {
			return false
		}
		for _, item := range a {
			if !documentJSONShape(item, typ.Elem()) {
				return false
			}
		}
		return true
	case reflect.String:
		_, ok := v.(string)
		return ok
	case reflect.Int64:
		n, ok := v.(json.Number)
		if !ok {
			return false
		}
		_, err := n.Int64()
		return err == nil
	default:
		return false
	}
}

func DecodeDocumentContent(raw []byte) (DocumentContent, error) {
	var v DocumentContent
	if len(raw) > DocumentContentLimit || !utf8.Valid(raw) || !documentEscapes(raw) {
		return v, ErrValidation
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	value, err := documentJSONValue(d, 0)
	if err != nil || !documentJSONShape(value, reflect.TypeOf(v)) {
		return v, ErrValidation
	}
	if _, err = d.Token(); err != io.EOF {
		return v, ErrValidation
	}
	if err = json.Unmarshal(raw, &v); err != nil {
		return DocumentContent{}, ErrValidation
	}
	if err = ValidateDocumentContent(v); err != nil {
		return DocumentContent{}, err
	}
	return v, nil
}

var documentTimestamp = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}[Tt][0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]+)?([Zz]|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)
var documentHex = regexp.MustCompile(`^[0-9a-f]{64}$`)

func documentID(v string) bool {
	id, err := uuid.Parse(v)
	return err == nil && id != uuid.Nil && id.String() == v
}
func documentTime(v string) bool {
	if !documentTimestamp.MatchString(v) {
		return false
	}
	t, err := time.Parse(time.RFC3339Nano, strings.ToUpper(v))
	if err != nil || t.Year() < 1 {
		return false
	}
	local := t.In(time.FixedZone("Asia/Kolkata", 19800))
	return local.Year() >= 1 && local.Year() <= 9999
}

func ValidateDocumentSnapshot(v DocumentSnapshot) error {
	if v.SchemaVersion != 1 || !documentID(v.DocumentID) || !documentText(v.Number, 1, 80) || !documentText(v.FinancialPeriod, 1, 40) || !documentTime(v.IssuedAt) || v.TemplateID != "lawyerbano-finance-v1" || v.TemplateVersion != 1 || v.Locale != "en-IN" {
		return ErrValidation
	}
	switch v.Kind {
	case "invoice":
		if v.OriginalDocument != nil {
			return ErrValidation
		}
	case "credit_note":
		o := v.OriginalDocument
		if o == nil || !documentID(o.DocumentID) || o.DocumentID == v.DocumentID || !documentText(o.Number, 1, 80) || !documentTime(o.IssuedAt) {
			return ErrValidation
		}
	default:
		return ErrValidation
	}
	return ValidateDocumentContent(v.DocumentContent)
}

func ValidateDocumentResult(id string, v DocumentResult) error {
	if !documentID(id) {
		return ErrValidation
	}
	if v.Artifact == nil {
		switch v.ErrorCode {
		case "E_ARGUMENTS", "E_JSON", "E_SCHEMA", "E_INPUT_SIZE", "E_GLYPH", "E_ASSET", "E_ENVIRONMENT", "E_PAGE_LIMIT", "E_OUTPUT_SIZE", "E_RESOURCE", "E_RENDER", "E_TEXT_FIDELITY":
			return nil
		case "E_STORAGE", "E_ARTIFACT_CONFLICT", "E_CLEANUP_UNCONFIRMED":
			return nil
		default:
			return ErrValidation
		}
	}
	a := v.Artifact
	if v.ErrorCode != "" || a.ObjectKey != "finance/documents/"+id+".pdf" || !documentHex.MatchString(a.SHA256) || !strings.HasPrefix(a.ImageID, "sha256:") || !documentHex.MatchString(strings.TrimPrefix(a.ImageID, "sha256:")) || !documentHex.MatchString(a.ManifestSHA256) || a.Size < 1 || a.Size > 10*1024*1024 {
		return ErrValidation
	}
	return nil
}
