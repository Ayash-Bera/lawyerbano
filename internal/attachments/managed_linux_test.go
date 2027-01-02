//go:build linux

package attachments

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestManagedManifestPolicyAndDatabaseFreshness(t *testing.T) {
	now := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		stamp time.Time
		valid bool
	}{
		{"fresh", now.Add(-time.Hour), true}, {"boundary", now.Add(-72 * time.Hour), false}, {"future", now.Add(time.Second), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "daily.cld")
			header := fmt.Sprintf("ClamAV-VDB:01 Jan 2027 00-00 +0000:28228:1:90:unused:unused:fixture:%d", tc.stamp.Unix())
			if err := os.WriteFile(p, append([]byte(header), bytes.Repeat([]byte(" "), 512-len(header))...), 0600); err != nil {
				t.Fatal(err)
			}
			v, err := dailyDatabaseVersion(p, 72*time.Hour, now)
			if (err == nil) != tc.valid {
				t.Fatal(v, err)
			}
		})
	}
	c := ManagedConfig{Clamd: "/usr/sbin/clamd", Sigtool: "/usr/bin/sigtool", QPDF: "/usr/bin/qpdf", Limiter: "/usr/bin/prlimit", DatabaseDirectory: "/database", SpoolDirectory: "/tmp/private", Databases: map[string]string{}, RuntimeFiles: map[string]string{}}
	for _, p := range []string{c.Clamd, c.Sigtool, c.QPDF, c.Limiter} {
		c.RuntimeFiles[p] = strings.Repeat("a", 64)
	}
	for _, p := range []string{"main.cvd", "daily.cld", "bytecode.cvd"} {
		c.Databases[p] = strings.Repeat("b", 64)
	}
	p := filepath.Join(t.TempDir(), "manifest.json")
	body, _ := json.Marshal(c)
	if err := os.WriteFile(p, body, 0600); err != nil {
		t.Fatal(err)
	}
	o := ScannerOptions{Network: "managed", Address: p, ParserPolicyVersion: ResourceParserVersion, MaxSignatureAge: 72 * time.Hour, Timeout: 20 * time.Second, MaxBytes: resourceMaxBytes}
	o.ConfigVersion = ManagedPolicyVersion(o)
	if _, err := ReadManagedConfig(o); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*ScannerOptions){
		func(o *ScannerOptions) { o.ConfigVersion = "unbound declaration" },
		func(o *ScannerOptions) {
			o.ConfigVersion = "b53d3975fb8fd5da8485fbf5901203eaa31964b665e491312d612ad9b541ad90"
		},
		func(o *ScannerOptions) {
			o.ConfigVersion = "794d2ef09b5fd565949977f314b712c6c61591f4225871b5929f6a7c4fdc8422"
		},
		func(o *ScannerOptions) { o.Timeout = 21 * time.Second; o.ConfigVersion = ManagedPolicyVersion(*o) },
		func(o *ScannerOptions) { o.MaxBytes = resourceMaxBytes + 1; o.ConfigVersion = ManagedPolicyVersion(*o) },
		func(o *ScannerOptions) {
			o.MaxSignatureAge = 73 * time.Hour
			o.ConfigVersion = ManagedPolicyVersion(*o)
		},
	} {
		changed := o
		change(&changed)
		if _, err := ReadManagedConfig(changed); err == nil {
			t.Fatal("invalid managed policy accepted")
		}
	}
	delete(c.Databases, "main.cvd")
	c.Databases["arbitrary.ndb"] = strings.Repeat("a", 64)
	body, _ = json.Marshal(c)
	if err := os.WriteFile(p, body, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadManagedConfig(o); err == nil {
		t.Fatal("partial/nonofficial database inventory accepted")
	}
}

func TestManagedDecodedAggregateBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name        string
		used, parts int
		allowed     bool
	}{
		{"byte boundary", resourceMaxBytes - 1, 0, true}, {"bytes exceeded", resourceMaxBytes, 0, false}, {"part boundary", 0, 1023, true}, {"parts exceeded", 0, 1024, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			p := formatInspector{budget: &inspectionBudget{bytes: tc.used, parts: tc.parts}, scan: func(context.Context, []byte) error { calls++; return nil }}
			err := p.content(context.Background(), []byte("x"))
			if (err == nil) != tc.allowed || calls != map[bool]int{true: 1, false: 0}[tc.allowed] {
				t.Fatal("budget", err, calls)
			}
		})
	}
	p := formatInspector{budget: &inspectionBudget{bytes: resourceMaxBytes - 1}}
	sibling := p
	if err := p.content(context.Background(), []byte("a")); err != nil {
		t.Fatal(err)
	}
	if err := sibling.content(context.Background(), []byte("b")); err == nil {
		t.Fatal("nested member reset budget")
	}
}

func TestManagedPolicyRequiresObservedInputs(t *testing.T) {
	now := time.Now().UTC()
	o := FrozenObject{SHA256: strings.Repeat("a", 64), Bytes: 3}
	e := ScanEvidence{SHA256: o.SHA256, Bytes: o.Bytes, Malware: "clean", Coverage: "complete", Format: "application/pdf", EngineVersion: "ClamAV 1.4.7", SignatureVersion: "28228", SignatureUpdatedAt: now.Add(-time.Hour), FinishedAt: now, ConfigVersion: "current-policy", ParserPolicyVersion: ResourceParserVersion, RuntimeGeneration: "10000000-0000-4000-8000-000000000001", RuntimeSHA256: strings.Repeat("b", 64), DatabaseSHA256: strings.Repeat("c", 64), ObservedConfigSHA256: strings.Repeat("d", 64)}
	p := ScanPolicy{ConfigVersion: e.ConfigVersion, ParserPolicyVersion: ResourceParserVersion, MaxSignatureAge: 72 * time.Hour, Formats: []string{"application/pdf"}}
	if EvaluateScan(o, e, p, now) != Released {
		t.Fatal("valid managed receipt held")
	}
	for _, change := range []func(*ScanEvidence){func(e *ScanEvidence) { e.RuntimeGeneration = "" }, func(e *ScanEvidence) { e.RuntimeSHA256 = "" }, func(e *ScanEvidence) { e.DatabaseSHA256 = "" }, func(e *ScanEvidence) { e.ObservedConfigSHA256 = "" }, func(e *ScanEvidence) { e.ConfigVersion = "pre-fix-policy" }} {
		changed := e
		change(&changed)
		if EvaluateScan(o, changed, p, now) == Released {
			t.Fatal("unbound managed evidence released")
		}
	}
}
