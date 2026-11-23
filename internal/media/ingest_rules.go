package media

import (
	"reflect"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
)

func ValidateSourceInventoryResult(work Work, result Result) error {
	e := result.SourceInventory
	if e == nil || work.Discovery == nil || result.Discovery == nil || !e.Inventory.ObservedAt.Equal(result.ObservedAt) {
		return ErrValidation
	}
	files, err := ValidateSourceInventory(e.Inventory, *work.Discovery, result.ObservedAt)
	p := result.Discovery
	r := e.Selection
	if err != nil || !reflect.DeepEqual(p.Files, files) || !p.Terminal || p.NextPageToken != "" || p.Total == nil || *p.Total != e.Inventory.RawCount || !p.ObservedAt.Equal(result.ObservedAt) ||
		r.Version != 1 || !canonicalID(r.ID) || !canonicalID(r.RecordingID) || r.DiscoveryTaskID != work.TaskID || !canonicalID(r.EventReceiptID) || !canonicalID(r.ResultOperationID) || r.PreviousID != "" && !canonicalID(r.PreviousID) || len(r.Members) != len(files) {
		return ErrValidation
	}
	seen := map[int]bool{}
	for i, member := range r.Members {
		file := member.File
		file.ObservedAt = files[i].ObservedAt
		if file != files[i] || !observedBy(member.File.ObservedAt, result.ObservedAt) || !canonicalID(member.DiscoveryTaskID) || !canonicalID(member.ValidatorStepID) || member.Generation != 1 || member.SourceSequence < 1 || member.SourceSequence > MaximumParts || seen[member.SourceSequence] {
			return ErrValidation
		}
		seen[member.SourceSequence] = true
	}
	return nil
}

func SourceStepDeadline(step IngestStep, now, leaseUntil time.Time) (time.Time, error) {
	e := step.Episode
	if step.Version != 1 || e.Version != 1 || !timestamp(now) || !timestamp(e.AdmittedAt) ||
		!e.Deadline.Equal(e.AdmittedAt.Add(SourceEpisodeDuration)) || !timestamp(step.WorkStartedAt) ||
		step.WorkStartedAt.Before(e.AdmittedAt) || !step.WorkDeadline.Equal(step.WorkStartedAt.Add(SourceWorkDuration)) || now.Before(step.WorkStartedAt) {
		return time.Time{}, ErrValidation
	}
	deadline := now.Add(SourceDeliveryDuration)
	for _, bound := range []time.Time{leaseUntil, e.Deadline, step.WorkDeadline} {
		if !timestamp(bound) || !now.Before(bound) {
			return time.Time{}, ErrNotReady
		}
		if bound.Before(deadline) {
			deadline = bound
		}
	}
	return deadline, nil
}

func ValidateSourceInventory(v live.OccurrenceInventory, d DiscoveryWork, now time.Time) ([]live.RecordingFile, error) {
	want := live.RecordingIdentity{AccountID: d.AccountID, OwnerID: d.OwnerID, MeetingID: d.MeetingID, OccurrenceID: d.OccurrenceID}
	if v.Version != 1 || v.Source != want || v.CountUnit != "recording_files_and_participant_audio_files" ||
		!v.Terminal || !observedBy(v.ObservedAt, now) || v.RawCount < 0 || v.RawCount > MaximumParts ||
		v.RawCount != len(v.Facts) || v.RecordingCount < 0 || v.ParticipantAudioCount < 0 ||
		v.RecordingCount+v.ParticipantAudioCount != v.RawCount || v.ReportedCount != nil && *v.ReportedCount != v.RawCount {
		return nil, ErrValidation
	}
	seen := make(map[string]bool)
	files := make([]live.RecordingFile, 0, len(v.Facts))
	recording, participant := 0, 0
	for _, fact := range v.Facts {
		file := fact.File
		source := file.Source
		source.FileID = ""
		if source != want || !file.ObservedAt.Equal(v.ObservedAt) || !identifier(file.Type, 32) ||
			file.Source.FileID != "" && (!opaque(file.Source.FileID, 256) || seen[file.Source.FileID]) {
			return nil, ErrConflict
		}
		if file.Source.FileID != "" {
			seen[file.Source.FileID] = true
		}
		switch fact.Category {
		case "recording_files":
			recording++
		case "participant_audio_files":
			participant++
		default:
			return nil, ErrValidation
		}
		exclusion := ""
		switch {
		case file.Type == "CC":
			exclusion = "captions"
		case file.Type == "TIMELINE":
			exclusion = "timeline"
		case file.Type == "M4A" && file.Layout == "":
			exclusion = "participant_audio"
		}
		if fact.Exclusion != exclusion {
			return nil, ErrValidation
		}
		if exclusion == "" {
			files = append(files, file)
		}
	}
	if recording != v.RecordingCount || participant != v.ParticipantAudioCount {
		return nil, ErrValidation
	}
	return SelectParts(files, d.LayoutPolicy)
}

func validUploadIntent(intent UploadIntent) bool {
	return intent.Version == 1 && canonicalID(intent.DispatchID) && validObject(intent.Object)
}

func validSourceUpload(upload SourceUpload) bool {
	return validUploadIntent(upload.Intent) && validUpload(upload.Checkpoint) && upload.Checkpoint.Object == upload.Intent.Object
}

func validSourceWrite(receipt SourceWriteReceipt, now time.Time) bool {
	return validUploadIntent(receipt.Intent) && receipt.Receipt.Object == receipt.Intent.Object && validReceipt(receipt.Receipt, now)
}
