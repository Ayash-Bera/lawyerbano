package attachments

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func markedPDF(extraCatalog string, extraObjects ...string) []byte {
	content := "BT /F1 12 Tf 30 100 Td (Nonproduction scanner fixture.) Tj ET\n"
	return markedPDFContent(content, extraCatalog, extraObjects...)
}

func markedPDFContent(content, extraCatalog string, extraObjects ...string) []byte {
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R " + extraCatalog + " >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 300 200] /Resources << /Font << /F1 4 0 R >> >> /Contents 5 0 R >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(content), content),
	}
	objects = append(objects, extraObjects...)
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n")
	offsets := []int{0}
	for i, object := range objects {
		offsets = append(offsets, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, object)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(offsets))
	for _, offset := range offsets[1:] {
		fmt.Fprintf(&b, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets), xref)
	return b.Bytes()
}

type markedMember struct {
	name string
	data []byte
	mode fs.FileMode
}

func markedZIP(t *testing.T, members ...markedMember) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, m := range members {
		h := &zip.FileHeader{Name: m.name, Method: zip.Deflate}
		if m.mode != 0 {
			h.SetMode(m.mode)
		}
		f, err := w.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write(m.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func testPDFInspector(t *testing.T) formatInspector {
	t.Helper()
	tool, err := exec.LookPath("qpdf")
	if err != nil {
		t.Skip("local qpdf required for structural PDF regressions")
	}
	return formatInspector{pdf: func(ctx context.Context, data []byte) ([]byte, error) {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		file := filepath.Join(t.TempDir(), "marked.pdf")
		if err := os.WriteFile(file, data, 0600); err != nil {
			return nil, err
		}
		if err := exec.CommandContext(ctx, tool, "--check", file).Run(); err != nil {
			return nil, err
		}
		return exec.CommandContext(ctx, tool, "--json=2", "--json-stream-data=inline", "--decode-level=all", file).Output()
	}}
}

func TestPassiveResourceFormats(t *testing.T) {
	p := testPDFInspector(t)
	prose := []byte("Nonproduction scanner fixture.\n")
	pdf := markedPDF("")
	for _, tc := range []struct {
		name string
		data []byte
		want string
	}{
		{"prose", prose, "text/plain"},
		{"passive PDF", pdf, "application/pdf"},
		{"ZIP text and PDF", markedZIP(t, markedMember{"notes.txt", prose, 0}, markedMember{"document.pdf", pdf, 0}), "application/zip"},
		{"escaped active name", markedPDF("/Op#65nAction 6 0 R", "<< /S /JavaScript /JS (app.alert) >>"), ""},
		{"unreferenced active object", markedPDF("", "<< /S /JavaScript /JS (app.alert) >>"), ""},
		{"embedded file", markedPDF("/Names << /EmbeddedFiles 6 0 R >>", "<< /Names [] >>"), ""},
		{"forms", markedPDF("/AcroForm << /Fields [] >>"), ""},
		{"extra stream", markedPDF("", "<< /Length 5 >>\nstream\nhello\nendstream"), ""},
		{"trailing payload", append(append([]byte{}, pdf...), []byte("payload")...), ""},
		{"invalid PDF", []byte("%PDF-1.7\nbroken\n%%EOF"), ""},
		{"binary", []byte{0, 1, 2, 3}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := p.inspect(context.Background(), tc.data, true)
			if tc.want == "" {
				if err == nil {
					t.Fatalf("unsupported content accepted as %s", got)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("format=%q error=%v", got, err)
			}
		})
	}
}

func TestUnsafeArchivesHeld(t *testing.T) {
	p := formatInspector{}
	text := []byte("Nonproduction scanner fixture.\n")
	for _, name := range []string{"../notes.txt", "/notes.txt", "C:/notes.txt", "folder\\notes.txt", "folder/../notes.txt", "notes.txt ", "CON.txt", "folder//notes.txt"} {
		t.Run(name, func(t *testing.T) {
			if _, err := p.inspect(context.Background(), markedZIP(t, markedMember{name, text, 0}), true); err == nil {
				t.Fatal("unsafe path accepted")
			}
		})
	}
	for _, tc := range []struct {
		name    string
		members []markedMember
	}{
		{"duplicate", []markedMember{{"notes.txt", text, 0}, {"notes.txt", text, 0}}},
		{"case collision", []markedMember{{"notes.txt", text, 0}, {"NOTES.txt", text, 0}}},
		{"parent file", []markedMember{{"folder.txt", text, 0}, {"folder.txt/notes.txt", text, 0}}},
		{"reverse parent file", []markedMember{{"folder.txt/notes.txt", text, 0}, {"folder.txt", text, 0}}},
		{"symlink", []markedMember{{"notes.txt", text, fs.ModeSymlink | 0777}}},
		{"nested", []markedMember{{"nested.zip", markedZIP(t, markedMember{"notes.txt", text, 0}), 0}}},
		{"disguised nested", []markedMember{{"notes.txt", markedZIP(t, markedMember{"notes.txt", text, 0}), 0}}},
		{"unsupported", []markedMember{{"file.exe", text, 0}}},
		{"ratio", []markedMember{{"notes.txt", []byte(strings.Repeat("Nonproduction notes.\n", 10000)), 0}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := p.inspect(context.Background(), markedZIP(t, tc.members...), true); err == nil {
				t.Fatal("unsafe archive accepted")
			}
		})
	}
	valid := markedZIP(t, markedMember{"notes.txt", text, 0})
	for _, tc := range []struct {
		name   string
		change func([]byte) []byte
	}{
		{"prefix", func(b []byte) []byte { return append([]byte("prefix"), b...) }},
		{"trailer", func(b []byte) []byte { return append(b, 0) }},
		{"truncated", func(b []byte) []byte { return b[:len(b)-1] }},
		{"local name mismatch", func(b []byte) []byte { b[30] = 'x'; return b }},
		{"local size mismatch", func(b []byte) []byte { b[18] = 1; return b }},
		{"local flags mismatch", func(b []byte) []byte { b[6] ^= 1; return b }},
		{"corrupt data", func(b []byte) []byte { b[40] ^= 127; return b }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := p.inspect(context.Background(), tc.change(bytes.Clone(valid)), true); err == nil {
				t.Fatal("malformed archive accepted")
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.inspect(ctx, valid, true); err == nil {
		t.Fatal("cancelled inspection accepted")
	}
}
