package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPrivateInputBoundary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "private.json")
	if err := os.WriteFile(path, []byte(`{"version":1,"drafts":[{"bank":{"id":"2f94024b-d00e-4ff4-805c-7b70f547d55b","subject_id":"376cdaec-afc5-458d-be4a-a342fdc4b71c","version":1,"questions":[{"id":"q1","prompt":"Which shape has three sides?","options":[{"id":"a","text":"Triangle"},{"id":"b","text":"Square"}],"correct_option_id":"a"}]}}],"publications":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if code := run([]string{"-file", path}, &output, &output); code != 0 || !strings.Contains(output.String(), "1 drafts") || strings.Contains(output.String(), "Triangle") {
		t.Fatal(code, output.String())
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if code := run([]string{"-file", path}, &output, &output); code == 0 || strings.Contains(output.String(), "Triangle") {
		t.Fatal("public permissions accepted", code)
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link.json")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"-file", link}, &output, &output); code == 0 {
		t.Fatal("symlink accepted")
	}
}
