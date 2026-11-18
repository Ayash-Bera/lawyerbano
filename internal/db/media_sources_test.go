package db

import (
	"bytes"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/media"
)

func TestMediaResultPrivateCodec(t *testing.T) {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	total := 2
	result := media.Result{TaskID: "791a2f92-c081-4497-8b4a-959c94b4418c", OperationID: "a67f4f18-a48e-4db7-95a8-949c7ce87cd2", MutationOperationID: "d060ab93-6d6f-4ab0-bd3d-f690b845f322", RequestSHA256: "b01f5ab900f796ae1cac92cbc49f62748c0842ef56315e5fe015bfa11b239dd95", Stage: media.StageDiscovery, Outcome: media.OutcomeObserved, ObservedAt: now}
	result.Discovery = &live.RecordingPage{Files: []live.RecordingFile{{Source: live.RecordingIdentity{AccountID: "synthetic-account", OwnerID: "synthetic-owner", MeetingID: "123456789", OccurrenceID: "synthetic-occurrence", FileID: "synthetic-file"}, Layout: media.DefaultLayout, Type: "MP4", Status: "completed", StartsAt: now.Add(-time.Hour), EndsAt: now.Add(-time.Minute), Size: 1024, ObservedAt: now}}, NextPageToken: "opaque-next-page", Total: &total, ObservedAt: now}
	body, err := mediaResultBody(result)
	if err != nil {
		t.Fatal("private result encoding", err)
	}
	got, err := mediaResultFromBody(body)
	if err != nil || !reflect.DeepEqual(got, result) {
		t.Fatal("pagination identity lost during persistence", err)
	}
	repeated, err := mediaResultBody(result)
	if err != nil || !bytes.Equal(body, repeated) {
		t.Fatal("same result changed independent bytes", err)
	}
	for _, malformed := range [][]byte{nil, append(append([]byte{}, body...), []byte("{}")...), bytes.Replace(body, []byte("opaque-next-page"), []byte("\x00"), 1)} {
		got, err := mediaResultFromBody(malformed)
		if err == nil || !reflect.DeepEqual(got, media.Result{}) {
			t.Fatal("invalid private body produced a result", err)
		}
	}
}

func mediaDiscoveryPage(t *testing.T, f mediaTestFixture, work media.Work, fileID, cursor string, total *int) media.Result {
	t.Helper()
	now := scheduleNow(t, f.liveTestFixture)
	d := work.Discovery
	file := live.RecordingFile{Source: live.RecordingIdentity{AccountID: d.AccountID, OwnerID: d.OwnerID, MeetingID: d.MeetingID, OccurrenceID: d.OccurrenceID, FileID: fileID}, Layout: d.LayoutPolicy, Type: "MP4", Status: "completed", StartsAt: d.Window.From.Add(time.Hour), EndsAt: d.Window.From.Add(time.Hour + 10*time.Minute), Size: 1024, ObservedAt: now}
	result := mediaObserved(work, now)
	result.Discovery = &live.RecordingPage{Files: []live.RecordingFile{file}, NextPageToken: cursor, Total: total, Terminal: cursor == "", ObservedAt: now}
	if err := media.ValidateResult(work, result, now); err != nil {
		t.Fatal("truthful occurrence page fixture", err)
	}
	return result
}

func TestDisposableMediaDiscoveryAuxiliaryCounts(t *testing.T) {
	for _, count := range []int{-1, 1, 3} {
		t.Run(map[int]string{-1: "unknown_count", 1: "one_transferable", 3: "two_auxiliary_entries"}[count], func(t *testing.T) {
			f := newMediaTestFixture(t)
			if err := f.media.mediaPlanWork(f.ctx, f.work, f.receipt); err != nil {
				t.Fatal("confirmed discovery plan", err)
			}
			var total *int
			if count >= 0 {
				total = &count
			}
			result := mediaDiscoveryPage(t, f, f.work, "synthetic-file", "", total)
			if err := f.media.RecordResult(f.ctx, f.work, result); err != nil {
				t.Fatal("retain occurrence observation", err)
			}
			file := result.Discovery.Files[0]
			key, err := media.SourceKey("local", file.Source)
			if err != nil {
				t.Fatal(err)
			}
			object := media.ObjectSpec{Environment: "local", SourceKey: key, Bucket: "synthetic-media", Key: "media/sources/local/" + key + "/1", Source: file.Source, SourceValidator: "synthetic-version-v1", Generation: 1, Size: file.Size}
			work, err := f.media.mediaPlanTransfer(f.ctx, f.work.TaskID, object)
			if err != nil || work.Transfer == nil || work.Transfer.File.Source != file.Source {
				t.Fatal("auxiliary count must not reject a transferable occurrence file", err)
			}
			var parts int
			if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.media_recording_parts WHERE recording_id=$1", work.Transfer.RecordingID).Scan(&parts); err != nil || parts != 1 {
				t.Fatal("auxiliary entries became fabricated parts", parts, err)
			}
		})
	}
}

func TestDisposableMediaDiscoveryUnknownRecovery(t *testing.T) {
	f := newMediaTestFixture(t)
	if err := f.media.mediaPlanWork(f.ctx, f.work, f.receipt); err != nil {
		t.Fatal("confirmed discovery plan", err)
	}
	var resultID string
	if err := f.owner.QueryRow(f.ctx, "SELECT result_operation_id FROM app.media_work_requests WHERE task_id=$1", f.work.TaskID).Scan(&resultID); err != nil {
		t.Fatal(err)
	}
	for _, outcome := range []media.Outcome{media.OutcomeUnknown, media.OutcomeHeld} {
		r := mediaObserved(f.work, scheduleNow(t, f.liveTestFixture))
		r.Outcome, r.ReasonCode = outcome, "provider_uncertain"
		for range 2 {
			if err := f.media.RecordResult(f.ctx, f.work, r); err != nil {
				t.Fatal("read uncertainty must remain provisional", err)
			}
		}
	}
	var operations, claims, observations int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_operations WHERE id=$1", resultID).Scan(&operations); err != nil || operations != 0 {
		t.Fatal("uncertainty occupied discovery result identity", operations, err)
	}
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.media_work_claims WHERE task_id=$1", f.work.TaskID).Scan(&claims); err != nil || claims != 0 {
		t.Fatal("read-only discovery gained a mutation claim", claims, err)
	}
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.media_source_progress WHERE task_id=$1", f.work.TaskID).Scan(&observations); err != nil || observations != 2 {
		t.Fatal("provisional replay changed observation history", observations, err)
	}
	page := mediaDiscoveryPage(t, f, f.work, "synthetic-file", "", nil)
	for range 2 {
		if err := f.media.RecordResult(f.ctx, f.work, page); err != nil {
			t.Fatal("conclusive read after uncertainty", err)
		}
	}
	changed := page
	changed.ObservedAt = page.ObservedAt.Add(time.Microsecond)
	if err := f.media.RecordResult(f.ctx, f.work, changed); !errors.Is(err, media.ErrConflict) {
		t.Fatal("confirmed page observation was replaceable", err)
	}
}

func TestDisposableMediaDiscoveryPageChain(t *testing.T) {
	f := newMediaTestFixture(t)
	if err := f.media.mediaPlanWork(f.ctx, f.work, f.receipt); err != nil {
		t.Fatal("confirmed first page plan", err)
	}
	first := mediaDiscoveryPage(t, f, f.work, "synthetic-file-a", "private-page-two", nil)
	if err := f.media.RecordResult(f.ctx, f.work, first); err != nil {
		t.Fatal("confirmed nonterminal page", err)
	}
	type planned struct {
		work media.Work
		err  error
	}
	results := make(chan planned, 3)
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			w, err := f.media.mediaPlanDiscoverySuccessor(f.ctx, f.work.TaskID)
			results <- planned{w, err}
		})
	}
	wg.Wait()
	close(results)
	var next media.Work
	for got := range results {
		if got.err != nil && !errors.Is(got.err, media.ErrRecovery) {
			t.Fatal("concurrent page planning", got.err)
		}
		if got.err == nil {
			if next.TaskID != "" && next.TaskID != got.work.TaskID {
				t.Fatal("concurrent retries forked page identity")
			}
			next = got.work
		}
	}
	if next.TaskID == "" {
		var err error
		next, err = f.media.mediaPlanDiscoverySuccessor(f.ctx, f.work.TaskID)
		if err != nil {
			t.Fatal("reload stable successor", err)
		}
	}
	if next.TaskID == f.work.TaskID || next.Discovery == nil || next.Discovery.Cursor != "private-page-two" || next.Discovery.CursorObservedAt == nil || !next.Discovery.CursorObservedAt.Equal(first.Discovery.ObservedAt) {
		t.Fatal("successor lost privately retained cursor identity or original observation time")
	}
	if got, err := f.media.LoadWork(f.ctx, next.TaskID); err != nil || !reflect.DeepEqual(got.Discovery, next.Discovery) {
		t.Fatal("cursor did not survive exact persisted reload", err)
	}
	if dispatch, err := f.media.ClaimDispatch(f.ctx, next); err == nil || dispatch.Claimed || !reflect.DeepEqual(dispatch.Work, media.Work{}) {
		t.Fatal("page task acquired mutation permission")
	}
	second := mediaDiscoveryPage(t, f, next, "synthetic-file-b", "", nil)
	second.Discovery.Files[0].StartsAt = second.Discovery.Files[0].StartsAt.Add(11 * time.Minute)
	second.Discovery.Files[0].EndsAt = second.Discovery.Files[0].EndsAt.Add(11 * time.Minute)
	if err := f.media.RecordResult(f.ctx, next, second); err != nil {
		t.Fatal("terminal second page", err)
	}
	if selection, err := f.media.mediaDiscoveryAggregate(f.ctx, f.work.TaskID); err == nil || len(selection.Files) != 0 {
		t.Fatal("multipage terminal cursor became a snapshot guarantee")
	}
	final, err := f.media.mediaPlanDiscoveryFinal(f.ctx, f.work.TaskID)
	if err != nil || final.TaskID == next.TaskID || final.TaskID == f.work.TaskID || final.Discovery.Cursor != "" {
		t.Fatal("separate final occurrence observation", err)
	}
	last := mediaDiscoveryPage(t, f, final, "synthetic-file-a", "", nil)
	last.Discovery.Files = []live.RecordingFile{first.Discovery.Files[0], second.Discovery.Files[0]}
	for i := range last.Discovery.Files {
		last.Discovery.Files[i].ObservedAt = last.ObservedAt
	}
	if err := f.media.RecordResult(f.ctx, final, last); err != nil {
		t.Fatal("independent final snapshot", err)
	}
	selection, err := f.media.mediaDiscoveryAggregate(f.ctx, f.work.TaskID)
	if err != nil || len(selection.Files) != 2 || selection.Files[0].Source.FileID != "synthetic-file-a" || selection.Files[1].Source.FileID != "synthetic-file-b" || selection.FinalTaskID != final.TaskID || len(selection.SHA256) != 64 {
		t.Fatal("complete bounded scan selection", err)
	}
}
