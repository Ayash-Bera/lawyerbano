package attachments

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

func storedArchive(t *testing.T, parts ...[]byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for i, data := range parts {
		f, err := w.CreateHeader(&zip.FileHeader{Name: fmt.Sprintf("notes%d.txt", i), Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestPassivePDFComponentPrecedesStructuralRejection(t *testing.T) {
	const marker = "NONPRODUCTION decoded component"
	p := testPDFInspector(t)
	body, err := p.pdf(context.Background(), markedPDFContent("BT /F1 12 Tf 30 100 Td <"+hex.EncodeToString([]byte(marker))+"> Tj ET\n", ""))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err = json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	objects := doc["qpdf"].([]any)[1].(map[string]any)
	objects["obj:1 0 R"].(map[string]any)["value"].(map[string]any)["/Unexpected"] = map[string]any{"/ID": "b:ff"}
	objects["trailer"].(map[string]any)["value"].(map[string]any)["/ID"] = []any{"b:ff"}
	body, err = json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	detected := errors.New("detected original test component")
	for range 64 {
		if err = passivePDF(body, func(data []byte) error {
			if bytes.Equal(data, []byte(marker)) {
				return detected
			}
			return nil
		}); !errors.Is(err, detected) {
			t.Fatal("structural rejection hid component", err)
		}
	}
	if err = passivePDF(body, func([]byte) error { return nil }); err == nil {
		t.Fatal("unsupported structure released after inspection")
	}
}

func TestResourceStructuralBoundaries(t *testing.T) {
	p := formatInspector{}
	prose := []byte("Nonproduction scanner fixture.\n")
	for _, count := range []int{128, 129} {
		parts := make([][]byte, count)
		for i := range parts {
			parts[i] = prose
		}
		_, err := p.inspect(context.Background(), storedArchive(t, parts...), true)
		if (err == nil) != (count == 128) {
			t.Fatal("archive member count bound", count, err)
		}
	}
	exact := bytes.Repeat(prose, (archiveMemberBytes/len(prose))+1)[:archiveMemberBytes]
	// End on a valid prose token while retaining the exact byte boundary.
	for i := len(exact) - 30; i < len(exact); i++ {
		exact[i] = ' '
	}
	for _, tc := range []struct {
		name    string
		parts   [][]byte
		allowed bool
	}{
		{"member maximum", [][]byte{exact}, true}, {"member maximum plus one", [][]byte{append(bytes.Clone(exact), ' ')}, false},
		{"decoded aggregate maximum", [][]byte{exact, exact}, true}, {"decoded aggregate plus member", [][]byte{exact, exact, prose}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := p.inspect(context.Background(), storedArchive(t, tc.parts...), true)
			if (err == nil) != tc.allowed {
				t.Fatal("actual expansion bound", err)
			}
		})
	}
}

func TestPassiveContentPartialAndEncodedValues(t *testing.T) {
	for _, data := range []string{"BT /F1 12 Tf (unfinished) Tj", "BT /F1 12 Tf <zz> Tj ET", "BT /F1 12 Tf (unfinished\\", "BI /W 1 ID x EI", "q q Q", "BT /F1 12 Tf (text) Unknown ET"} {
		if passiveContent([]byte(data), func([]byte) error { return nil }) {
			t.Fatal("partial or unsupported content accepted", data)
		}
	}
	calls := 0
	if passiveContent([]byte("BT /F1 12 Tf (text) Tj ET"), func([]byte) error { calls++; return ErrUnavailable }) || calls != 1 {
		t.Fatal("derived failure ignored", calls)
	}
}

func TestPassivePDFRejectsPartialParserOutput(t *testing.T) {
	inspector := testPDFInspector(t)
	body, err := inspector.pdf(context.Background(), markedPDF(""))
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(map[string]any){
		func(d map[string]any) { d["encrypt"].(map[string]any)["encrypted"] = true },
		func(d map[string]any) {
			d["qpdf"].([]any)[1].(map[string]any)["obj:5 0 R"].(map[string]any)["stream"].(map[string]any)["dict"] = map[string]any{"/Filter": "/UnknownDecode"}
		},
		func(d map[string]any) {
			delete(d["qpdf"].([]any)[1].(map[string]any)["obj:5 0 R"].(map[string]any)["stream"].(map[string]any), "data")
		},
		func(d map[string]any) {
			d["qpdf"].([]any)[1].(map[string]any)["obj:6 0 R"] = map[string]any{"value": "b:ff"}
		},
	} {
		var doc map[string]any
		if err = json.Unmarshal(body, &doc); err != nil {
			t.Fatal(err)
		}
		change(doc)
		encoded, _ := json.Marshal(doc)
		if err = passivePDF(encoded, func([]byte) error { return nil }); err == nil {
			t.Fatal("partial/unsupported parser output accepted")
		}
	}
	body = bytes.TrimSpace(body)
	if err = passivePDF(body[:len(body)-1], func([]byte) error { return nil }); err == nil {
		t.Fatal("truncated JSON accepted")
	}
}
