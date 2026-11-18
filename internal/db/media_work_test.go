package db

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"math"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/media"
	"github.com/google/uuid"
)

func mediaObserved(work media.Work, at time.Time) media.Result {
	return media.Result{TaskID: work.TaskID, OperationID: work.OperationID, MutationOperationID: work.MutationOperationID, RequestSHA256: work.RequestSHA256, Stage: work.Stage, Outcome: media.OutcomeObserved, ObservedAt: at}
}

func mediaEncodingFixture(t *testing.T) (mediaTestFixture, media.Work) {
	t.Helper()
	f, verified, source := mediaVerifiedFixture(t)
	work, err := f.media.mediaPlanEncoding(f.ctx, verified.TaskID)
	if err != nil || work.Stage != media.StageEncoding || work.Encoding == nil || !reflect.DeepEqual(work.Encoding.Source, source) || work.OperationID != verified.OperationID || work.TaskID == verified.TaskID || work.MutationOperationID == verified.MutationOperationID || work.Dispatched {
		t.Fatal("derive independently confirmed encoding task", err)
	}
	return f, work
}

func mediaAssetObservation(t *testing.T, f mediaTestFixture, work media.Work) media.StreamAsset {
	t.Helper()
	encoding := work.Encoding
	if encoding == nil && work.Reconcile != nil {
		encoding = &work.Reconcile.Encoding
	}
	if encoding == nil {
		t.Fatal("asset observation needs an encoding origin")
	}
	yes, duration, width, height := true, 600.0, 320, 240
	return media.StreamAsset{AccountID: encoding.AccountID, UID: strings.Repeat("c", 32), Marker: encoding.Marker, Binding: encoding.Binding, State: "ready", PctComplete: "100.00", ReadyToStream: &yes, SignedOnly: &yes, DurationSeconds: &duration, Width: &width, Height: &height, ObservedAt: scheduleNow(t, f.liveTestFixture)}
}

func mediaReconcileIntentFixture(f mediaTestFixture, work media.Work) mediaReconcileIntent {
	return mediaReconcileIntent{Purpose: "resolve_copy", Lookup: media.StreamLookup{AccountID: work.Encoding.AccountID, Marker: work.Encoding.Marker, From: work.CheckedAt.Add(-time.Minute), Until: work.CheckedAt.Add(time.Hour)}}
}

func TestDisposableMediaEncodingOriginalClaim(t *testing.T) {
	f, work := mediaEncodingFixture(t)
	var results int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.media_work_results WHERE task_id=$1", work.TaskID).Scan(&results); err != nil || results != 0 {
		t.Fatal("planning fabricated a copy result", results, err)
	}
	claimed := mediaClaimWork(t, f, work)
	var originalClaim []byte
	if err := f.owner.QueryRow(f.ctx, "SELECT claim_body FROM app.media_work_requests WHERE task_id=$1", work.TaskID).Scan(&originalClaim); err != nil {
		t.Fatal(err)
	}
	for _, outcome := range []media.Outcome{media.OutcomeUnknown, media.OutcomeHeld} {
		r := mediaObserved(claimed, scheduleNow(t, f.liveTestFixture))
		r.Outcome, r.ReasonCode = outcome, "provider_uncertain"
		if err := f.media.RecordResult(f.ctx, claimed, r); err != nil {
			t.Fatal("retain uncertain copy under original claim", err)
		}
	}
	restored, err := f.media.LoadWork(f.ctx, work.TaskID)
	if err != nil || !restored.Dispatched || !restored.Reconciliation || restored.MutationOperationID != work.MutationOperationID {
		t.Fatal("lost original one-use copy permission", err)
	}
	if dispatch, err := f.media.ClaimDispatch(f.ctx, restored); err != nil || dispatch.Claimed || !dispatch.Work.Reconciliation {
		t.Fatal("uncertain copy granted a second create", err)
	}
	asset := mediaAssetObservation(t, f, restored)
	result := mediaObserved(restored, asset.ObservedAt)
	result.Asset = &asset
	if err := media.ValidateResult(restored, result, result.ObservedAt); err != nil {
		t.Fatal("synthetic exact copy observation shape", err)
	}
	for range 2 {
		if err := f.media.RecordResult(f.ctx, restored, result); err != nil {
			t.Fatal("conclusive copy readback and exact replay", err)
		}
	}
	changed := result
	changed.ObservedAt = result.ObservedAt.Add(time.Microsecond)
	if err := f.media.RecordResult(f.ctx, restored, changed); !errors.Is(err, media.ErrConflict) {
		t.Fatal("copy observation time was replaceable", err)
	}
	var claim []byte
	if err := f.owner.QueryRow(f.ctx, "SELECT claim_body FROM app.media_work_requests WHERE task_id=$1", work.TaskID).Scan(&claim); err != nil || !bytes.Equal(claim, originalClaim) {
		t.Fatal("result replaced original claim bytes", err)
	}
	var claims, assets int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.media_work_claims WHERE task_id=$1", work.TaskID).Scan(&claims); err != nil || claims != 1 {
		t.Fatal("copy permission count", claims, err)
	}
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.media_assets WHERE part_id=$1", work.Encoding.Binding.PartID).Scan(&assets); err != nil || assets != 1 {
		t.Fatal("exact copy association missing or duplicated", assets, err)
	}
}

func TestDisposableMediaReconciliationClaimPredecessor(t *testing.T) {
	f, work := mediaEncodingFixture(t)
	intent := mediaReconcileIntentFixture(f, work)
	if read, err := f.media.mediaPlanReconciliation(f.ctx, work.TaskID, "", intent); err == nil || !reflect.DeepEqual(read, media.Work{}) {
		t.Fatal("unclaimed origin authorized a recovery read")
	}
	claimed := mediaClaimWork(t, f, work)
	read, err := f.media.mediaPlanReconciliation(f.ctx, work.TaskID, "", intent)
	if err != nil || read.Stage != media.StageReconciliation || read.Reconcile == nil || !read.Reconciliation || read.MutationOperationID != claimed.MutationOperationID || read.OperationID != claimed.OperationID {
		t.Fatal("confirmed original claim must support read-only reconciliation without a result", err)
	}
	again, err := f.media.mediaPlanReconciliation(f.ctx, work.TaskID, "", intent)
	if err != nil || again.TaskID != read.TaskID || again.RequestSHA256 != read.RequestSHA256 {
		t.Fatal("repeated planning forked recovery identity", err)
	}
	var results, claims int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.media_work_results WHERE task_id=$1", work.TaskID).Scan(&results); err != nil || results != 0 {
		t.Fatal("first reconciliation fabricated an origin result", results, err)
	}
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.media_work_claims WHERE task_id=$1", read.TaskID).Scan(&claims); err != nil || claims != 0 {
		t.Fatal("child task fabricated a mutation claim", claims, err)
	}
	if dispatch, err := f.media.ClaimDispatch(f.ctx, read); err == nil || dispatch.Claimed || !reflect.DeepEqual(dispatch.Work, media.Work{}) {
		t.Fatal("read-only recovery acquired provider permission")
	}
	unknown := mediaObserved(read, scheduleNow(t, f.liveTestFixture))
	unknown.Outcome, unknown.ReasonCode = media.OutcomeUnknown, "provider_uncertain"
	if err := f.media.RecordResult(f.ctx, read, unknown); err != nil {
		t.Fatal("read uncertainty must stay provisional", err)
	}
	observed := mediaObserved(read, scheduleNow(t, f.liveTestFixture))
	observed.Reconcile = &media.ReconciliationResult{Search: &media.StreamPage{Assets: []media.StreamAsset{}, Complete: false, ObservedAt: observed.ObservedAt}}
	if err := f.media.RecordResult(f.ctx, read, observed); err != nil {
		t.Fatal("record truthful incomplete search", err)
	}
	var assets int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.media_assets WHERE part_id=$1", work.Encoding.Binding.PartID).Scan(&assets); err != nil || assets != 0 {
		t.Fatal("incomplete search created an asset association", assets, err)
	}
	next, err := f.media.mediaPlanReconciliation(f.ctx, work.TaskID, read.TaskID, intent)
	if err != nil || next.TaskID == read.TaskID || next.MutationOperationID != claimed.MutationOperationID || next.Reconcile == nil || next.Reconcile.UID != nil {
		t.Fatal("confirmed read must create a distinct stable successor without another copy", err)
	}
	if dispatch, err := f.media.ClaimDispatch(f.ctx, claimed); err != nil || dispatch.Claimed {
		t.Fatal("read successor renewed original create permission", err)
	}
}

func TestDisposableMediaReconciliationPrivacyRevokesProbe(t *testing.T) {
	for _, privacy := range []string{"false", "unknown"} {
		t.Run(privacy, func(t *testing.T) {
			f, delivery, probe, probeCapability, resolved, inputHash, presentationHash := mediaProbeTaskFixture(t)
			origin := resolved.Parent.ParentWork
			preparationCapability, err := f.media.mediaAuthorizeProbePreparation(delivery, origin.TaskID)
			if err != nil {
				t.Fatal("original ready preparation prerequisite", err)
			}
			record := mediaProbeDecodeFixture(t, f, probe, resolved, inputHash, presentationHash)
			if _, err := f.media.mediaRetainProbeDecode(delivery, probeCapability, record); err != nil {
				t.Fatal("confirmed probe proof prerequisite", err)
			}
			probeResult := mediaObserved(probe, scheduleNow(t, f.liveTestFixture))
			probeResult.Probe = &record.Evidence
			if err := f.media.RecordResult(delivery, probe, probeResult); err != nil {
				t.Fatal("confirmed ready probe prerequisite", err)
			}
			projection := func() (string, string, string) {
				t.Helper()
				var immutable, head, proof string
				if err := f.owner.QueryRow(f.ctx, `SELECT (to_jsonb(a)-'observation_operation_id'-'probe_operation_id')::text,observation_operation_id,coalesce(probe_operation_id::text,'') FROM app.media_assets a WHERE part_id=$1 AND generation=$2`, origin.Encoding.Binding.PartID, origin.Encoding.Binding.Generation).Scan(&immutable, &head, &proof); err != nil {
					t.Fatal(err)
				}
				return immutable, head, proof
			}
			resultBody := func(task string) []byte {
				t.Helper()
				var body []byte
				if err := f.owner.QueryRow(f.ctx, "SELECT body FROM app.media_work_results WHERE task_id=$1", task).Scan(&body); err != nil {
					t.Fatal(err)
				}
				return body
			}
			immutable, head, proof := projection()
			if head != resolved.Parent.ParentResultOperationID || proof != mediaKey("result", probe.TaskID, nil) {
				t.Fatal("ready observation and probe pointers prerequisite", head, proof)
			}
			originalResult, originalProbe := resultBody(origin.TaskID), resultBody(probe.TaskID)
			var originalClaim []byte
			if err := f.owner.QueryRow(f.ctx, "SELECT claim_body FROM app.media_work_requests WHERE task_id=$1", origin.TaskID).Scan(&originalClaim); err != nil {
				t.Fatal(err)
			}
			intent := mediaReconcileIntentFixture(f, origin)
			uid := resolved.Parent.Asset.UID
			intent.Purpose, intent.UID = "poll_asset", &uid
			poll, err := f.media.mediaPlanReconciliation(f.ctx, origin.TaskID, "", intent)
			if err != nil {
				t.Fatal("known UID poll prerequisite", err)
			}
			asset := mediaAssetObservation(t, f, poll)
			asset.SignedOnly = nil
			if privacy == "false" {
				no := false
				asset.SignedOnly = &no
			}
			negative := mediaObserved(poll, asset.ObservedAt)
			negative.Reconcile = &media.ReconciliationResult{Asset: &asset}
			for _, field := range []string{"uid", "account", "marker", "source_generation", "stream_generation"} {
				changed := asset
				switch field {
				case "uid":
					changed.UID = strings.Repeat("d", 32)
				case "account":
					changed.AccountID = "foreign-account"
				case "marker":
					changed.Marker = strings.Repeat("d", 64)
				case "source_generation":
					changed.Binding.SourceGeneration++
				case "stream_generation":
					changed.Binding.Generation++
				}
				invalid := negative
				invalid.Reconcile = &media.ReconciliationResult{Asset: &changed}
				if err := f.media.RecordResult(f.ctx, poll, invalid); !errors.Is(err, media.ErrValidation) {
					t.Fatal("negative privacy bypassed immutable identity validation", field, err)
				}
			}
			for range 2 {
				if err := f.media.RecordResult(f.ctx, poll, negative); err != nil {
					t.Fatal("retain exact negative privacy and replay", err)
				}
			}
			negativeBody := resultBody(poll.TaskID)
			wantBody, err := mediaResultBody(negative)
			if err != nil || !bytes.Equal(negativeBody, wantBody) {
				t.Fatal("negative observation bytes changed", err)
			}
			gotImmutable, head, proof := projection()
			if gotImmutable != immutable || head != mediaKey("result", poll.TaskID, nil) || proof != "" {
				t.Fatal("negative known-UID observation must advance head and invalidate probe without rebinding", head, proof)
			}
			if err := delivery.Err(); err != nil {
				t.Fatal("live delivery prerequisite for stale-capability controls", err)
			}
			for _, task := range []string{origin.TaskID, poll.TaskID} {
				if got, err := f.media.mediaAuthorizeProbePreparation(delivery, task); err == nil || !reflect.DeepEqual(got, mediaPreparationCapability{}) {
					t.Fatal("stale or nonprivate observation authorized preparation", task, err)
				}
			}
			if err := f.media.mediaRecheckProbePreparation(delivery, preparationCapability); err == nil {
				t.Fatal("old preparation capability survived negative privacy")
			}
			if id, err := f.media.mediaPrepareProbe(delivery, origin.TaskID, resolved.Record); err == nil || id != "" {
				t.Fatal("old preparation replay survived negative privacy", err)
			}
			if err := f.media.mediaRecheckProbe(delivery, probeCapability, probe.Probe.Input); err == nil {
				t.Fatal("old probe capability survived negative privacy")
			}
			if got, err := f.media.mediaResolveProbe(delivery, probeCapability, probe.Probe.Input); err == nil || !reflect.DeepEqual(got, mediaProbeResolved{}) {
				t.Fatal("old probe descriptor resolution survived negative privacy", err)
			}
			successor, err := f.media.mediaPlanReconciliation(f.ctx, origin.TaskID, poll.TaskID, intent)
			if err != nil || successor.TaskID == poll.TaskID || successor.MutationOperationID != origin.MutationOperationID {
				t.Fatal("negative observation stranded the same-UID successor", err)
			}
			ready := mediaAssetObservation(t, f, successor)
			positive := mediaObserved(successor, ready.ObservedAt)
			positive.Reconcile = &media.ReconciliationResult{Asset: &ready}
			for range 2 {
				if err := f.media.RecordResult(f.ctx, successor, positive); err != nil {
					t.Fatal("same-UID signed successor and exact replay", err)
				}
			}
			gotImmutable, head, proof = projection()
			if gotImmutable != immutable || head != mediaKey("result", successor.TaskID, nil) || proof != "" {
				t.Fatal("signed successor rebound identity or revived old probe", head, proof)
			}
			current, err := f.media.mediaAuthorizeProbePreparation(delivery, successor.TaskID)
			if err != nil || current.parent.OriginTaskID != origin.TaskID || current.parent.CopyClaimOperationID != origin.MutationOperationID || !reflect.DeepEqual(current.parent.Asset, ready) {
				t.Fatal("current same-UID readiness did not restore preparation authority", err)
			}
			if err := f.media.mediaRecheckProbePreparation(delivery, preparationCapability); err == nil {
				t.Fatal("new readiness revived old preparation identity")
			}
			if !bytes.Equal(originalResult, resultBody(origin.TaskID)) || !bytes.Equal(originalProbe, resultBody(probe.TaskID)) || !bytes.Equal(negativeBody, resultBody(poll.TaskID)) {
				t.Fatal("privacy recovery rewrote historical result bytes")
			}
			var claim []byte
			if err := f.owner.QueryRow(f.ctx, "SELECT claim_body FROM app.media_work_requests WHERE task_id=$1", origin.TaskID).Scan(&claim); err != nil || !bytes.Equal(claim, originalClaim) {
				t.Fatal("privacy recovery rewrote original claim bytes", err)
			}
			restored, err := f.media.LoadWork(f.ctx, origin.TaskID)
			if err != nil {
				t.Fatal(err)
			}
			if dispatch, err := f.media.ClaimDispatch(f.ctx, restored); err != nil || dispatch.Claimed || !dispatch.Work.Reconciliation {
				t.Fatal("privacy recovery granted another copy dispatch", err)
			}
			var claims, dispatches int
			if err := f.owner.QueryRow(f.ctx, `SELECT (SELECT count(*) FROM app.media_work_claims WHERE task_id IN($1,$2,$3,$4)),(SELECT count(*) FROM app.live_operations WHERE kind='media_dispatch' AND resource_id IN($1,$2,$3,$4))`, origin.TaskID, poll.TaskID, successor.TaskID, probe.TaskID).Scan(&claims, &dispatches); err != nil || claims != 1 || dispatches != 1 {
				t.Fatal("privacy recovery changed original dispatch count", claims, dispatches, err)
			}
		})
	}
}

func TestDisposableMediaReconciliationAdoptionPrivacy(t *testing.T) {
	for _, privacy := range []string{"false", "unknown"} {
		t.Run(privacy, func(t *testing.T) {
			f, origin := mediaEncodingFixture(t)
			origin = mediaClaimWork(t, f, origin)
			intent := mediaReconcileIntentFixture(f, origin)
			search, err := f.media.mediaPlanReconciliation(f.ctx, origin.TaskID, "", intent)
			if err != nil {
				t.Fatal("uncertain-copy search prerequisite", err)
			}
			asset := mediaAssetObservation(t, f, search)
			one := 1
			found := mediaObserved(search, asset.ObservedAt)
			found.Reconcile = &media.ReconciliationResult{Search: &media.StreamPage{Assets: []media.StreamAsset{asset}, Complete: true, Total: &one, ObservedAt: asset.ObservedAt}}
			if err := f.media.RecordResult(f.ctx, search, found); err != nil {
				t.Fatal("confirmed unique discovery prerequisite", err)
			}
			intent.UID = &asset.UID
			read, err := f.media.mediaPlanReconciliation(f.ctx, origin.TaskID, search.TaskID, intent)
			if err != nil {
				t.Fatal("unique candidate readback prerequisite", err)
			}
			asset.ObservedAt = scheduleNow(t, f.liveTestFixture)
			asset.SignedOnly = nil
			if privacy == "false" {
				no := false
				asset.SignedOnly = &no
			}
			negative := mediaObserved(read, asset.ObservedAt)
			negative.Reconcile = &media.ReconciliationResult{Asset: &asset}
			for range 2 {
				if err := f.media.RecordResult(f.ctx, read, negative); err != nil {
					t.Fatal("retain unadoptable observation and exact replay", err)
				}
			}
			var assets int
			if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.media_assets WHERE part_id=$1", origin.Encoding.Binding.PartID).Scan(&assets); err != nil || assets != 0 {
				t.Fatal("false or unknown privacy established first association", assets, err)
			}
			successor, err := f.media.mediaPlanReconciliation(f.ctx, origin.TaskID, read.TaskID, intent)
			if err != nil {
				t.Fatal("unadopted observation stranded a later read", err)
			}
			ready := mediaAssetObservation(t, f, successor)
			positive := mediaObserved(successor, ready.ObservedAt)
			positive.Reconcile = &media.ReconciliationResult{Asset: &ready}
			if err := f.media.RecordResult(f.ctx, successor, positive); err != nil {
				t.Fatal("exact signed successor could not establish first association", err)
			}
			var uid, copyID, initial, head string
			if err := f.owner.QueryRow(f.ctx, "SELECT uid,copy_operation_id,initial_observation_operation_id,observation_operation_id FROM app.media_assets WHERE part_id=$1", origin.Encoding.Binding.PartID).Scan(&uid, &copyID, &initial, &head); err != nil || uid != asset.UID || copyID != origin.MutationOperationID || initial != mediaKey("result", successor.TaskID, nil) || head != initial {
				t.Fatal("first signed association lost original identity", err)
			}
		})
	}
}

func TestDisposableMediaEncodingPreflightCapacity(t *testing.T) {
	f, work := mediaEncodingFixture(t)
	at := scheduleNow(t, f.liveTestFixture)
	observation := mediaCapacityObservation{AccountID: work.Encoding.AccountID, Environment: work.Encoding.Binding.Environment, CopyOperationID: work.MutationOperationID, Resource: "encoding_slots", Limit: 1, Used: 1, Required: 1, ObservedAt: at}
	hold := mediaObserved(work, at)
	hold.Outcome, hold.ReasonCode = media.OutcomeHeld, "capacity_blocked"
	hold.Capacity = &media.CapacityEvidence{AccountID: observation.AccountID, Environment: observation.Environment, CopyOperationID: observation.CopyOperationID, ObservationSHA256: mediaDigest(observation), Resource: observation.Resource, Limit: 1, Used: 1, Required: 1, ObservedAt: at}
	if err := f.media.RecordResult(f.ctx, work, hold); err == nil {
		t.Fatal("unretained numeric digest supplied its own capacity authority")
	}
	receipt, err := f.media.mediaRecordCapacity(f.ctx, work.TaskID, observation)
	if err != nil || receipt == "" {
		t.Fatal("independently retain exact capacity observation", err)
	}
	if err := f.media.RecordResult(f.ctx, work, hold); err != nil {
		t.Fatal("confirmed preflight capacity hold", err)
	}
	if dispatch, err := f.media.ClaimDispatch(f.ctx, work); err == nil || !reflect.DeepEqual(dispatch, media.Dispatch{}) {
		t.Fatal("retained capacity hold allowed the first copy claim", err)
	}
	var claims, results int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.media_work_claims WHERE task_id=$1", work.TaskID).Scan(&claims); err != nil || claims != 0 {
		t.Fatal("preflight hold acquired a create permission", claims, err)
	}
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.media_work_results WHERE task_id=$1", work.TaskID).Scan(&results); err != nil || results != 0 {
		t.Fatal("preflight hold occupied conclusive result", results, err)
	}
	unknown := mediaObserved(work, scheduleNow(t, f.liveTestFixture))
	unknown.Outcome, unknown.ReasonCode = media.OutcomeUnknown, "provider_uncertain"
	if err := f.media.RecordResult(f.ctx, work, unknown); err == nil {
		t.Fatal("unknown preclaim outcome asserted an attempted copy")
	}
}

func TestMediaCapacityAdmissionBounds(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		limit, used, required int64
		want                  bool
	}{
		{"exact_fit", 10, 7, 3, true},
		{"large_exact_fit", math.MaxInt64, math.MaxInt64 - 1, 1, true},
		{"all_unused", math.MaxInt64, 0, math.MaxInt64, true},
		{"full", 10, 10, 1, false},
		{"over_limit", 10, 11, 1, false},
		{"addition_would_overflow", math.MaxInt64, math.MaxInt64 - 1, 2, false},
		{"zero_limit", 0, 0, 1, false},
		{"negative_used", 1, -1, 1, false},
		{"zero_requirement", 1, 0, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := mediaAvailableCapacity(mediaCapacityObservation{Limit: tc.limit, Used: tc.used, Required: tc.required}); got != tc.want {
				t.Fatalf("numeric availability = %v, want %v", got, tc.want)
			}
		})
	}
	observed := time.Date(2026, 11, 18, 1, 2, 3, 4, time.UTC)
	for _, tc := range []struct {
		name string
		age  time.Duration
		want bool
	}{
		{"same_instant", 0, true},
		{"exact_thirty_seconds", 30 * time.Second, true},
		{"one_nanosecond_expired", 30*time.Second + time.Nanosecond, false},
		{"future", -time.Nanosecond, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := mediaCapacityFresh(observed, observed.Add(tc.age)); got != tc.want {
				t.Fatalf("assessment freshness = %v, want %v", got, tc.want)
			}
		})
	}
}

func mediaCapacityHeldResult(work media.Work, observation mediaCapacityObservation) media.Result {
	r := mediaObserved(work, observation.ObservedAt)
	r.Outcome, r.ReasonCode = media.OutcomeHeld, "capacity_blocked"
	r.Capacity = &media.CapacityEvidence{AccountID: observation.AccountID, Environment: observation.Environment, CopyOperationID: observation.CopyOperationID,
		ObservationSHA256: mediaDigest(observation), Resource: observation.Resource, Limit: observation.Limit, Used: observation.Used, Required: observation.Required, ObservedAt: observation.ObservedAt}
	return r
}

func mediaRetainCapacityHold(t *testing.T, f mediaTestFixture, ctx context.Context, work media.Work, observation mediaCapacityObservation) {
	t.Helper()
	if id, err := f.media.mediaRecordCapacity(ctx, work.TaskID, observation); err != nil || id != mediaKey("capacity", work.TaskID, observation) {
		t.Fatal("independently confirmed blocked observation", err)
	}
	if err := f.media.RecordResult(ctx, work, mediaCapacityHeldResult(work, observation)); err != nil {
		t.Fatal("retain exact blocked resource", err)
	}
}

func mediaCapacityFixture(t *testing.T, resources ...string) (mediaTestFixture, media.Work, context.Context, context.CancelFunc, []mediaCapacityObservation) {
	t.Helper()
	f, work := mediaEncodingFixture(t)
	ctx, cancel, _ := mediaProbeDeliveryFixture(t, f, work)
	var blocked []mediaCapacityObservation
	for _, resource := range resources {
		required := int64(1)
		if resource == "storage_bytes" {
			required = work.Encoding.Source.Receipt.Size
		}
		o := mediaCapacityObservation{AccountID: work.Encoding.AccountID, Environment: work.Encoding.Binding.Environment, CopyOperationID: work.MutationOperationID,
			Resource: resource, Limit: required, Used: required, Required: required, ObservedAt: scheduleNow(t, f.liveTestFixture)}
		mediaRetainCapacityHold(t, f, ctx, work, o)
		blocked = append(blocked, o)
	}
	return f, work, ctx, cancel, blocked
}

func mediaAvailableAssessment(t *testing.T, f mediaTestFixture, blocked mediaCapacityObservation) mediaCapacityObservation {
	t.Helper()
	o := blocked
	o.Limit, o.Used = blocked.Required, 0
	o.ObservedAt = scheduleNow(t, f.liveTestFixture)
	if !o.ObservedAt.After(blocked.ObservedAt) {
		t.Fatal("available fixture must have a later actual observation")
	}
	return o
}

func mediaAssertNoCapacityClaim(t *testing.T, f mediaTestFixture, ctx context.Context, work media.Work) {
	t.Helper()
	if got, err := f.media.ClaimDispatch(ctx, work); err == nil || !reflect.DeepEqual(got, media.Dispatch{}) {
		t.Fatal("incomplete capacity evidence released a first claim", err)
	}
	var count int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.media_work_claims WHERE task_id=$1", work.TaskID).Scan(&count); err != nil || count != 0 {
		t.Fatal("denied preflight persisted a mutation claim", count, err)
	}
}

func TestDisposableMediaCapacityAssessment(t *testing.T) {
	f, work, ctx, _, blocked := mediaCapacityFixture(t, "encoding_slots")
	o := mediaAvailableAssessment(t, f, blocked[0])
	for _, change := range []struct {
		name string
		fn   func(*mediaCapacityObservation)
	}{
		{"foreign_account", func(o *mediaCapacityObservation) { o.AccountID = "foreign-account" }},
		{"foreign_copy", func(o *mediaCapacityObservation) { o.CopyOperationID = uuid.NewString() }},
		{"foreign_environment", func(o *mediaCapacityObservation) { o.Environment = "foreign" }},
		{"unknown_resource", func(o *mediaCapacityObservation) { o.Resource = "requests" }},
		{"changed_requirement", func(o *mediaCapacityObservation) { o.Required, o.Limit = 2, 2 }},
		{"future", func(o *mediaCapacityObservation) { o.ObservedAt = o.ObservedAt.Add(time.Hour) }},
	} {
		t.Run(change.name, func(t *testing.T) {
			bad := o
			change.fn(&bad)
			if id, err := f.media.mediaRecordCapacity(ctx, work.TaskID, bad); err == nil || id != "" {
				t.Fatal("invalid capacity assessment retained", err)
			}
		})
	}
	var before int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_operations").Scan(&before); err != nil {
		t.Fatal(err)
	}
	id, err := f.media.mediaRecordCapacity(ctx, work.TaskID, o)
	if err != nil || id != mediaKey("capacity", work.TaskID, o) {
		t.Fatal("exact-fit available assessment must be independently retained", err)
	}
	if replay, err := f.media.mediaRecordCapacity(ctx, work.TaskID, o); err != nil || replay != id {
		t.Fatal("assessment replay changed identity", err)
	}
	var after int
	var body []byte
	var at time.Time
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_operations").Scan(&after); err != nil || after != before+1 {
		t.Fatal("assessment replay created an extra operation", before, after, err)
	}
	if err := f.owner.QueryRow(f.ctx, "SELECT body,observed_at FROM app.media_source_progress WHERE task_id=$1 AND receipt_operation_id=$2", work.TaskID, id).Scan(&body, &at); err != nil || !bytes.Equal(body, scheduleJSON(o)) || !at.Equal(o.ObservedAt.Truncate(time.Microsecond)) {
		t.Fatal("confirmation changed assessment bytes or observed time", err)
	}
	var claims, results int
	if err := f.owner.QueryRow(f.ctx, "SELECT (SELECT count(*) FROM app.media_work_claims WHERE task_id=$1),(SELECT count(*) FROM app.media_work_results WHERE task_id=$1)", work.TaskID).Scan(&claims, &results); err != nil || claims != 0 || results != 0 {
		t.Fatal("assessment consumed a claim or conclusive result", claims, results, err)
	}
}

func TestDisposableMediaCapacityClearing(t *testing.T) {
	f, work, ctx, _, blocked := mediaCapacityFixture(t, "encoding_slots", "storage_bytes")
	first := mediaAvailableAssessment(t, f, blocked[0])
	if _, err := f.media.mediaRecordCapacity(ctx, work.TaskID, first); err != nil {
		t.Fatal("first available resource", err)
	}
	mediaAssertNoCapacityClaim(t, f, ctx, work)
	equal := mediaAvailableAssessment(t, f, blocked[1])
	equal.ObservedAt = blocked[1].ObservedAt
	if _, err := f.media.mediaRecordCapacity(ctx, work.TaskID, equal); err != nil {
		t.Fatal("retain equal-time assessment without granting permission", err)
	}
	mediaAssertNoCapacityClaim(t, f, ctx, work)
	second := mediaAvailableAssessment(t, f, blocked[1])
	if _, err := f.media.mediaRecordCapacity(ctx, work.TaskID, second); err != nil {
		t.Fatal("second independently available resource", err)
	}
	mediaAssertNoCapacityClaim(t, f, f.ctx, work)
	dispatch, err := f.media.ClaimDispatch(ctx, work)
	if err != nil || !dispatch.Claimed || !dispatch.Work.Dispatched || dispatch.Work.MutationOperationID != work.MutationOperationID {
		t.Fatal("complete fresh assessment set did not release the original first permission", err)
	}
	var original []byte
	if err := f.owner.QueryRow(f.ctx, "SELECT claim_body FROM app.media_work_requests WHERE task_id=$1", work.TaskID).Scan(&original); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		got, err := f.media.ClaimDispatch(ctx, work)
		if err != nil || got.Claimed || !got.Work.Reconciliation {
			t.Fatal("cleared capacity created a second permission", err)
		}
	}
	var current []byte
	if err := f.owner.QueryRow(f.ctx, "SELECT claim_body FROM app.media_work_requests WHERE task_id=$1", work.TaskID).Scan(&current); err != nil || !bytes.Equal(current, original) {
		t.Fatal("capacity replay replaced frozen claim joins", err)
	}
}

func TestDisposableMediaCapacityTiedContradiction(t *testing.T) {
	f, work, ctx, _, blocked := mediaCapacityFixture(t, "encoding_slots")
	contradiction := blocked[0]
	contradiction.Limit, contradiction.Used = 2, 2
	mediaRetainCapacityHold(t, f, ctx, work, contradiction)
	available := mediaAvailableAssessment(t, f, contradiction)
	if _, err := f.media.mediaRecordCapacity(ctx, work.TaskID, available); err != nil {
		t.Fatal("available receipt control", err)
	}
	if got, err := f.media.ClaimDispatch(ctx, work); err == nil || !reflect.DeepEqual(got, media.Dispatch{}) {
		t.Fatal("contradictory equal-time holds released dispatch", err)
	}
	var claims int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.media_work_claims WHERE task_id=$1", work.TaskID).Scan(&claims); err != nil || claims != 0 {
		t.Fatal("contradiction persisted a claim", claims, err)
	}
}

func TestDisposableMediaCapacityPendingRecovery(t *testing.T) {
	for _, phase := range []string{"intent", "applied"} {
		t.Run(phase, func(t *testing.T) {
			f, work, ctx, _, blocked := mediaCapacityFixture(t, "encoding_slots")
			o := mediaAvailableAssessment(t, f, blocked[0])
			f.journal.fail = phase
			if id, err := f.media.mediaRecordCapacity(ctx, work.TaskID, o); !errors.Is(err, media.ErrPending) || id != "" {
				t.Fatal("unconfirmed assessment escaped", err)
			}
			f.journal.fail = ""
			if id, err := f.media.mediaRecordCapacity(ctx, work.TaskID, o); err != nil || id != mediaKey("capacity", work.TaskID, o) {
				t.Fatal("exact pending assessment recovery", err)
			}
			f.journal.fail = phase
			if got, err := f.media.ClaimDispatch(ctx, work); !errors.Is(err, media.ErrPending) || !reflect.DeepEqual(got, media.Dispatch{}) {
				t.Fatal("pending claim released permission", err)
			}
			var original []byte
			if err := f.owner.QueryRow(f.ctx, "SELECT claim_body FROM app.media_work_requests WHERE task_id=$1", work.TaskID).Scan(&original); err != nil || len(original) == 0 {
				t.Fatal("pending claim candidate not retained", err)
			}
			f.journal.fail = ""
			if got, err := f.media.ClaimDispatch(ctx, work); err != nil || got.Claimed || !got.Work.Reconciliation {
				t.Fatal("restored capacity claim redispatched", err)
			}
			var current []byte
			if err := f.owner.QueryRow(f.ctx, "SELECT claim_body FROM app.media_work_requests WHERE task_id=$1", work.TaskID).Scan(&current); err != nil || !bytes.Equal(original, current) {
				t.Fatal("pending recovery replaced assessment joins", err)
			}
		})
	}
}

func TestDisposableMediaCapacityConfirmationFence(t *testing.T) {
	for _, change := range []string{"exact_hold_replay", "new_hold", "late_older_hold", "new_resource", "assessment_expires", "delivery_superseded", "cancellation"} {
		t.Run(change, func(t *testing.T) {
			f, work, ctx, cancel, blocked := mediaCapacityFixture(t, "encoding_slots")
			available := mediaAvailableAssessment(t, f, blocked[0])
			if _, err := f.media.mediaRecordCapacity(ctx, work.TaskID, available); err != nil {
				t.Fatal("confirmed assessment prerequisite", err)
			}
			if change == "assessment_expires" {
				cancel()
				mediaCapacityWaitUntil(t, f.ctx, available.ObservedAt.Add(22*time.Second))
				ctx, cancel, _ = mediaProbeDeliveryFixture(t, f, work)
			}
			entered, release := make(chan struct{}), make(chan struct{})
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			var observed atomic.Bool
			f.journal.mu.Lock()
			f.journal.verify = func() {
				if observed.Load() {
					return
				}
				var state string
				if err := f.owner.QueryRow(f.ctx, "SELECT state FROM app.live_operations WHERE id=$1", work.MutationOperationID).Scan(&state); err == nil && state == "confirmed" && observed.CompareAndSwap(false, true) {
					close(entered)
					<-release
				}
			}
			f.journal.mu.Unlock()
			type answer struct {
				dispatch media.Dispatch
				err      error
			}
			done := make(chan answer, 1)
			finished := make(chan struct{})
			go func() {
				defer close(finished)
				dispatch, err := f.media.ClaimDispatch(ctx, work)
				done <- answer{dispatch, err}
			}()
			defer func() {
				unblock()
				cancel()
				select {
				case <-finished:
				case <-time.After(5 * time.Second):
					t.Error("claim goroutine survived fixture cancellation")
				}
			}()
			select {
			case <-entered:
			case result := <-done:
				t.Fatal("claim did not reach postconfirmation fence", result.err)
			case <-ctx.Done():
				t.Fatal("confirmation fence not observed", ctx.Err())
			}
			switch change {
			case "exact_hold_replay":
				if err := f.media.RecordResult(ctx, work, mediaCapacityHeldResult(work, blocked[0])); err != nil {
					t.Fatal("exact historical hold replay", err)
				}
			case "new_hold", "late_older_hold", "new_resource":
				o := blocked[0]
				o.ObservedAt = scheduleNow(t, f.liveTestFixture)
				if change == "late_older_hold" {
					o.ObservedAt = blocked[0].ObservedAt
					o.Limit, o.Used = 2, 2
				}
				if change == "new_resource" {
					o.Resource = "storage_bytes"
					o.Required = work.Encoding.Source.Receipt.Size
					o.Limit, o.Used = o.Required, o.Required
				}
				mediaRetainCapacityHold(t, f, ctx, work, o)
			case "delivery_superseded":
				if _, err := f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET read_ct=read_ct+1 WHERE message->>'operation_key'=$1", work.ClassID); err != nil {
					t.Fatal(err)
				}
			case "assessment_expires":
				mediaCapacityWaitUntil(t, ctx, available.ObservedAt.Add(30*time.Second+time.Millisecond))
			case "cancellation":
				cancel()
			}
			unblock()
			result := <-done
			if change == "exact_hold_replay" {
				if result.err != nil || !result.dispatch.Claimed {
					t.Fatal("exact hold replay became a new capacity hold", result.err)
				}
			} else if result.err == nil || !reflect.DeepEqual(result.dispatch, media.Dispatch{}) {
				t.Fatal("changed postconfirmation proof released permission", result.err)
			}
			var claims int
			if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.media_work_claims WHERE task_id=$1", work.TaskID).Scan(&claims); err != nil || claims != 1 {
				t.Fatal("postconfirmation failure erased or multiplied the claim", claims, err)
			}
		})
	}
}

func mediaCapacityWaitUntil(t *testing.T, ctx context.Context, at time.Time) {
	t.Helper()
	timer := time.NewTimer(time.Until(at))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		t.Fatal("fixture delivery expired before the capacity boundary", ctx.Err())
	}
}

func TestDisposableMediaCapacityConcurrentClaims(t *testing.T) {
	f, work, ctx, cancel, blocked := mediaCapacityFixture(t, "encoding_slots")
	available := mediaAvailableAssessment(t, f, blocked[0])
	if _, err := f.media.mediaRecordCapacity(ctx, work.TaskID, available); err != nil {
		t.Fatal("confirmed assessment prerequisite", err)
	}
	type answer struct {
		dispatch media.Dispatch
		err      error
	}
	start, done := make(chan struct{}), make(chan answer, 2)
	var workers sync.WaitGroup
	for range 2 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			dispatch, err := f.media.ClaimDispatch(ctx, work)
			done <- answer{dispatch, err}
		}()
	}
	close(start)
	defer func() {
		cancel()
		workers.Wait()
	}()
	permissions := 0
	for range 2 {
		select {
		case result := <-done:
			if result.err != nil && !reflect.DeepEqual(result.dispatch, media.Dispatch{}) {
				t.Fatal("failed claim leaked provider permission", result.err)
			}
			if result.dispatch.Claimed {
				permissions++
			}
		case <-ctx.Done():
			t.Fatal("concurrent claims did not finish", ctx.Err())
		}
	}
	if permissions > 1 {
		t.Fatal("concurrent capacity checks returned multiple create permissions", permissions)
	}
	if restored, err := f.media.ClaimDispatch(ctx, work); err != nil || restored.Claimed || !restored.Work.Reconciliation {
		t.Fatal("concurrent candidate recovery granted another create", err)
	}
	var claims int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.media_work_claims WHERE task_id=$1", work.TaskID).Scan(&claims); err != nil || claims != 1 {
		t.Fatal("concurrent claim identities diverged", claims, err)
	}
}

func mediaDiscoveryFixture(t *testing.T, size int64) (mediaTestFixture, media.ObjectSpec) {
	t.Helper()
	f := newMediaTestFixture(t)
	if err := f.media.mediaPlanWork(f.ctx, f.work, f.receipt); err != nil {
		t.Fatal("confirmed discovery plan", err)
	}
	now := scheduleNow(t, f.liveTestFixture)
	d := f.work.Discovery
	file := live.RecordingFile{Source: live.RecordingIdentity{AccountID: d.AccountID, OwnerID: d.OwnerID, MeetingID: d.MeetingID, OccurrenceID: d.OccurrenceID, FileID: "synthetic-file"}, Layout: d.LayoutPolicy, Type: "MP4", Status: "completed", StartsAt: d.Window.From.Add(time.Hour), EndsAt: d.Window.From.Add(time.Hour + 10*time.Minute), Size: size, ObservedAt: now}
	total := 1
	result := mediaObserved(f.work, now)
	result.Discovery = &live.RecordingPage{Files: []live.RecordingFile{file}, Total: &total, Terminal: true, ObservedAt: now}
	if err := f.media.RecordResult(f.ctx, f.work, result); err != nil {
		t.Fatal("record independent discovery", err)
	}
	key, err := media.SourceKey("local", file.Source)
	if err != nil {
		t.Fatal(err)
	}
	object := media.ObjectSpec{Environment: "local", SourceKey: key, Bucket: "synthetic-media", Key: "media/sources/local/" + key + "/1", Source: file.Source, SourceValidator: "synthetic-version-v1", Generation: 1, Size: size}
	return f, object
}

func mediaTransferFixture(t *testing.T, size int64) (mediaTestFixture, media.Work) {
	t.Helper()
	f, object := mediaDiscoveryFixture(t, size)
	work, err := f.media.mediaPlanTransfer(f.ctx, f.work.TaskID, object)
	if err != nil || work.Stage != media.StageTransfer || work.Transfer == nil || work.Transfer.Step != media.TransferBegin || work.Transfer.Object != object || work.Dispatched {
		t.Fatal("derive transfer plan", err)
	}
	return f, work
}

func mediaClaimWork(t *testing.T, f mediaTestFixture, work media.Work) media.Work {
	t.Helper()
	dispatch, err := f.media.ClaimDispatch(f.ctx, work)
	if err != nil || !dispatch.Claimed || !dispatch.Work.Dispatched || dispatch.Work.Reconciliation || media.ValidateDispatch(work, dispatch, scheduleNow(t, f.liveTestFixture)) != nil {
		t.Fatal("one confirmed write permission", dispatch.Claimed, err)
	}
	return dispatch.Work
}

func mediaCompleteStep(t *testing.T, f mediaTestFixture, work media.Work) media.Result {
	t.Helper()
	now := scheduleNow(t, f.liveTestFixture)
	w := work.Transfer
	checkpoint := media.TransferCheckpoint{TaskID: work.TaskID, OperationID: work.OperationID, Object: w.Object, Step: w.Step, ObservedAt: now}
	if w.Upload == nil {
		checkpoint.Upload = media.UploadCheckpoint{Object: w.Object, UploadID: "synthetic-upload", Generation: w.Object.Generation}
	} else {
		checkpoint.Upload = *w.Upload
	}
	switch w.Step {
	case media.TransferParts:
		for n := w.Batch.FirstPart; n <= w.Batch.LastPart; n++ {
			offset := int64(n-1) * media.TransferPartBytes
			checkpoint.Parts = append(checkpoint.Parts, media.PartReceipt{Number: n, Offset: offset, Size: min(media.TransferPartBytes, w.Object.Size-offset), SHA256: strings.Repeat("a", 64), ETag: "synthetic-part"})
		}
		all := append(append([]media.PartReceipt{}, w.RetainedParts...), checkpoint.Parts...)
		checkpoint.PrefixSHA256, _ = media.PartPrefixDigest(w.Object, all)
	case media.TransferComplete:
		checkpoint.Completed = &media.ObjectReceipt{Object: w.Object, Version: "synthetic-object-v1", ETag: "synthetic-object", Size: w.Object.Size, ObservedAt: now}
		checkpoint.ManifestSHA256, _ = media.PartManifestDigest(w.Object, w.RetainedParts)
	}
	result := mediaObserved(work, now)
	result.Transfer = &checkpoint
	if err := media.ValidateResult(work, result, now); err != nil {
		t.Fatal("synthetic transfer result shape", err)
	}
	return result
}

func mediaBatchFixture(t *testing.T, size int64) (mediaTestFixture, media.Work) {
	t.Helper()
	f, begin := mediaTransferFixture(t, size)
	begin = mediaClaimWork(t, f, begin)
	if err := f.media.RecordResult(f.ctx, begin, mediaCompleteStep(t, f, begin)); err != nil {
		t.Fatal("record begin", err)
	}
	batch, err := f.media.mediaPlanSuccessor(f.ctx, begin.TaskID)
	if err != nil || batch.Transfer == nil || batch.Transfer.Step != media.TransferParts || batch.OperationID != begin.OperationID || batch.TaskID == begin.TaskID || batch.MutationOperationID == begin.MutationOperationID {
		t.Fatal("shared plan distinct batch", err)
	}
	return f, batch
}

func mediaStepFixture(t *testing.T, step media.TransferStep) (mediaTestFixture, media.Work) {
	t.Helper()
	f, work := mediaTransferFixture(t, 1024)
	for work.Transfer.Step != step {
		work = mediaClaimWork(t, f, work)
		if err := f.media.RecordResult(f.ctx, work, mediaCompleteStep(t, f, work)); err != nil {
			t.Fatal("confirmed predecessor", err)
		}
		next, err := f.media.mediaPlanSuccessor(f.ctx, work.TaskID)
		if err != nil || next.Transfer == nil {
			t.Fatal("transfer successor", err)
		}
		work = next
	}
	return f, work
}

func TestDisposableMediaTransferOutcome(t *testing.T) {
	for _, step := range []media.TransferStep{media.TransferBegin, media.TransferComplete} {
		t.Run(string(step), func(t *testing.T) {
			f, work := mediaStepFixture(t, step)
			unknown := mediaObserved(work, scheduleNow(t, f.liveTestFixture))
			unknown.Outcome, unknown.ReasonCode = media.OutcomeUnknown, "provider_uncertain"
			if err := f.media.RecordResult(f.ctx, work, unknown); !errors.Is(err, media.ErrRecovery) {
				t.Fatal("unclaimed observation", err)
			}
			preclaim := unknown.ObservedAt
			work = mediaClaimWork(t, f, work)
			var originalClaim []byte
			var resultID string
			if err := f.owner.QueryRow(f.ctx, "SELECT claim_body,result_operation_id FROM app.media_work_requests WHERE task_id=$1", work.TaskID).Scan(&originalClaim, &resultID); err != nil {
				t.Fatal(err)
			}
			for _, at := range []time.Time{preclaim, scheduleNow(t, f.liveTestFixture).Add(time.Hour)} {
				unknown.ObservedAt = at
				if err := f.media.RecordResult(f.ctx, work, unknown); !errors.Is(err, media.ErrValidation) {
					t.Fatal("invalid observation time", err)
				}
			}
			var diagnostics [][]byte
			for _, outcome := range []media.Outcome{media.OutcomeUnknown, media.OutcomeHeld} {
				unknown.Outcome, unknown.ObservedAt = outcome, scheduleNow(t, f.liveTestFixture)
				for range 2 {
					if err := f.media.RecordResult(f.ctx, work, unknown); err != nil {
						t.Fatal("retain provisional observation", err)
					}
				}
				body, _ := mediaResultBody(unknown)
				diagnostics = append(diagnostics, body)
			}
			var observations, operations int
			if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.media_source_progress WHERE task_id=$1", work.TaskID).Scan(&observations); err != nil || observations != 2 {
				t.Fatal("provisional replay", observations, err)
			}
			if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_operations WHERE id=$1", resultID).Scan(&operations); err != nil || operations != 0 {
				t.Fatal("diagnostic consumed result key", operations, err)
			}
			if next, err := f.media.mediaPlanSuccessor(f.ctx, work.TaskID); err == nil || !reflect.DeepEqual(next, media.Work{}) {
				t.Fatal("uncertainty advanced transfer")
			}
			fresh, err := f.media.LoadWork(f.ctx, work.TaskID)
			if err != nil || !fresh.Reconciliation || !fresh.Dispatched {
				t.Fatal("original claim missing", err)
			}
			if d, err := f.media.ClaimDispatch(f.ctx, fresh); err != nil || d.Claimed || !d.Work.Reconciliation {
				t.Fatal("uncertainty repeated mutation permission", err)
			}
			result := mediaCompleteStep(t, f, fresh)
			bad := result
			checkpoint := *result.Transfer
			bad.Transfer = &checkpoint
			if step == media.TransferBegin {
				checkpoint.Upload.UploadID = ""
			} else {
				checkpoint.Completed = nil
			}
			if err := f.media.RecordResult(f.ctx, fresh, bad); !errors.Is(err, media.ErrValidation) {
				t.Fatal("absent completion evidence accepted", err)
			}
			if step == media.TransferComplete {
				for _, defect := range []string{"foreign_object", "preclaim_receipt", "future_receipt", "wrong_manifest"} {
					checkpoint = *result.Transfer
					receipt := *checkpoint.Completed
					checkpoint.Completed = &receipt
					switch defect {
					case "foreign_object":
						receipt.Object.Generation++
					case "preclaim_receipt":
						receipt.ObservedAt = preclaim
					case "future_receipt":
						receipt.ObservedAt = result.ObservedAt.Add(time.Hour)
					case "wrong_manifest":
						checkpoint.ManifestSHA256 = strings.Repeat("b", 64)
					}
					if err := f.media.RecordResult(f.ctx, fresh, bad); !errors.Is(err, media.ErrValidation) {
						t.Fatal(defect, err)
					}
				}
			}
			var wg sync.WaitGroup
			results := make(chan error, 3)
			for range 3 {
				wg.Go(func() { results <- f.media.RecordResult(f.ctx, fresh, result) })
			}
			wg.Wait()
			close(results)
			for err := range results {
				if err != nil && !errors.Is(err, media.ErrRecovery) {
					t.Fatal("concurrent conclusive reconciliation", err)
				}
			}
			if err := f.media.RecordResult(f.ctx, fresh, result); err != nil {
				t.Fatal("exact conclusive replay", err)
			}
			changed := result
			changed.ObservedAt = scheduleNow(t, f.liveTestFixture)
			if err := f.media.RecordResult(f.ctx, fresh, changed); !errors.Is(err, media.ErrConflict) {
				t.Fatal("changed conclusive time", err)
			}
			unknown.ObservedAt = scheduleNow(t, f.liveTestFixture)
			if err := f.media.RecordResult(f.ctx, fresh, unknown); err != nil {
				t.Fatal("late diagnostic", err)
			}
			var claim, retained []byte
			if err := f.owner.QueryRow(f.ctx, "SELECT claim_body,result_body FROM app.media_work_requests WHERE task_id=$1", work.TaskID).Scan(&claim, &retained); err != nil || !bytes.Equal(claim, originalClaim) {
				t.Fatal("original claim changed", err)
			}
			want, _ := mediaResultBody(result)
			if !bytes.Equal(retained, want) {
				t.Fatal("late observation replaced conclusive evidence")
			}
			for _, body := range diagnostics {
				if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.media_source_progress WHERE task_id=$1 AND body=$2", work.TaskID, body).Scan(&observations); err != nil || observations != 1 {
					t.Fatal("historical diagnostic bytes changed", observations, err)
				}
			}
			if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.media_work_claims WHERE task_id=$1", work.TaskID).Scan(&operations); err != nil || operations != 1 {
				t.Fatal("claim identity changed", operations, err)
			}
			if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.media_work_results WHERE task_id=$1", work.TaskID).Scan(&operations); err != nil || operations != 1 {
				t.Fatal("multiple conclusive results", operations, err)
			}
			next, err := f.media.mediaPlanSuccessor(f.ctx, work.TaskID)
			if err != nil {
				t.Fatal("confirmed successor", err)
			}
			if step == media.TransferComplete {
				if source, err := f.media.mediaSourceVerified(f.ctx, next.TaskID); err == nil || !reflect.DeepEqual(source, media.SourceObject{}) {
					t.Fatal("completion bypassed byte verification")
				}
			}
		})
	}
}

func TestDisposableMediaTransferRecovery(t *testing.T) {
	for _, step := range []media.TransferStep{media.TransferBegin, media.TransferComplete} {
		for _, phase := range []string{"intent", "applied"} {
			t.Run(string(step)+"_"+phase, func(t *testing.T) {
				f, work := mediaStepFixture(t, step)
				work = mediaClaimWork(t, f, work)
				result := mediaCompleteStep(t, f, work)
				f.journal.fail = phase
				if err := f.media.RecordResult(f.ctx, work, result); !errors.Is(err, media.ErrPending) {
					t.Fatal("pending conclusive result", err)
				}
				var retained []byte
				if err := f.owner.QueryRow(f.ctx, "SELECT result_body FROM app.media_work_requests WHERE task_id=$1", work.TaskID).Scan(&retained); err != nil {
					t.Fatal(err)
				}
				want, _ := mediaResultBody(result)
				if !bytes.Equal(retained, want) {
					t.Fatal("prepared evidence changed")
				}
				if next, err := f.media.mediaPlanSuccessor(f.ctx, work.TaskID); err == nil || !reflect.DeepEqual(next, media.Work{}) {
					t.Fatal("pending result advanced")
				}
				f.journal.fail = ""
				changed := result
				changed.ObservedAt = scheduleNow(t, f.liveTestFixture)
				if err := f.media.RecordResult(f.ctx, work, changed); !errors.Is(err, media.ErrConflict) {
					t.Fatal("recovery replaced prepared observation", err)
				}
				if err := f.media.RecordResult(f.ctx, work, result); err != nil {
					t.Fatal("exact historical recovery", err)
				}
				if d, err := f.media.ClaimDispatch(f.ctx, work); err != nil || d.Claimed || !d.Work.Reconciliation {
					t.Fatal("recovery granted another mutation", err)
				}
				if next, err := f.media.mediaPlanSuccessor(f.ctx, work.TaskID); err != nil || next.TaskID == work.TaskID {
					t.Fatal("confirmed recovery did not advance", err)
				}
			})
		}
	}
}

func TestDisposableMediaTransferRejected(t *testing.T) {
	for _, step := range []media.TransferStep{media.TransferBegin, media.TransferParts, media.TransferComplete} {
		t.Run(string(step), func(t *testing.T) {
			f, work := mediaStepFixture(t, step)
			work = mediaClaimWork(t, f, work)
			var before int
			if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_operations").Scan(&before); err != nil {
				t.Fatal(err)
			}
			rejected := mediaObserved(work, scheduleNow(t, f.liveTestFixture))
			rejected.Outcome, rejected.ReasonCode = media.OutcomeRejected, "provider_rejected"
			if err := f.media.RecordResult(f.ctx, work, rejected); !errors.Is(err, media.ErrValidation) {
				t.Fatal("rejected outcome persisted", err)
			}
			var after, results, progress int
			var candidate []byte
			if err := f.owner.QueryRow(f.ctx, "SELECT (SELECT count(*) FROM app.live_operations),(SELECT count(*) FROM app.media_work_results WHERE task_id=$1),(SELECT count(*) FROM app.media_source_progress WHERE task_id=$1),result_body FROM app.media_work_requests WHERE task_id=$1", work.TaskID).Scan(&after, &results, &progress, &candidate); err != nil || after != before || results != 0 || progress != 0 || len(candidate) != 0 {
				t.Fatal("rejection consumed persistence", err)
			}
			if next, err := f.media.mediaPlanSuccessor(f.ctx, work.TaskID); err == nil || !reflect.DeepEqual(next, media.Work{}) {
				t.Fatal("rejection advanced transfer")
			}
		})
	}
}

func TestDisposableMediaCurrentWait(t *testing.T) {
	for _, cancelDuringWait := range []bool{false, true} {
		name := "unchanged"
		if cancelDuringWait {
			name = "canceled"
		}
		t.Run(name, func(t *testing.T) {
			f, work := mediaTransferFixture(t, 1024)
			lock, err := f.owner.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			var batch string
			if err := lock.QueryRow(f.ctx, "SELECT batch_id FROM app.media_retention_batches WHERE batch_id=$1 FOR UPDATE", work.BatchID).Scan(&batch); err != nil {
				_ = lock.Rollback(context.Background())
				t.Fatal(err)
			}
			type outcome struct {
				dispatch media.Dispatch
				err      error
			}
			ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
			done := make(chan outcome, 1)
			joined := false
			defer func() {
				cancel()
				_ = lock.Rollback(context.Background())
				if !joined {
					<-done
				}
			}()
			go func() { d, e := f.media.ClaimDispatch(ctx, work); done <- outcome{d, e} }()
			deadline := time.Now().Add(3 * time.Second)
			for {
				select {
				case got := <-done:
					joined = true
					t.Fatal("claim did not wait on shared batch anchor", got.err)
				default:
				}
				var waiting bool
				if err := lock.QueryRow(f.ctx, "SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE pg_backend_pid()=ANY(pg_blocking_pids(pid)))").Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("shared anchor wait not observed")
				}
				time.Sleep(5 * time.Millisecond)
			}
			var waitedAt time.Time
			if err := lock.QueryRow(f.ctx, "SELECT clock_timestamp()").Scan(&waitedAt); err != nil {
				t.Fatal(err)
			}
			if cancelDuringWait {
				cancel()
			}
			if err := lock.Commit(f.ctx); err != nil {
				t.Fatal(err)
			}
			got := <-done
			joined = true
			if cancelDuringWait {
				if !errors.Is(got.err, context.Canceled) || !reflect.DeepEqual(got.dispatch, media.Dispatch{}) {
					t.Fatal("canceled waiter obtained permission", got.err)
				}
			} else if got.err != nil || !got.dispatch.Claimed || got.dispatch.Work.CheckedAt.Before(waitedAt) {
				t.Fatal("unchanged waiter lacked fresh permission", got.err)
			}
			var count int
			if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.media_work_claims WHERE task_id=$1", work.TaskID).Scan(&count); err != nil || cancelDuringWait && count != 0 || !cancelDuringWait && count != 1 {
				t.Fatal("wait changed dispatch count", count, err)
			}
		})
	}
}

func TestDisposableMediaDispatch(t *testing.T) {
	t.Run("concurrent_once_and_replay_never_wins", func(t *testing.T) {
		f, work := mediaTransferFixture(t, media.TransferPartBytes+1)
		var wg sync.WaitGroup
		results := make(chan media.Dispatch, 4)
		errorsSeen := make(chan error, 4)
		for range 4 {
			wg.Go(func() {
				d, err := f.media.ClaimDispatch(f.ctx, work)
				results <- d
				errorsSeen <- err
			})
		}
		wg.Wait()
		close(results)
		close(errorsSeen)
		winners := 0
		for d := range results {
			if d.Claimed {
				winners++
			}
		}
		for err := range errorsSeen {
			if err != nil && !errors.Is(err, media.ErrRecovery) {
				t.Fatal("concurrent claim", err)
			}
		}
		if winners != 1 {
			t.Fatal("write permissions", winners)
		}
		var original time.Time
		var originalBody []byte
		if err := f.owner.QueryRow(f.ctx, "SELECT claimed_at,body FROM app.media_work_claims WHERE task_id=$1", work.TaskID).Scan(&original, &originalBody); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			d, err := f.media.ClaimDispatch(f.ctx, work)
			if err != nil || d.Claimed || !d.Work.Dispatched || !d.Work.Reconciliation {
				t.Fatal("restored claim granted write", d.Claimed, err)
			}
		}
		var current time.Time
		var currentBody []byte
		if err := f.owner.QueryRow(f.ctx, "SELECT claimed_at,body FROM app.media_work_claims WHERE task_id=$1", work.TaskID).Scan(&current, &currentBody); err != nil || !current.Equal(original) || !bytes.Equal(currentBody, originalBody) {
			t.Fatal("claim changed on replay", err)
		}
	})
	for _, stage := range []string{"intent", "applied"} {
		t.Run("pending_"+stage+"_recovery_has_no_write", func(t *testing.T) {
			f, work := mediaTransferFixture(t, 1024)
			f.journal.fail = stage
			d, err := f.media.ClaimDispatch(f.ctx, work)
			if !errors.Is(err, media.ErrPending) || d.Claimed || !reflect.DeepEqual(d.Work, media.Work{}) {
				t.Fatal("unconfirmed permission escaped", err)
			}
			unknown := mediaObserved(work, scheduleNow(t, f.liveTestFixture))
			unknown.Outcome, unknown.ReasonCode = media.OutcomeUnknown, "provider_uncertain"
			if err := f.media.RecordResult(f.ctx, work, unknown); !errors.Is(err, media.ErrRecovery) {
				t.Fatal("unconfirmed claim accepted observation", err)
			}
			f.journal.fail = ""
			d, err = f.media.ClaimDispatch(f.ctx, work)
			if err != nil || d.Claimed || !d.Work.Dispatched || !d.Work.Reconciliation {
				t.Fatal("recovery dispatched again", err)
			}
		})
	}
}

func TestDisposableMediaBatchResult(t *testing.T) {
	t.Run("concurrent_reconciliation_keeps_one_result", func(t *testing.T) {
		f, batch := mediaBatchFixture(t, media.TransferPartBytes+1)
		batch = mediaClaimWork(t, f, batch)
		result := mediaCompleteStep(t, f, batch)
		var wg sync.WaitGroup
		results := make(chan error, 4)
		for range 4 {
			wg.Go(func() { results <- f.media.RecordResult(f.ctx, batch, result) })
		}
		wg.Wait()
		close(results)
		for err := range results {
			if err != nil && !errors.Is(err, media.ErrRecovery) {
				t.Fatal("concurrent result", err)
			}
		}
		if err := f.media.RecordResult(f.ctx, batch, result); err != nil {
			t.Fatal("exact conclusive recovery", err)
		}
		var count int
		var retained []byte
		if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.media_work_results WHERE task_id=$1", batch.TaskID).Scan(&count); err != nil || count != 1 {
			t.Fatal("conclusive row count", count, err)
		}
		if err := f.owner.QueryRow(f.ctx, "SELECT body FROM app.media_work_results WHERE task_id=$1", batch.TaskID).Scan(&retained); err != nil {
			t.Fatal(err)
		}
		want, _ := mediaResultBody(result)
		if !bytes.Equal(retained, want) {
			t.Fatal("reconciliation replaced original bytes")
		}
	})
	t.Run("unknown_then_observed_and_frozen_replay", func(t *testing.T) {
		f, batch := mediaBatchFixture(t, 33*media.TransferPartBytes+127)
		batch = mediaClaimWork(t, f, batch)
		var resultID string
		if err := f.owner.QueryRow(f.ctx, "SELECT result_operation_id FROM app.media_work_requests WHERE task_id=$1", batch.TaskID).Scan(&resultID); err != nil {
			t.Fatal("preallocated result identity", err)
		}
		for _, outcome := range []media.Outcome{media.OutcomeUnknown, media.OutcomeHeld} {
			r := mediaObserved(batch, scheduleNow(t, f.liveTestFixture))
			r.Outcome, r.ReasonCode = outcome, "provider_uncertain"
			for range 2 {
				if err := f.media.RecordResult(f.ctx, batch, r); err != nil {
					t.Fatal("provisional observation", err)
				}
			}
		}
		var operations, observations int
		if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_operations WHERE id=$1", resultID).Scan(&operations); err != nil || operations != 0 {
			t.Fatal("unknown consumed conclusive identity", operations, err)
		}
		if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.media_source_progress WHERE task_id=$1 AND kind='observation'", batch.TaskID).Scan(&observations); err != nil || observations != 2 {
			t.Fatal("provisional replay/identity", observations, err)
		}
		if next, err := f.media.mediaPlanSuccessor(f.ctx, batch.TaskID); err == nil || !reflect.DeepEqual(next, media.Work{}) {
			t.Fatal("unknown advanced batch")
		}
		result := mediaCompleteStep(t, f, batch)
		if err := f.media.RecordResult(f.ctx, batch, result); err != nil {
			t.Fatal("conclusive reconciliation", err)
		}
		fresh, err := f.media.LoadWork(f.ctx, batch.TaskID)
		if err != nil || !fresh.CheckedAt.After(result.ObservedAt) {
			t.Fatal("fresh authority read", err)
		}
		if err := f.media.RecordResult(f.ctx, fresh, result); err != nil {
			t.Fatal("historical exact replay restamped", err)
		}
		changed := result
		changed.ObservedAt = scheduleNow(t, f.liveTestFixture)
		if err := f.media.RecordResult(f.ctx, fresh, changed); !errors.Is(err, media.ErrConflict) {
			t.Fatal("changed conclusive time accepted", err)
		}
		next, err := f.media.mediaPlanSuccessor(f.ctx, batch.TaskID)
		if err != nil || next.Transfer == nil || next.Transfer.Batch == nil || next.Transfer.Batch.FirstPart != 33 || next.Transfer.Batch.LastPart != 34 || len(next.Transfer.RetainedParts) != 32 || next.OperationID != batch.OperationID {
			t.Fatal("confirmed final-short batch", err)
		}
		replay, err := f.media.mediaPlanSuccessor(f.ctx, batch.TaskID)
		if err != nil || replay.TaskID != next.TaskID || replay.MutationOperationID != next.MutationOperationID || replay.RequestSHA256 != next.RequestSHA256 {
			t.Fatal("successor identity changed", err)
		}
	})
	t.Run("partial_and_preclaim_evidence_cannot_advance", func(t *testing.T) {
		f, batch := mediaBatchFixture(t, 3*media.TransferPartBytes)
		preclaim := scheduleNow(t, f.liveTestFixture)
		batch = mediaClaimWork(t, f, batch)
		r := mediaCompleteStep(t, f, batch)
		partial := *r.Transfer
		partial.Parts = partial.Parts[:1]
		partial.PrefixSHA256, _ = media.PartPrefixDigest(batch.Transfer.Object, partial.Parts)
		if err := f.media.RecordCheckpoint(f.ctx, batch, partial); err != nil {
			t.Fatal("retained partial hint", err)
		}
		if next, err := f.media.mediaPlanSuccessor(f.ctx, batch.TaskID); err == nil || !reflect.DeepEqual(next, media.Work{}) {
			t.Fatal("partial hint advanced batch")
		}
		partial.ObservedAt = preclaim
		if err := f.media.RecordCheckpoint(f.ctx, batch, partial); !errors.Is(err, media.ErrValidation) {
			t.Fatal("preclaim checkpoint accepted", err)
		}
		for _, outcome := range []media.Outcome{media.OutcomeUnknown, media.OutcomeHeld, media.OutcomeRejected} {
			bad := mediaObserved(batch, preclaim)
			bad.Outcome, bad.ReasonCode = outcome, "provider_uncertain"
			if err := f.media.RecordResult(f.ctx, batch, bad); !errors.Is(err, media.ErrValidation) {
				t.Fatal("preclaim/nonconclusive result accepted", outcome, err)
			}
		}
	})
	for _, stage := range []string{"intent", "applied"} {
		t.Run("pending_"+stage+"_same_body_recovery", func(t *testing.T) {
			f, batch := mediaBatchFixture(t, 2*media.TransferPartBytes)
			batch = mediaClaimWork(t, f, batch)
			r := mediaCompleteStep(t, f, batch)
			f.journal.fail = stage
			if err := f.media.RecordResult(f.ctx, batch, r); !errors.Is(err, media.ErrPending) {
				t.Fatal("pending result", err)
			}
			if next, err := f.media.mediaPlanSuccessor(f.ctx, batch.TaskID); err == nil || !reflect.DeepEqual(next, media.Work{}) {
				t.Fatal("unconfirmed result advanced")
			}
			f.journal.fail = ""
			if err := f.media.RecordResult(f.ctx, batch, r); err != nil {
				t.Fatal("exact result recovery", err)
			}
			if next, err := f.media.mediaPlanSuccessor(f.ctx, batch.TaskID); err != nil || next.Transfer == nil || next.Transfer.Step != media.TransferComplete {
				t.Fatal("confirmed completion work", err)
			}
		})
	}
}

func TestDisposableMediaSourceProjection(t *testing.T) {
	for _, target := range []string{"part_sequence", "missing_anchor"} {
		t.Run(target, func(t *testing.T) {
			f, work := mediaTransferFixture(t, 1024)
			tx, err := f.owner.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			table := "media_recording_parts"
			if target == "missing_anchor" {
				table = "media_retention_anchors"
			}
			if _, err = tx.Exec(f.ctx, "ALTER TABLE app."+table+" DISABLE TRIGGER USER"); err != nil {
				t.Fatal(err)
			}
			if target == "part_sequence" {
				_, err = tx.Exec(f.ctx, "UPDATE app.media_recording_parts SET sequence=2 WHERE id=$1", work.Transfer.PartID)
			} else {
				_, err = tx.Exec(f.ctx, "DELETE FROM app.media_retention_anchors WHERE batch_id=$1", work.BatchID)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err = tx.Exec(f.ctx, "ALTER TABLE app."+table+" ENABLE TRIGGER USER"); err != nil {
				t.Fatal(err)
			}
			if err = tx.Commit(f.ctx); err != nil {
				t.Fatal(err)
			}
			if got, err := f.media.LoadWork(f.ctx, work.TaskID); !errors.Is(err, media.ErrRecovery) || !reflect.DeepEqual(got, media.Work{}) {
				t.Fatal("corrupt projection released work", err)
			}
			if got, err := f.media.ClaimDispatch(f.ctx, work); !errors.Is(err, media.ErrRecovery) || !reflect.DeepEqual(got, media.Dispatch{}) {
				t.Fatal("corrupt projection granted write", err)
			}
		})
	}
}

func mediaFillHistory(t *testing.T, f mediaTestFixture, total int) {
	t.Helper()
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	var count int
	var epoch int64
	if err = tx.QueryRow(f.ctx, "SELECT count(*),(SELECT epoch FROM app.recovery_barrier WHERE singleton) FROM app.live_operations").Scan(&count, &epoch); err != nil {
		t.Fatal(err)
	}
	operations := []liveOperation{}
	for count < total {
		o := liveOperation{ID: uuid.NewString(), Kind: "synthetic_prior", ActorID: f.work.Authority.AccountID, ResourceKind: "media_test", ResourceID: uuid.NewString(), State: "confirmed", Epoch: epoch}
		payload := scheduleJSON(struct{ Synthetic bool }{true})
		o.Hash = hashBytes(append([]byte(o.Kind+"|"+o.ActorID+"|"+o.ResourceKind+"|"+o.ResourceID+"|"), payload...))
		o.Intent = scheduleJSON(liveIntent{Epoch: epoch, OperationID: o.ID, Kind: o.Kind, ActorID: o.ActorID, ResourceKind: o.ResourceKind, ResourceID: o.ResourceID, RequestHash: hex.EncodeToString(o.Hash), Authority: f.work.Authority, Request: payload})
		o.Result = scheduleJSON(liveResult{Data: payload})
		if _, err = tx.Exec(f.ctx, "INSERT INTO app.live_operations(id,kind,actor_id,resource_kind,resource_id,state,epoch,request_hash,intent_body,result_body,confirmed_at) VALUES($1,$2,$3,$4,$5,'confirmed',$6,$7,$8,$9,clock_timestamp())", o.ID, o.Kind, o.ActorID, o.ResourceKind, o.ResourceID, o.Epoch, o.Hash, o.Intent, o.Result); err != nil {
			t.Fatal("synthetic history insertion", err)
		}
		operations = append(operations, o)
		count++
	}
	if err = tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.journal.mu.Lock()
	for _, o := range operations {
		f.journal.records[o.ID+"intent"] = string(o.Intent)
		f.journal.records[o.ID+"applied"] = string(liveReceipt(o))
	}
	f.journal.mu.Unlock()
	if err = f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal("synthetic prior history proof", err)
	}
}

func TestDisposableMediaBudget(t *testing.T) {
	for _, count := range []int{108, 109} {
		name := "maximum_source_admitted"
		if count == 109 {
			name = "maximum_source_insufficient_history"
		}
		t.Run(name, func(t *testing.T) {
			f, object := mediaDiscoveryFixture(t, media.MaximumSourceBytes)
			mediaFillHistory(t, f, count)
			work, err := f.media.mediaPlanTransfer(f.ctx, f.work.TaskID, object)
			if count == 109 {
				if !errors.Is(err, media.ErrRecovery) || !reflect.DeepEqual(work, media.Work{}) {
					t.Fatal("over-budget source admitted", err)
				}
			} else if err != nil || work.Transfer == nil || work.Transfer.Object != object || work.Dispatched {
				t.Fatal("exact budget boundary denied", err)
			}
			var operations, claims int
			if err := f.owner.QueryRow(f.ctx, "SELECT (SELECT count(*) FROM app.live_operations),(SELECT count(*) FROM app.media_work_claims)").Scan(&operations, &claims); err != nil || claims != 0 || operations != 109 {
				t.Fatal("admission mutated or reserved future operations", operations, claims, err)
			}
		})
	}
	for _, afterClaim := range []bool{false, true} {
		name := "competing_history_before_claim"
		if afterClaim {
			name = "competing_history_after_claim"
		}
		t.Run(name, func(t *testing.T) {
			f, batch := mediaBatchFixture(t, media.TransferPartBytes)
			if afterClaim {
				batch = mediaClaimWork(t, f, batch)
			}
			mediaFillHistory(t, f, 500)
			if !afterClaim {
				if got, err := f.media.ClaimDispatch(f.ctx, batch); !errors.Is(err, media.ErrRecovery) || !reflect.DeepEqual(got, media.Dispatch{}) {
					t.Fatal("exhausted history granted permission", err)
				}
			} else {
				unknown := mediaObserved(batch, scheduleNow(t, f.liveTestFixture))
				unknown.Outcome, unknown.ReasonCode = media.OutcomeUnknown, "provider_uncertain"
				if err := f.media.RecordResult(f.ctx, batch, unknown); err != nil {
					t.Fatal("retain observation without another journal operation", err)
				}
				if err := f.media.RecordResult(f.ctx, batch, mediaCompleteStep(t, f, batch)); !errors.Is(err, media.ErrRecovery) {
					t.Fatal("exhausted history confirmed result", err)
				}
				if got, err := f.media.ClaimDispatch(f.ctx, batch); err != nil || got.Claimed || !got.Work.Reconciliation {
					t.Fatal("exhaustion replaced original permission", err)
				}
			}
			if next, err := f.media.mediaPlanSuccessor(f.ctx, batch.TaskID); err == nil || !reflect.DeepEqual(next, media.Work{}) {
				t.Fatal("unconfirmed result advanced under exhaustion")
			}
			var count int
			if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_operations").Scan(&count); err != nil || count != 500 {
				t.Fatal("shared history bound changed", count, err)
			}
		})
	}
}

func TestMediaRepositoryClosedBoundary(t *testing.T) {
	store := NewMediaStore(nil, MediaOptions{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, call := range []func() error{
		func() error { _, err := store.ClaimDispatch(ctx, media.Work{}); return err },
		func() error { return store.RecordResult(ctx, media.Work{}, media.Result{}) },
		func() error { return store.RecordCheckpoint(ctx, media.Work{}, media.TransferCheckpoint{}) },
		func() error { return store.RecordReadback(ctx, media.Work{}, media.ReadbackCheckpoint{}) },
	} {
		if err := call(); !errors.Is(err, context.Canceled) {
			t.Fatal("canceled repository call", err)
		}
	}
}
