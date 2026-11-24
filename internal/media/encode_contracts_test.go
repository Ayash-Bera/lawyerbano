package media

import (
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
)

func encodeFixture() (EncodeEpisode, EncodeStep, EncodePermit) {
	e := EncodeEpisode{Version: 1, ID: recordingID, CopyOperationID: operationID, AccountID: "stream-account", Policy: EncodePolicy, Source: SourceVerificationReference{partID, operationID, strings.Repeat("a", 64), recordingID, strings.Repeat("b", 64)},
		Binding: Binding{Environment: "test", RecordingID: recordingID, PartID: partID, SourceKey: strings.Repeat("c", 64), SourceSHA256: strings.Repeat("d", 64), Generation: 2, SourceGeneration: 1}, RecoveryEpoch: 1, AdmittedAt: observed, Deadline: observed.Add(24 * time.Hour)}
	s := EncodeStep{Version: 1, ID: operationID, EpisodeID: e.ID, ParentID: e.Source.TaskID, ParentResultSHA256: e.Source.ResultSHA256, RequestSHA256: strings.Repeat("e", 64), Action: EncodeCopy, StartedAt: observed, Deadline: observed.Add(15 * time.Minute)}
	p := EncodePermit{StepID: s.ID, EpisodeID: e.ID, CopyOperationID: e.CopyOperationID, RequestSHA256: s.RequestSHA256, Message: jobs.Message{ID: 42, ReadCount: 1, Kind: EncodeQueue, OperationKey: s.ID}, Generation: 2, RecoveryEpoch: 1, Action: s.Action, AcquiredAt: observed, ExpiresAt: observed.Add(120 * time.Second), LeaseExpiresAt: observed.Add(130 * time.Second)}
	return e, s, p
}

func TestEncodePermitBindsFullMessageAndOriginalEndpoints(t *testing.T) {
	e, s, p := encodeFixture()
	if err := ValidateEncodePermit(e, s, p, p.Message, observed); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*EncodePermit){
		"message_id": func(p *EncodePermit) { p.Message.ID++ }, "read_count": func(p *EncodePermit) { p.Message.ReadCount++ },
		"kind": func(p *EncodePermit) { p.Message.Kind = "live_recording" }, "key": func(p *EncodePermit) { p.Message.OperationKey = partID },
		"generation": func(p *EncodePermit) { p.Generation++ }, "epoch": func(p *EncodePermit) { p.RecoveryEpoch++ },
		"step": func(p *EncodePermit) { p.StepID = partID }, "action": func(p *EncodePermit) { p.Action = EncodePublish },
		"extended": func(p *EncodePermit) { p.ExpiresAt = p.ExpiresAt.Add(time.Nanosecond) },
		"copy":     func(p *EncodePermit) { p.CopyOperationID = partID },
		"lease":    func(p *EncodePermit) { p.LeaseExpiresAt = p.LeaseExpiresAt.Add(time.Nanosecond) },
	} {
		t.Run(name, func(t *testing.T) {
			changed := p
			mutate(&changed)
			if ValidateEncodePermit(e, s, changed, p.Message, observed) == nil {
				t.Fatal("foreign permit accepted")
			}
		})
	}
	if ValidateEncodePermit(e, s, p, p.Message, p.ExpiresAt) == nil {
		t.Fatal("deadline equality accepted")
	}
	p.Message.ReadCount = 6
	if ValidateEncodePermit(e, s, p, p.Message, observed) == nil {
		t.Fatal("retry limit accepted")
	}
}

func TestEncodeRetryCannotResetStepOrEpisodeDeadline(t *testing.T) {
	e, s, p := encodeFixture()
	p.AcquiredAt = s.Deadline.Add(-time.Second)
	p.ExpiresAt = s.Deadline
	p.LeaseExpiresAt = s.Deadline
	if ValidateEncodePermit(e, s, p, p.Message, p.AcquiredAt) != nil {
		t.Fatal("clipped retry rejected")
	}
	p.ExpiresAt = p.AcquiredAt.Add(EncodeDeliveryLifetime)
	if ValidateEncodePermit(e, s, p, p.Message, p.AcquiredAt) == nil {
		t.Fatal("retry extended original endpoint")
	}
	e.Deadline = e.Deadline.Add(time.Second)
	if ValidateEncodeEpisode(e) == nil {
		t.Fatal("episode deadline extended")
	}
}

func TestEncodePollSlotsAreFixedAndDetached(t *testing.T) {
	e, s, _ := encodeFixture()
	s.Action = EncodePoll
	for ordinal, offset := range EncodePollOffsets() {
		s.Ordinal = ordinal
		s.StartedAt = e.AdmittedAt.Add(offset)
		s.Deadline = s.StartedAt.Add(EncodeStepLifetime)
		if ValidateEncodeStep(e, s) != nil {
			t.Fatal("valid slot rejected")
		}
		s.StartedAt = s.StartedAt.Add(time.Second)
		s.Deadline = s.Deadline.Add(time.Second)
		if ValidateEncodeStep(e, s) == nil {
			t.Fatal("shifted poll accepted")
		}
	}
	slots := EncodePollOffsets()
	slots[0] = time.Hour
	if EncodePollOffsets()[0] != 0 {
		t.Fatal("caller changed scheduling policy")
	}
}
