package media

import (
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
)

func TestSourceInventoryPreservesRawCompleteness(t *testing.T) {
	now := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
	identity := live.RecordingIdentity{AccountID: "account", OwnerID: "owner", MeetingID: "123456789", OccurrenceID: "occurrence"}
	discovery := DiscoveryWork{Environment: "local", AccountID: identity.AccountID, OwnerID: identity.OwnerID, MeetingID: identity.MeetingID, OccurrenceID: identity.OccurrenceID, LayoutPolicy: DefaultLayout}
	file := live.RecordingFile{Source: identity, Type: "MP4", Layout: DefaultLayout, Status: "completed", Size: 1024, StartsAt: now.Add(-time.Hour), EndsAt: now.Add(-time.Minute), ObservedAt: now}
	file.Source.FileID = "video"
	caption := live.RecordingFile{Source: identity, Type: "CC", ObservedAt: now}
	caption.Source.FileID = "caption"
	count := 2
	inventory := live.OccurrenceInventory{Version: 1, Source: identity, CountUnit: "recording_files_and_participant_audio_files", RawCount: 2, RecordingCount: 2, ReportedCount: &count, Terminal: true, ObservedAt: now,
		Facts: []live.RecordingInventoryFact{{Category: "recording_files", File: file}, {Category: "recording_files", File: caption, Exclusion: "captions"}}}
	selected, err := ValidateSourceInventory(inventory, discovery, now)
	if err != nil || len(selected) != 1 || selected[0].Source.FileID != "video" {
		t.Fatalf("complete two-file inventory must select only the teaching video: %v %v", selected, err)
	}
	for _, tc := range []struct {
		name   string
		change func(*live.OccurrenceInventory)
	}{
		{"filtered_count", func(v *live.OccurrenceInventory) { v.RawCount = 1 }},
		{"missing_raw_fact", func(v *live.OccurrenceInventory) { v.Facts = v.Facts[:1] }},
		{"owner_count_unit", func(v *live.OccurrenceInventory) { v.CountUnit = "meetings" }},
		{"nonterminal", func(v *live.OccurrenceInventory) { v.Terminal = false }},
		{"wrong_occurrence", func(v *live.OccurrenceInventory) { v.Source.OccurrenceID = "new-occurrence" }},
		{"fabricated_exclusion", func(v *live.OccurrenceInventory) { v.Facts[0].Exclusion = "captions" }},
		{"duplicate_id", func(v *live.OccurrenceInventory) { v.Facts[1].File.Source.FileID = "video" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := inventory
			bad.Facts = append([]live.RecordingInventoryFact(nil), inventory.Facts...)
			tc.change(&bad)
			if _, err := ValidateSourceInventory(bad, discovery, now); err == nil {
				t.Fatal("incomplete or misbound inventory authorized selection")
			}
		})
	}
}

func TestSourceDeadlineNeverRenewsOriginalBudgets(t *testing.T) {
	start := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
	step := IngestStep{Version: 1, Episode: SourceEpisode{Version: 1, AdmittedAt: start, Deadline: start.Add(24 * time.Hour)}, WorkStartedAt: start, WorkDeadline: start.Add(15 * time.Minute)}
	now := start.Add(14*time.Minute + 30*time.Second)
	got, err := SourceStepDeadline(step, now, now.Add(130*time.Second))
	if err != nil || !got.Equal(start.Add(15*time.Minute)) {
		t.Fatalf("redelivery renewed work deadline: %v %v", got, err)
	}
	if _, err := SourceStepDeadline(step, start.Add(15*time.Minute), start.Add(time.Hour)); err == nil {
		t.Fatal("expired original work admitted another delivery")
	}
	step.WorkStartedAt = start.Add(23*time.Hour + 59*time.Minute)
	step.WorkDeadline = step.WorkStartedAt.Add(15 * time.Minute)
	got, err = SourceStepDeadline(step, step.WorkStartedAt, step.WorkStartedAt.Add(130*time.Second))
	if err != nil || !got.Equal(start.Add(24*time.Hour)) {
		t.Fatalf("new work extended original episode: %v %v", got, err)
	}
	step.WorkDeadline = step.WorkStartedAt.Add(16 * time.Minute)
	if _, err := SourceStepDeadline(step, step.WorkStartedAt, step.WorkDeadline); err == nil {
		t.Fatal("invalid original work budget accepted")
	}
}
