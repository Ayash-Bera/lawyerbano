package scannerfixture

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type manifest struct {
	Clamd             string            `json:"clamd"`
	Sigtool           string            `json:"sigtool"`
	QPDF              string            `json:"qpdf"`
	Limiter           string            `json:"limiter"`
	RuntimeFiles      map[string]string `json:"runtime_files"`
	DatabaseDirectory string            `json:"database_directory"`
	Databases         map[string]string `json:"databases"`
	SpoolDirectory    string            `json:"spool_directory"`
}

func hashFile(path string) (string, error) {
	f, e := os.Open(path)
	if e != nil {
		return "", e
	}
	defer f.Close()
	h := sha256.New()
	if _, e = io.Copy(h, f); e != nil {
		return "", e
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}
func Manifest(t testing.TB) string {
	t.Helper()
	if os.Getenv("TEST_MANAGED_SCANNER") != "1" {
		t.Skip("explicit pinned disposable scanner runtime required")
	}
	if os.Geteuid() == 0 {
		t.Fatal("scanner acceptance requires non-root runtime")
	}
	c := manifest{RuntimeFiles: map[string]string{}, Databases: map[string]string{}, DatabaseDirectory: "/database", SpoolDirectory: t.TempDir()}
	if err := os.Chmod(c.SpoolDirectory, 0700); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]*string{"clamd": &c.Clamd, "sigtool": &c.Sigtool, "qpdf": &c.QPDF, "prlimit": &c.Limiter} {
		p, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		p, err = filepath.EvalSymlinks(p)
		if err != nil {
			t.Fatal(err)
		}
		*target = p
		h, err := hashFile(p)
		if err != nil {
			t.Fatal(err)
		}
		c.RuntimeFiles[p] = h
	}
	for _, root := range []string{"/lib", "/usr/lib"} {
		err := filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if e.IsDir() {
				return nil
			}
			if !strings.Contains(filepath.Base(p), ".so") {
				return nil
			}
			resolved, err := filepath.EvalSymlinks(p)
			if err != nil {
				return nil
			}
			info, err := os.Stat(resolved)
			if err != nil || !info.Mode().IsRegular() {
				return nil
			}
			f, err := os.Open(resolved)
			if err != nil {
				return err
			}
			var magic [4]byte
			_, err = io.ReadFull(f, magic[:])
			_ = f.Close()
			if err != nil || string(magic[:]) != "\x7fELF" {
				return nil
			}
			h, err := hashFile(resolved)
			if err != nil {
				return err
			}
			c.RuntimeFiles[resolved] = h
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"main.cvd", "daily.cld", "bytecode.cvd"} {
		h, err := hashFile(filepath.Join(c.DatabaseDirectory, name))
		if err != nil {
			t.Fatal(err)
		}
		c.Databases[name] = h
	}
	file := filepath.Join(t.TempDir(), "managed.json")
	data, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	return file
}
