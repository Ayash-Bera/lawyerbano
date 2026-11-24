package media

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"
)

func TestPostProbeAssetPreservesOriginalProof(t *testing.T) {
	original := publication()
	before, _ := json.Marshal(original)
	confirmed, started := observed.Add(time.Second), observed.Add(2*time.Second)
	current := original.Asset
	current.ObservedAt = started.Add(time.Second)
	current.PctComplete = "100"
	currentBefore, _ := json.Marshal(current)
	if err := ValidatePostProbeAsset(original, current, confirmed, started, current.ObservedAt); err != nil {
		t.Fatal("same semantic asset refused with independent observation")
	}
	after, _ := json.Marshal(original)
	currentAfter, _ := json.Marshal(current)
	currentDigest, err := AssetDigest(current)
	if err != nil || currentDigest == original.Evidence.Input.AssetSHA256 || !bytes.Equal(before, after) || !bytes.Equal(currentBefore, currentAfter) {
		t.Fatal("comparison rewrote or confused original and current observations")
	}
}

func TestPostProbeAssetRefusesChangedSemantics(t *testing.T) {
	for name, change := range map[string]func(*StreamAsset){
		"account":           func(a *StreamAsset) { a.AccountID = "foreign" },
		"uid":               func(a *StreamAsset) { a.UID = strings.Repeat("a", 32) },
		"marker":            func(a *StreamAsset) { a.Marker = "foreign-copy" },
		"source":            func(a *StreamAsset) { a.Binding.SourceSHA256 = strings.Repeat("a", 64) },
		"source-generation": func(a *StreamAsset) { a.Binding.SourceGeneration++ },
		"stream-generation": func(a *StreamAsset) { a.Binding.Generation++ },
		"state":             func(a *StreamAsset) { a.State = "inprogress" },
		"39-percent":        func(a *StreamAsset) { a.PctComplete = "39" },
		"rounded-100":       func(a *StreamAsset) { a.PctComplete = "100.00000000000000000001" },
		"not-ready":         func(a *StreamAsset) { a.ReadyToStream = pointer(false) },
		"unknown-ready":     func(a *StreamAsset) { a.ReadyToStream = nil },
		"public":            func(a *StreamAsset) { a.SignedOnly = pointer(false) },
		"unknown-privacy":   func(a *StreamAsset) { a.SignedOnly = nil },
		"duration":          func(a *StreamAsset) { a.DurationSeconds = pointer(60.1) },
		"nan-duration":      func(a *StreamAsset) { a.DurationSeconds = pointer(math.NaN()) },
		"unknown-duration":  func(a *StreamAsset) { a.DurationSeconds = nil },
		"width":             func(a *StreamAsset) { a.Width = pointer(640) },
		"unknown-height":    func(a *StreamAsset) { a.Height = nil },
	} {
		t.Run(name, func(t *testing.T) {
			original := publication()
			current := original.Asset
			current.ObservedAt = observed.Add(3 * time.Second)
			change(&current)
			if !errors.Is(ValidatePostProbeAsset(original, current, observed.Add(time.Second), observed.Add(2*time.Second), current.ObservedAt), ErrNotReady) {
				t.Fatal("changed asset passed post-probe comparison")
			}
		})
	}
}

func TestPostProbeAssetRequiresOriginalProofAndOrderedRead(t *testing.T) {
	for name, change := range map[string]func(*PublicationInput, *StreamAsset, *time.Time, *time.Time, *time.Time){
		"original-hash": func(p *PublicationInput, _ *StreamAsset, _, _, _ *time.Time) {
			p.Evidence.Input.AssetSHA256 = strings.Repeat("a", 64)
		},
		"original-hidden": func(p *PublicationInput, _ *StreamAsset, _, _, _ *time.Time) { p.Visible = false },
		"original-missing-audio": func(p *PublicationInput, _ *StreamAsset, _, _, _ *time.Time) {
			p.Evidence.Samples[0].Audio.State = TrackAbsent
		},
		"sample-after-confirm": func(p *PublicationInput, _ *StreamAsset, confirmed, _, _ *time.Time) {
			p.Evidence.Samples[0].ObservedAt = confirmed.Add(time.Nanosecond)
		},
		"zero-confirm":     func(_ *PublicationInput, _ *StreamAsset, confirmed, _, _ *time.Time) { *confirmed = time.Time{} },
		"zero-start":       func(_ *PublicationInput, _ *StreamAsset, _, start, _ *time.Time) { *start = time.Time{} },
		"zero-observation": func(_ *PublicationInput, a *StreamAsset, _, _, _ *time.Time) { a.ObservedAt = time.Time{} },
		"zero-now":         func(_ *PublicationInput, _ *StreamAsset, _, _, now *time.Time) { *now = time.Time{} },
		"read-before-confirm": func(_ *PublicationInput, _ *StreamAsset, confirmed, start, _ *time.Time) {
			*start = confirmed.Add(-time.Nanosecond)
		},
		"observation-before-read": func(_ *PublicationInput, a *StreamAsset, _, start, _ *time.Time) {
			a.ObservedAt = start.Add(-time.Nanosecond)
		},
		"future-observation": func(_ *PublicationInput, a *StreamAsset, _, _, now *time.Time) {
			a.ObservedAt = now.Add(time.Nanosecond)
		},
		"stale-read": func(_ *PublicationInput, _ *StreamAsset, _, start, now *time.Time) { *now = start.Add(streamTimeout) },
	} {
		t.Run(name, func(t *testing.T) {
			original := publication()
			confirmed, started, now := observed.Add(time.Second), observed.Add(2*time.Second), observed.Add(3*time.Second)
			current := original.Asset
			current.ObservedAt = now
			change(&original, &current, &confirmed, &started, &now)
			if !errors.Is(ValidatePostProbeAsset(original, current, confirmed, started, now), ErrNotReady) {
				t.Fatal("unproven or unordered post-probe comparison passed")
			}
		})
	}
}
