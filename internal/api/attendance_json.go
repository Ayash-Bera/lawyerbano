package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
)

func decodeAttendanceBody(w http.ResponseWriter, r *http.Request, out any) bool {
	var raw bytes.Buffer
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.TeeReader(r.Body, &raw), r.Body}
	if !decodeLiveBody(w, r, out) {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(raw.Bytes()))
	d.UseNumber()
	if !attendanceJSONValue(d, reflect.TypeOf(out).Elem()) {
		attendanceError(w, r, attendance.ErrValidation)
		return false
	}
	if c, ok := out.(*attendance.Correction); ok {
		var object map[string]json.RawMessage
		var change map[string]json.RawMessage
		if json.Unmarshal(raw.Bytes(), &object) != nil || json.Unmarshal(object["change"], &change) != nil {
			attendanceError(w, r, attendance.ErrValidation)
			return false
		}
		count := 2
		field := "rows"
		if c.Change.Kind == "teaching" {
			field = "teaching"
		} else if c.Change.Kind == "confirm_source" {
			count = 1
		}
		if len(change) != count || (count == 2 && change[field] == nil) {
			attendanceError(w, r, attendance.ErrValidation)
			return false
		}
	}
	return true
}

func attendanceJSONValue(d *json.Decoder, t reflect.Type) bool {
	token, err := d.Token()
	if err != nil || token == nil {
		return false
	}
	switch t.Kind() {
	case reflect.Struct:
		if token != json.Delim('{') {
			return false
		}
		fields := map[string]reflect.Type{}
		liveJSONFields(t, fields)
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if !f.Anonymous && f.PkgPath == "" && f.Tag.Get("json") == "" {
				fields[f.Name] = f.Type
			}
		}
		seen := map[string]bool{}
		for d.More() {
			key, err := d.Token()
			name, ok := key.(string)
			field, known := fields[name]
			if err != nil || !ok || !known || seen[name] || !attendanceJSONValue(d, field) {
				return false
			}
			seen[name] = true
		}
		for name := range fields {
			optional := t == reflect.TypeFor[attendance.CorrectionChange]() && name != "kind"
			if !seen[name] && !optional {
				return false
			}
		}
		end, err := d.Token()
		return err == nil && end == json.Delim('}')
	case reflect.Slice:
		if token != json.Delim('[') {
			return false
		}
		for d.More() {
			if !attendanceJSONValue(d, t.Elem()) {
				return false
			}
		}
		end, err := d.Token()
		return err == nil && end == json.Delim(']')
	case reflect.String:
		_, ok := token.(string)
		return ok
	default:
		_, ok := token.(json.Number)
		return ok && !strings.ContainsAny(string(token.(json.Number)), ".eE")
	}
}
