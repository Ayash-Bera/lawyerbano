package db

import (
	"context"
	"crypto/sha256"
	"encoding"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/media"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type mediaProbeFixtureBinding struct {
	Environment      string `json:"environment"`
	RecordingID      string `json:"recording_id"`
	PartID           string `json:"part_id"`
	SourceKey        string `json:"source_key"`
	SourceSHA256     string `json:"source_sha256"`
	SourceGeneration string `json:"source_generation"`
	StreamGeneration string `json:"stream_generation"`
}

type mediaProbeFixtureReceipt struct {
	OperationID string `json:"operation_id"`
	BodySHA256  string `json:"body_sha256"`
}

type mediaProbeFixtureManifest struct {
	Role             string  `json:"role"`
	ReceiptID        string  `json:"receipt_id"`
	ParentSHA256     *string `json:"parent_sha256"`
	ReferenceOrdinal *string `json:"reference_ordinal"`
	Bytes            string  `json:"bytes"`
	SHA256           string  `json:"sha256"`
}

type mediaProbeFixtureAcquisition struct {
	ReceiptID            string  `json:"receipt_id"`
	ResourceID           string  `json:"resource_id"`
	ParentManifestSHA256 string  `json:"parent_manifest_sha256"`
	ReferenceOrdinal     string  `json:"reference_ordinal"`
	AccountID            string  `json:"account_id"`
	UID                  string  `json:"uid"`
	SourceGeneration     string  `json:"source_generation"`
	StreamGeneration     string  `json:"stream_generation"`
	Bytes                string  `json:"bytes"`
	SHA256               string  `json:"sha256"`
	ObservedAtNS         string  `json:"observed_at_ns"`
	Validator            *string `json:"validator"`
}

type mediaProbeFixtureBlob struct {
	Acquisition mediaProbeFixtureAcquisition `json:"acquisition"`
	Container   string                       `json:"container"`
}

type mediaProbeFixtureContent struct {
	BlobSHA256  string `json:"blob_sha256"`
	Offset      string `json:"offset"`
	Length      string `json:"length"`
	SliceSHA256 string `json:"slice_sha256"`
}

type mediaProbeFixtureVariant struct {
	Mode                string  `json:"mode"`
	VariantOrdinal      *string `json:"variant_ordinal"`
	AttributesSHA256    string  `json:"attributes_sha256"`
	VideoManifestSHA256 string  `json:"video_manifest_sha256"`
	AudioMode           string  `json:"audio_mode"`
	AudioOrdinal        *string `json:"audio_ordinal"`
	AudioGroup          *string `json:"audio_group"`
	AudioManifestSHA256 *string `json:"audio_manifest_sha256"`
}

type mediaProbeFixtureSegment struct {
	Sequence        string                    `json:"sequence"`
	DurationUS      string                    `json:"duration_us"`
	DeclaredStartUS string                    `json:"declared_start_us"`
	Content         mediaProbeFixtureContent  `json:"content"`
	Init            *mediaProbeFixtureContent `json:"init"`
}

type mediaProbeFixtureMediaPlan struct {
	Role           string                     `json:"role"`
	ManifestSHA256 string                     `json:"manifest_sha256"`
	MediaSequence  string                     `json:"media_sequence"`
	DurationUS     string                     `json:"duration_us"`
	Init           *mediaProbeFixtureContent  `json:"init"`
	Segments       []mediaProbeFixtureSegment `json:"segments"`
}

type mediaProbeFixtureSelected struct {
	SchemaVersion     string                       `json:"schema_version"`
	Binding           mediaProbeFixtureBinding     `json:"binding"`
	AccountID         string                       `json:"account_id"`
	UID               string                       `json:"uid"`
	AssetSHA256       string                       `json:"asset_sha256"`
	AssetObservedAtNS string                       `json:"asset_observed_at_ns"`
	SourceResult      mediaProbeFixtureReceipt     `json:"source_result"`
	AssetResult       mediaProbeFixtureReceipt     `json:"asset_result"`
	SelectionPolicy   string                       `json:"selection_policy"`
	Manifests         []mediaProbeFixtureManifest  `json:"manifests"`
	Choice            mediaProbeFixtureVariant     `json:"choice"`
	Media             []mediaProbeFixtureMediaPlan `json:"media"`
	Blobs             []mediaProbeFixtureBlob      `json:"blobs"`
}

type mediaProbeFixtureFile struct {
	Name      string `json:"name"`
	Bytes     string `json:"bytes"`
	SHA256    string `json:"sha256"`
	Container string `json:"container"`
}

type mediaProbeFixtureReference struct {
	SegmentOrdinal *string                  `json:"segment_ordinal"`
	Kind           string                   `json:"kind"`
	Content        mediaProbeFixtureContent `json:"content"`
	BlobName       string                   `json:"blob_name"`
}

type mediaProbeFixtureInput struct {
	SchemaVersion          string                       `json:"schema_version"`
	Role                   string                       `json:"role"`
	SelectedDeliverySHA256 string                       `json:"selected_delivery_sha256"`
	MediaPlanOrdinal       string                       `json:"media_plan_ordinal"`
	Playlist               mediaProbeFixtureFile        `json:"playlist"`
	References             []mediaProbeFixtureReference `json:"references"`
	Files                  []mediaProbeFixtureFile      `json:"files"`
}

type mediaProbeFixtureInputCommit struct {
	SHA256   string                 `json:"sha256"`
	Preimage mediaProbeFixtureInput `json:"preimage"`
}

type mediaProbeFixturePresentation struct {
	SchemaVersion          string                         `json:"schema_version"`
	SelectedDeliverySHA256 string                         `json:"selected_delivery_sha256"`
	Source                 mediaProbeFixtureFile          `json:"source"`
	Inputs                 []mediaProbeFixtureInputCommit `json:"inputs"`
	Files                  []mediaProbeFixtureFile        `json:"files"`
	SerializationPolicy    string                         `json:"serialization_policy"`
}

type mediaProbeFixtureChunks struct {
	Kind           string   `json:"kind"`
	PreimageBytes  string   `json:"preimage_bytes"`
	PreimageSHA256 string   `json:"preimage_sha256"`
	DomainSHA256   string   `json:"domain_sha256"`
	ChunkSHA256    []string `json:"chunk_sha256"`
}

type mediaProbeFixtureHeader struct {
	SchemaVersion      string                   `json:"schema_version"`
	SourceResult       mediaProbeFixtureReceipt `json:"source_result"`
	AssetResult        mediaProbeFixtureReceipt `json:"asset_result"`
	Binding            mediaProbeFixtureBinding `json:"binding"`
	SourceBytes        string                   `json:"source_bytes"`
	AssetSHA256        string                   `json:"asset_sha256"`
	SourceDurationMS   string                   `json:"source_duration_ms"`
	DeliveryDurationMS string                   `json:"delivery_duration_ms"`
	ProbePolicy        string                   `json:"probe_policy"`
	SelectionPolicy    string                   `json:"selection_policy"`
	Selected           mediaProbeFixtureChunks  `json:"selected"`
	Presentation       mediaProbeFixtureChunks  `json:"presentation"`
}

func mediaProbeFixtureJSON(t *testing.T, value any) []byte {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func mediaProbeFixtureHash(domain string, body []byte) string {
	return hex.EncodeToString(hashBytes(append([]byte(domain+"\x00"), body...)))
}

func mediaProbePreparationFixture(t *testing.T, parent mediaProbeParent) (mediaProbePreparation, media.ProbeInput, string, string) {
	t.Helper()
	b := parent.Asset.Binding
	binding := mediaProbeFixtureBinding{b.Environment, b.RecordingID, b.PartID, b.SourceKey, b.SourceSHA256, strconv.FormatUint(b.SourceGeneration, 10), strconv.FormatUint(b.Generation, 10)}
	source := mediaProbeFixtureReceipt{parent.SourceResultOperationID, parent.SourceResultSHA256}
	asset := mediaProbeFixtureReceipt{parent.ParentResultOperationID, parent.ParentResultSHA256}
	assetHash, err := media.AssetDigest(parent.Asset)
	if err != nil {
		t.Fatal(err)
	}
	sourceMS := parent.SourceFile.EndsAt.Sub(parent.SourceFile.StartsAt).Milliseconds()
	deliveryMS := int64(math.Round(*parent.Asset.DurationSeconds * 1000))
	manifestHash, blobHash, playlistHash := strings.Repeat("b", 64), strings.Repeat("d", 64), strings.Repeat("e", 64)
	attributes := struct {
		Mode         string   `json:"mode"`
		Codecs       []string `json:"codecs"`
		Width        *string  `json:"width"`
		Height       *string  `json:"height"`
		FrameRateNum *string  `json:"frame_rate_num"`
		FrameRateDen *string  `json:"frame_rate_den"`
		Bandwidth    *string  `json:"bandwidth"`
		AudioGroup   *string  `json:"audio_group"`
		AudioOrdinal *string  `json:"audio_ordinal"`
	}{Mode: "direct", Codecs: []string{}}
	content := mediaProbeFixtureContent{blobHash, "0", "1024", blobHash}
	selected := mediaProbeFixtureSelected{
		SchemaVersion: "1", Binding: binding, AccountID: parent.Asset.AccountID, UID: parent.Asset.UID, AssetSHA256: assetHash, AssetObservedAtNS: strconv.FormatInt(parent.Asset.ObservedAt.UnixNano(), 10), SourceResult: source, AssetResult: asset, SelectionPolicy: "stream-h264-aac-single-v1",
		Manifests: []mediaProbeFixtureManifest{{"muxed", "synthetic-manifest", nil, nil, "128", manifestHash}},
		Choice:    mediaProbeFixtureVariant{"direct", nil, mediaProbeFixtureHash("selected-variant-v1", mediaProbeFixtureJSON(t, attributes)), manifestHash, "muxed", nil, nil, nil},
		Media:     []mediaProbeFixtureMediaPlan{{"muxed", manifestHash, "0", strconv.FormatInt(deliveryMS*1000, 10), nil, []mediaProbeFixtureSegment{{"0", strconv.FormatInt(deliveryMS*1000, 10), "0", content, nil}}}},
		Blobs:     []mediaProbeFixtureBlob{{mediaProbeFixtureAcquisition{"synthetic-segment", "synthetic-resource", manifestHash, "0", parent.Asset.AccountID, parent.Asset.UID, binding.SourceGeneration, binding.StreamGeneration, "1024", blobHash, strconv.FormatInt(parent.Asset.ObservedAt.UnixNano(), 10), nil}, "mpegts"}},
	}
	selectedBytes := mediaProbeFixtureJSON(t, selected)
	selectedHash := mediaProbeFixtureHash("selected-delivery-v1", selectedBytes)
	zero := "0"
	blob := mediaProbeFixtureFile{"b-" + blobHash + ".ts", "1024", blobHash, "mpegts"}
	playlist := mediaProbeFixtureFile{"muxed.m3u8", "128", playlistHash, "m3u8"}
	input := mediaProbeFixtureInput{"1", "muxed", selectedHash, "0", playlist, []mediaProbeFixtureReference{{&zero, "segment", content, blob.Name}}, []mediaProbeFixtureFile{blob, playlist}}
	inputHash := mediaProbeFixtureHash("local-input-v1", mediaProbeFixtureJSON(t, input))
	sourceFile := mediaProbeFixtureFile{"source.mp4", strconv.FormatInt(parent.Source.Receipt.Size, 10), parent.Source.SHA256, "mp4"}
	presentation := mediaProbeFixturePresentation{"1", selectedHash, sourceFile, []mediaProbeFixtureInputCommit{{inputHash, input}}, []mediaProbeFixtureFile{blob, playlist, sourceFile}, "local-hls-six-decimal-v1"}
	presentationBytes := mediaProbeFixtureJSON(t, presentation)
	presentationHash := mediaProbeFixtureHash("local-presentation-v1", presentationBytes)
	chunks := func(kind, domain string, body []byte) mediaProbeFixtureChunks {
		raw := hex.EncodeToString(hashBytes(body))
		return mediaProbeFixtureChunks{kind, strconv.Itoa(len(body)), raw, mediaProbeFixtureHash(domain, body), []string{raw}}
	}
	header := mediaProbeFixtureHeader{"1", source, asset, binding, strconv.FormatInt(parent.Source.Receipt.Size, 10), assetHash, strconv.FormatInt(sourceMS, 10), strconv.FormatInt(deliveryMS, 10), media.ProbePolicyVersion, "stream-h264-aac-single-v1", chunks("selected_delivery", "selected-delivery-v1", selectedBytes), chunks("local_presentation", "local-presentation-v1", presentationBytes)}
	return mediaProbePreparation{mediaProbeFixtureJSON(t, header), selectedBytes, presentationBytes}, media.ProbeInput{Binding: b, AccountID: parent.Asset.AccountID, UID: parent.Asset.UID, AssetSHA256: assetHash, ManifestSHA256: selectedHash, SourceDurationMillis: sourceMS, DeliveryDurationMillis: deliveryMS, PolicyVersion: media.ProbePolicyVersion}, inputHash, presentationHash
}

func mediaProbeParentFixture(t *testing.T, change func(*media.StreamAsset)) (mediaTestFixture, media.Work, media.StreamAsset) {
	t.Helper()
	f, work := mediaEncodingFixture(t)
	work = mediaClaimWork(t, f, work)
	asset := mediaAssetObservation(t, f, work)
	if change != nil {
		change(&asset)
	}
	result := mediaObserved(work, asset.ObservedAt)
	result.Asset = &asset
	if err := f.media.RecordResult(f.ctx, work, result); err != nil {
		t.Fatal("independently confirmed probe parent prerequisite", err)
	}
	return f, work, asset
}

func mediaProbeDeliveryFixture(t *testing.T, f mediaTestFixture, work media.Work) (context.Context, context.CancelFunc, jobs.Message) {
	t.Helper()
	if _, err := f.owner.Exec(f.ctx, "TRUNCATE pgmq.q_lawyerbano_jobs,app.live_job_schedules,app.live_delivery_attempts"); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := f.owner.QueryRow(f.ctx, "SELECT pgmq.send('lawyerbano_jobs',jsonb_build_object('kind','live_recording','operation_key',$1::text))", work.ClassID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(f.ctx, "INSERT INTO app.live_job_schedules(kind,operation_key,generation,message_id) VALUES('live_recording',$1,0,$2)", work.ClassID, id); err != nil {
		t.Fatal(err)
	}
	var readCount int
	if err := f.owner.QueryRow(f.ctx, "SELECT read_ct FROM pgmq.read('lawyerbano_jobs',30,1) WHERE msg_id=$1", id).Scan(&readCount); err != nil {
		t.Fatal("actual queue read prerequisite", err)
	}
	msg := jobs.Message{ID: id, ReadCount: readCount, Kind: "live_recording", OperationKey: work.ClassID}
	ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	t.Cleanup(cancel)
	delivery, err := f.store.BeginLiveDelivery(ctx, msg)
	if err != nil {
		t.Fatal("guarded delivery prerequisite", err)
	}
	if err := withTxErr(delivery, f.store.pool, func(ctx context.Context, tx pgx.Tx) error { return checkLiveDelivery(ctx, tx) }); err != nil {
		t.Fatal("current queue delivery prerequisite", err)
	}
	return delivery, cancel, msg
}

func TestDisposableMediaProbePreparationAuthority(t *testing.T) {
	f, work, asset := mediaProbeParentFixture(t, nil)
	delivery, cancel, _ := mediaProbeDeliveryFixture(t, f, work)
	var before, after int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_operations").Scan(&before); err != nil {
		t.Fatal(err)
	}
	capability, err := f.media.mediaAuthorizeProbePreparation(delivery, work.TaskID)
	if err != nil {
		t.Fatal("ready parent with current delivery must authorize scoped preparation reads", err)
	}
	deadline, _ := delivery.Deadline()
	if capability.deliveryContext != delivery || capability.deliveryContext.Err() != nil || !capability.deadline.Equal(deadline) {
		t.Fatal("preparation capability lost the original guarded delivery context")
	}
	p := capability.parent
	if p.ParentWork.TaskID != work.TaskID || p.OriginTaskID != work.TaskID || p.CopyClaimOperationID != work.MutationOperationID || p.SourcePlanOperationID != work.OperationID ||
		!reflect.DeepEqual(p.Asset, asset) || !reflect.DeepEqual(p.Source, work.Encoding.Source) || p.VisibilityRevision != work.Encoding.VisibilityRevision || p.OriginalClaimedAt.IsZero() ||
		len(p.ParentEnvelopeSHA256) != 64 || len(p.ParentResultSHA256) != 64 || len(p.CopyClaimReceiptSHA256) != 64 || p.SourceResultOperationID == "" {
		t.Fatal("preparation capability lost independent parent, source or original claim binding")
	}
	if err := f.media.mediaRecheckProbePreparation(delivery, capability); err != nil {
		t.Fatal("unchanged hidden recording cannot lose authorized preservation reads", err)
	}
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_operations").Scan(&after); err != nil || after != before {
		t.Fatal("preparation authorization manufactured a future task or receipt", before, after, err)
	}
	other := NewMediaStore(f.store, f.media.options)
	if err := other.mediaRecheckProbePreparation(delivery, capability); err == nil {
		t.Fatal("foreign store reused the captured capability")
	}
	cancel()
	if err := f.media.mediaRecheckProbePreparation(f.ctx, capability); err == nil {
		t.Fatal("fresh caller context revived canceled original delivery")
	}
}

func TestDisposableMediaProbePreparationDelivery(t *testing.T) {
	f, work, _ := mediaProbeParentFixture(t, nil)
	for _, ctx := range []context.Context{f.ctx, context.WithValue(f.ctx, liveDeliveryKey{}, jobs.Message{ID: 1, ReadCount: 1, Kind: "live_recording", OperationKey: work.ClassID})} {
		capability, err := f.media.mediaAuthorizeProbePreparation(ctx, work.TaskID)
		if err == nil || !reflect.DeepEqual(capability, mediaPreparationCapability{}) {
			t.Fatal("missing or fabricated delivery supplied preparation authority", err)
		}
	}
	delivery, _, msg := mediaProbeDeliveryFixture(t, f, work)
	capability, err := f.media.mediaAuthorizeProbePreparation(delivery, work.TaskID)
	if err != nil {
		t.Fatal("genuine delivery positive control", err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET read_ct=read_ct+1 WHERE msg_id=$1", msg.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.media.mediaRecheckProbePreparation(delivery, capability); err == nil {
		t.Fatal("superseded delivery retained preparation authority")
	}
	if got, err := f.media.mediaAuthorizeProbePreparation(delivery, work.TaskID); err == nil || !reflect.DeepEqual(got, mediaPreparationCapability{}) {
		t.Fatal("stale delivery issued a replacement capability", err)
	}
}

func TestDisposableMediaProbePreparationAsset(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*media.StreamAsset)
	}{
		{"unknown_privacy", func(a *media.StreamAsset) { a.SignedOnly = nil }},
		{"public_asset", func(a *media.StreamAsset) { no := false; a.SignedOnly = &no }},
		{"not_ready", func(a *media.StreamAsset) {
			no := false
			a.ReadyToStream = &no
			a.State = "inprogress"
			a.PctComplete = "50.00"
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f, work, _ := mediaProbeParentFixture(t, test.change)
			delivery, _, _ := mediaProbeDeliveryFixture(t, f, work)
			if capability, err := f.media.mediaAuthorizeProbePreparation(delivery, work.TaskID); err == nil || !reflect.DeepEqual(capability, mediaPreparationCapability{}) {
				t.Fatal("unready or nonprivate retained asset authorized acquisition", err)
			}
		})
	}
}

func TestDisposableMediaProbeReconciledParent(t *testing.T) {
	f, origin, old := mediaProbeParentFixture(t, func(a *media.StreamAsset) {
		no := false
		a.ReadyToStream, a.State, a.PctComplete = &no, "inprogress", "50.00"
	})
	intent := mediaReconcileIntentFixture(f, origin)
	intent.Purpose, intent.UID = "poll_asset", &old.UID
	read, err := f.media.mediaPlanReconciliation(f.ctx, origin.TaskID, "", intent)
	if err != nil {
		t.Fatal("known UID polling prerequisite", err)
	}
	asset := mediaAssetObservation(t, f, read)
	result := mediaObserved(read, asset.ObservedAt)
	result.Reconcile = &media.ReconciliationResult{Asset: &asset}
	if err = f.media.RecordResult(f.ctx, read, result); err != nil {
		t.Fatal("ready poll observation", err)
	}
	delivery, _, _ := mediaProbeDeliveryFixture(t, f, read)
	capability, err := f.media.mediaAuthorizeProbePreparation(delivery, read.TaskID)
	if err != nil || capability.parent.OriginTaskID != origin.TaskID || capability.parent.CopyClaimOperationID != origin.MutationOperationID || !reflect.DeepEqual(capability.parent.Asset, asset) {
		t.Fatal("ready poll did not retain original copy and current observation", err)
	}
	if previous, err := f.media.mediaAuthorizeProbePreparation(delivery, origin.TaskID); err == nil || !reflect.DeepEqual(previous, mediaPreparationCapability{}) {
		t.Fatal("superseded unready observation became a probe parent", err)
	}
	var count int
	if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.media_assets WHERE part_id=$1", origin.Encoding.Binding.PartID).Scan(&count); err != nil || count != 1 {
		t.Fatal("poll replaced or duplicated immutable association", count, err)
	}
}

func TestMediaProbeCapabilityBoundary(t *testing.T) {
	store := NewMediaStore(nil, MediaOptions{Environment: "local", StreamAccountID: "synthetic-stream"})
	ctx := context.Background()
	if capability, err := store.mediaProbeWorkCapability(ctx, uuid.NewString()); err == nil || !reflect.DeepEqual(capability, mediaProbeCapability{}) {
		t.Fatal("unconfirmed task became a probe capability", err)
	}
	input := media.ProbeInput{ManifestSHA256: strings.Repeat("a", 64)}
	if resolved, err := store.mediaResolveProbe(ctx, mediaProbeCapability{}, input); err == nil || !reflect.DeepEqual(resolved, mediaProbeResolved{}) {
		t.Fatal("content hash supplied task authority", err)
	}
	if err := store.mediaRecheckProbe(ctx, mediaProbeCapability{}, input); err == nil {
		t.Fatal("zero capability survived recheck")
	}
	record := mediaProbeDecodeRecord{Evidence: media.MediaEvidence{Input: input}, Proof: []byte(`{}`), RuntimeManifest: []byte(`{}`)}
	if receipt, err := store.mediaRetainProbeDecode(ctx, mediaProbeCapability{}, record); err == nil || !reflect.DeepEqual(receipt, mediaProbeDecodeReceipt{}) {
		t.Fatal("unbound proof received an independent receipt", err)
	}
}

func TestMediaProbeInputSizeBoundary(t *testing.T) {
	store := NewMediaStore(nil, MediaOptions{Environment: "local", StreamAccountID: "synthetic-stream"})
	for _, tc := range []struct {
		name        string
		preparation mediaProbePreparation
	}{
		{"header", mediaProbePreparation{Header: make([]byte, (64<<10)+1)}},
		{"selected", mediaProbePreparation{SelectedDelivery: make([]byte, (8<<20)+1)}},
		{"presentation", mediaProbePreparation{LocalPresentation: make([]byte, (8<<20)+1)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if id, err := store.mediaPrepareProbe(context.Background(), uuid.NewString(), tc.preparation); !errors.Is(err, media.ErrValidation) || id != "" {
				t.Fatal("oversized preparation reached unavailable storage", err)
			}
		})
	}
}

func TestDisposableMediaProbeChunkConstraints(t *testing.T) {
	f, _, _, _, resolved, _, _ := mediaProbeTaskFixture(t)
	for _, column := range []string{"chunk_kind", "chunk_count", "total_bytes", "valid"} {
		t.Run(column, func(t *testing.T) {
			tx, err := f.owner.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			kind, count, total := "chunk_kind", "chunk_count", "total_bytes"
			switch column {
			case "chunk_kind":
				kind = "NULL"
			case "chunk_count":
				count = "NULL"
			case "total_bytes":
				total = "NULL"
			}
			query := `INSERT INTO app.media_source_progress(id,task_id,kind,phase,request_sha256,step,part_number,operation_id,object_sha256,observed_at,body,body_sha256,candidate_operation_id,chunk_kind,chunk_count,total_bytes)
 SELECT $1,task_id,kind,phase,request_sha256,step,part_number,operation_id,object_sha256,observed_at,body,body_sha256,$2,` + kind + `,` + count + `,` + total + ` FROM app.media_source_progress WHERE task_id=$3 AND kind='probe_header'`
			tag, err := tx.Exec(f.ctx, query, strings.Repeat("1", 64), uuid.NewString(), resolved.Parent.ParentWork.TaskID)
			if column == "valid" {
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatal("valid chunk metadata control", err)
				}
				return
			}
			var pg *pgconn.PgError
			if !errors.As(err, &pg) || pg.Code != "23514" {
				t.Fatal("nullable metadata bypassed chunk constraint", err)
			}
		})
	}
}

func mediaProbeTaskFixture(t *testing.T) (mediaTestFixture, context.Context, media.Work, mediaProbeCapability, mediaProbeResolved, string, string) {
	t.Helper()
	f, parent, _ := mediaProbeParentFixture(t, nil)
	delivery, _, _ := mediaProbeDeliveryFixture(t, f, parent)
	preparationCapability, err := f.media.mediaAuthorizeProbePreparation(delivery, parent.TaskID)
	if err != nil {
		t.Fatal("preparation authority prerequisite", err)
	}
	record, input, inputHash, presentationHash := mediaProbePreparationFixture(t, preparationCapability.parent)
	preparationID, err := f.media.mediaPrepareProbe(delivery, parent.TaskID, record)
	if err != nil || preparationID == "" {
		t.Fatal("confirmed content preparation prerequisite", err)
	}
	again, err := f.media.mediaPrepareProbe(delivery, parent.TaskID, record)
	if err != nil || again != preparationID {
		t.Fatal("preparation replay changed identity", err)
	}
	work, err := f.media.mediaPlanProbe(delivery, parent.TaskID, parent.TaskID, preparationID)
	if err != nil || work.Stage != media.StageProbe || work.Probe == nil || !reflect.DeepEqual(work.Probe.Input, input) {
		t.Fatal("confirmed preparation-bound probe plan prerequisite", err)
	}
	capability, err := f.media.mediaProbeWorkCapability(delivery, work.TaskID)
	if err != nil {
		t.Fatal("independently confirmed probe task capability prerequisite", err)
	}
	deadline, _ := delivery.Deadline()
	if capability.deliveryContext != delivery || capability.deliveryContext.Err() != nil || !capability.deadline.Equal(deadline) {
		t.Fatal("probe task capability lost the original guarded delivery context")
	}
	resolved, err := f.media.mediaResolveProbe(delivery, capability, input)
	if err != nil || !reflect.DeepEqual(resolved.Record, record) || resolved.Preparation.OperationID != preparationID || resolved.RetainedDecode != nil {
		t.Fatal("exact retained descriptor resolution prerequisite", err)
	}
	return f, delivery, work, capability, resolved, inputHash, presentationHash
}

type mediaProbeFixtureRational struct {
	Numerator   string `json:"numerator"`
	Denominator string `json:"denominator"`
}

type mediaProbeFixtureFrame struct {
	PTS           string `json:"pts"`
	Samples       string `json:"samples"`
	WindowOrdinal string `json:"window_ordinal"`
}

type mediaProbeFixtureTrack struct {
	Index    string                    `json:"index"`
	Kind     string                    `json:"kind"`
	TimeBase mediaProbeFixtureRational `json:"time_base"`
	StartPTS string                    `json:"start_pts"`
	Frames   []mediaProbeFixtureFrame  `json:"frames"`
}

type mediaProbeFixtureClock struct {
	InputSHA256   string                    `json:"input_sha256"`
	OriginSeconds mediaProbeFixtureRational `json:"origin_seconds"`
	Tracks        []mediaProbeFixtureTrack  `json:"tracks"`
}

type mediaProbeFixtureProof struct {
	SchemaVersion            string                   `json:"schema_version"`
	TaskID                   string                   `json:"task_id"`
	RequestSHA256            string                   `json:"request_sha256"`
	EnvelopeSHA256           string                   `json:"envelope_sha256"`
	TaskPlanReceiptSHA256    string                   `json:"task_plan_receipt_sha256"`
	PreparationOperationID   string                   `json:"preparation_operation_id"`
	PreparationReceiptSHA256 string                   `json:"preparation_receipt_sha256"`
	PreparationHeaderSHA256  string                   `json:"preparation_header_sha256"`
	EvidenceBytes            string                   `json:"evidence_bytes"`
	EvidenceSHA256           string                   `json:"evidence_sha256"`
	RuntimeManifestBytes     string                   `json:"runtime_manifest_bytes"`
	RuntimeManifestSHA256    string                   `json:"runtime_manifest_sha256"`
	ImageSHA256              string                   `json:"image_sha256"`
	VerifierVersion          string                   `json:"verifier_version"`
	ParserModuleSum          string                   `json:"parser_module_sum"`
	ParserGoModSum           string                   `json:"parser_go_mod_sum"`
	ParserLicenseSHA256      string                   `json:"parser_license_sha256"`
	Clocks                   []mediaProbeFixtureClock `json:"clocks"`
}

func mediaProbeDecodeFixture(t *testing.T, f mediaTestFixture, work media.Work, resolved mediaProbeResolved, inputHash, presentationHash string) mediaProbeDecodeRecord {
	t.Helper()
	now := scheduleNow(t, f.liveTestFixture)
	evidence := media.MediaEvidence{Input: work.Probe.Input, Coverage: "sampled", VerifierVersion: "synthetic-persistence-v1", ImageSHA256: strings.Repeat("f", 64)}
	clocks := []mediaProbeFixtureClock{}
	for _, target := range []media.ProbeTarget{media.SourceTarget, media.DeliveryTarget} {
		duration, trackHash, bytesHash := evidence.Input.SourceDurationMillis, work.Probe.Source.SHA256, work.Probe.Source.SHA256
		if target == media.DeliveryTarget {
			duration, trackHash, bytesHash = evidence.Input.DeliveryDurationMillis, inputHash, presentationHash
		}
		windows, err := media.SampleWindows(duration)
		if err != nil {
			t.Fatal(err)
		}
		clock := mediaProbeFixtureClock{trackHash, mediaProbeFixtureRational{"0", "1"}, []mediaProbeFixtureTrack{
			{"0", "video", mediaProbeFixtureRational{"1", "1000"}, "0", []mediaProbeFixtureFrame{}},
			{"1", "audio", mediaProbeFixtureRational{"1", "1000"}, "0", []mediaProbeFixtureFrame{}},
		}}
		for ordinal, w := range windows {
			first, last := w.StartMillis, w.StartMillis+1000
			video := media.TrackEvidence{State: media.TrackDecoded, Index: 0, Codec: "h264", InputSHA256: trackHash, Frames: 2, FirstFrameMillis: first, LastFrameMillis: last, Width: 320, Height: 240}
			audio := media.TrackEvidence{State: media.TrackDecoded, Index: 1, Codec: "aac", InputSHA256: trackHash, Frames: 2, FirstFrameMillis: first, LastFrameMillis: last, Channels: 2, SampleRate: 48000}
			evidence.Samples = append(evidence.Samples, media.DecodedSample{Target: target, Window: w, BytesSHA256: bytesHash, Video: video, Audio: audio, ObservedAt: now})
			for i := range clock.Tracks {
				samples := "0"
				if i == 1 {
					samples = "1024"
				}
				clock.Tracks[i].Frames = append(clock.Tracks[i].Frames, mediaProbeFixtureFrame{strconv.FormatInt(first, 10), samples, strconv.Itoa(ordinal)}, mediaProbeFixtureFrame{strconv.FormatInt(last, 10), samples, strconv.Itoa(ordinal)})
			}
		}
		clocks = append(clocks, clock)
	}
	result := mediaObserved(work, now)
	result.Probe = &evidence
	if err := media.ValidateResult(work, result, now); err != nil {
		t.Fatal("synthetic persistence-only sample shape", err)
	}
	runtime := []byte(`{"synthetic_persistence_fixture":true,"native_execution":false}`)
	body := mediaProbeFixtureJSON(t, evidence)
	proof := mediaProbeFixtureProof{"1", work.TaskID, work.RequestSHA256, resolved.EnvelopeSHA256, resolved.PlanReceiptSHA256, resolved.Preparation.OperationID, resolved.Preparation.ReceiptSHA256, resolved.Preparation.HeaderSHA256, strconv.Itoa(len(body)), hex.EncodeToString(hashBytes(body)), strconv.Itoa(len(runtime)), hex.EncodeToString(hashBytes(runtime)), evidence.ImageSHA256, evidence.VerifierVersion,
		"h1:qcX5h+kh3RDUQsvWzS0G8NdLquHi6eY3Ap67ywzIjgY=", "h1:9jzVfwCo1+TC6yz+TKDBt9gIshzI9fhVE7M5AhcOSnQ=", "6ab761c390bd51fe7608f0b0d7c1861ea5f1e2d2f1444747d107f9f7ab6645de", clocks}
	return mediaProbeDecodeRecord{evidence, mediaProbeFixtureJSON(t, proof), runtime}
}

func TestDisposableMediaProbePreparationBinding(t *testing.T) {
	f, delivery, work, capability, resolved, _, _ := mediaProbeTaskFixture(t)
	changed := resolved.Record
	changed.LocalPresentation = append(append([]byte{}, changed.LocalPresentation...), ' ')
	if id, err := f.media.mediaPrepareProbe(delivery, resolved.Parent.ParentWork.TaskID, changed); err == nil || id != "" {
		t.Fatal("changed descriptor replaced confirmed preparation", err)
	}
	foreign := work.Probe.Input
	foreign.Binding.Generation++
	if got, err := f.media.mediaResolveProbe(delivery, capability, foreign); err == nil || !reflect.DeepEqual(got, mediaProbeResolved{}) {
		t.Fatal("foreign Stream generation reused content authority", err)
	}
	if dispatch, err := f.media.ClaimDispatch(delivery, work); err == nil || !reflect.DeepEqual(dispatch, media.Dispatch{}) {
		t.Fatal("probe read task acquired provider mutation permission", err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.media_recordings SET visibility_revision=visibility_revision+1 WHERE id=$1", work.Probe.Input.Binding.RecordingID); err != nil {
		t.Fatal(err)
	}
	if err := f.media.mediaRecheckProbe(delivery, capability, work.Probe.Input); err == nil {
		t.Fatal("changed visibility revision retained probe authority")
	}
}

func TestDisposableMediaProbeDecodeRecovery(t *testing.T) {
	f, delivery, work, capability, resolved, inputHash, presentationHash := mediaProbeTaskFixture(t)
	record := mediaProbeDecodeFixture(t, f, work, resolved, inputHash, presentationHash)
	result := mediaObserved(work, scheduleNow(t, f.liveTestFixture))
	result.Probe = &record.Evidence
	if err := f.media.RecordResult(delivery, work, result); err == nil {
		t.Fatal("unretained decode proof became a conclusive probe result")
	}
	f.journal.fail = "applied"
	if receipt, err := f.media.mediaRetainProbeDecode(delivery, capability, record); !errors.Is(err, media.ErrPending) || !reflect.DeepEqual(receipt, mediaProbeDecodeReceipt{}) {
		t.Fatal("unconfirmed proof exposed a confirmed receipt", err)
	}
	f.journal.fail = ""
	pending, err := f.media.mediaResolveProbe(delivery, capability, work.Probe.Input)
	if err != nil || pending.RetainedDecode == nil || pending.RetainedDecode.Receipt != nil || !reflect.DeepEqual(pending.RetainedDecode.Record, record) {
		t.Fatal("original pending proof candidate was lost or restamped", err)
	}
	confirmed, err := f.media.mediaRetainProbeDecode(delivery, capability, record)
	if err != nil || confirmed.OperationID == "" || confirmed.TaskID != work.TaskID || confirmed.ConfirmedAt.IsZero() {
		t.Fatal("exact proof candidate recovery", err)
	}
	if again, err := f.media.mediaRetainProbeDecode(delivery, capability, record); err != nil || !reflect.DeepEqual(again, confirmed) {
		t.Fatal("proof replay changed identity or original confirmation time", err)
	}
	changed := mediaProbeDecodeFixture(t, f, work, resolved, inputHash, presentationHash)
	if reflect.DeepEqual(record, changed) {
		t.Fatal("changed proof control did not change observations")
	}
	if receipt, err := f.media.mediaRetainProbeDecode(delivery, capability, changed); !errors.Is(err, media.ErrConflict) || !reflect.DeepEqual(receipt, mediaProbeDecodeReceipt{}) {
		t.Fatal("new evidence replaced original task proof", err)
	}
	if err := f.media.RecordResult(delivery, work, result); err != nil {
		t.Fatal("conclusive result joining independently confirmed proof", err)
	}
	var proofs, results int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_operations WHERE kind='media_probe_evidence' AND resource_id=$1", work.Probe.Input.Binding.RecordingID).Scan(&proofs); err != nil || proofs != 1 {
		t.Fatal("proof recovery allocated another operation", proofs, err)
	}
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.media_work_results WHERE task_id=$1", work.TaskID).Scan(&results); err != nil || results != 1 {
		t.Fatal("conclusive probe result count", results, err)
	}
	got, err := f.media.mediaResolveProbe(delivery, capability, work.Probe.Input)
	if err != nil || got.RetainedDecode == nil || !reflect.DeepEqual(got.RetainedDecode.Record, record) || !reflect.DeepEqual(got.RetainedDecode.Receipt, &confirmed) {
		t.Fatal("confirmed readback lost exact proof preimages", err)
	}
}

func TestDisposableMediaProbeClockJoins(t *testing.T) {
	f, _, work, _, resolved, inputHash, presentationHash := mediaProbeTaskFixture(t)
	record := mediaProbeDecodeFixture(t, f, work, resolved, inputHash, presentationHash)
	now := scheduleNow(t, f.liveTestFixture)
	if _, err := mediaProbeValidateDecode(resolved, record, now); err != nil {
		t.Fatal("exact clock control", err)
	}
	for _, change := range []string{"preroll_rounds_into_window", "raw_clock_reversed", "foreign_runtime", "foreign_proof_task"} {
		t.Run(change, func(t *testing.T) {
			var proof mediaProbeFixtureProof
			if err := json.Unmarshal(record.Proof, &proof); err != nil {
				t.Fatal(err)
			}
			changed := record
			switch change {
			case "preroll_rounds_into_window":
				track := &proof.Clocks[0].Tracks[0]
				track.TimeBase.Denominator = "1000000"
				for i := range track.Frames {
					pts, err := strconv.ParseInt(track.Frames[i].PTS, 10, 64)
					if err != nil {
						t.Fatal(err)
					}
					track.Frames[i].PTS = strconv.FormatInt(pts*1000, 10)
				}
				first, err := strconv.ParseInt(track.Frames[2].PTS, 10, 64)
				if err != nil {
					t.Fatal(err)
				}
				track.Frames[2].PTS = strconv.FormatInt(first-1, 10)
			case "raw_clock_reversed":
				track := &proof.Clocks[0].Tracks[1]
				track.Frames[0], track.Frames[1] = track.Frames[1], track.Frames[0]
			case "foreign_runtime":
				changed.RuntimeManifest = []byte(`{"different_runtime":true}`)
			case "foreign_proof_task":
				proof.TaskID = uuid.NewString()
			}
			changed.Proof = mediaProbeFixtureJSON(t, proof)
			if _, err := mediaProbeValidateDecode(resolved, changed, now); err == nil {
				t.Fatal("changed clock/provenance accepted")
			}
		})
	}
}

func TestDisposableMediaProbeDescriptorClosure(t *testing.T) {
	f, work, _ := mediaProbeParentFixture(t, nil)
	delivery, _, _ := mediaProbeDeliveryFixture(t, f, work)
	capability, err := f.media.mediaAuthorizeProbePreparation(delivery, work.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	record, _, _, _ := mediaProbePreparationFixture(t, capability.parent)
	for _, change := range []string{"valid", "orphan_manifest", "orphan_acquisition", "duplicate_reference", "unsafe_receipt", "extra_file"} {
		t.Run(change, func(t *testing.T) {
			var selected mediaProbeWireSelected
			var presentation mediaProbeWirePresentation
			if err := json.Unmarshal(record.SelectedDelivery, &selected); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(record.LocalPresentation, &presentation); err != nil {
				t.Fatal(err)
			}
			switch change {
			case "orphan_manifest":
				selected.Manifests = append(selected.Manifests, mediaProbeWireManifest{Role: "audio", ReceiptID: "extra", Bytes: "1", SHA256: strings.Repeat("9", 64)})
			case "orphan_acquisition":
				extra := selected.Blobs[0]
				extra.Acquisition.ReceiptID = "z-extra"
				extra.Acquisition.ReferenceOrdinal = "9"
				selected.Blobs = append(selected.Blobs, extra)
			case "duplicate_reference":
				extra := selected.Blobs[0]
				extra.Acquisition.ReceiptID = "z-extra"
				selected.Blobs = append(selected.Blobs, extra)
			case "unsafe_receipt":
				selected.Blobs[0].Acquisition.ReceiptID = "line\nbreak"
			case "extra_file":
				presentation.Files = append(presentation.Files, mediaProbeWireFile{"unused.mp4", "1", strings.Repeat("9", 64), "mp4"})
			}
			err := mediaProbeDescriptorGraph(selected, presentation)
			if change == "valid" && err != nil {
				t.Fatal("closed graph control", err)
			}
			if change != "valid" && err == nil {
				t.Fatal("unbound descriptor graph accepted")
			}
		})
	}
}

func TestDisposableMediaProbeDiagnosticBudget(t *testing.T) {
	f, delivery, work, capability, resolved, inputHash, presentationHash := mediaProbeTaskFixture(t)
	record := mediaProbeDecodeFixture(t, f, work, resolved, inputHash, presentationHash)
	err := f.media.mediaRead(delivery, work.TaskID, "", func(ctx context.Context, tx pgx.Tx, state mediaState) error {
		for i := 0; i < 30; i++ {
			result := mediaObserved(work, work.CheckedAt.Add(time.Duration(i+1)*time.Nanosecond))
			result.Outcome, result.ReasonCode = media.OutcomeUnknown, "provider_uncertain"
			body, e := mediaResultBody(result)
			if e != nil {
				return e
			}
			if e = mediaAppendObservation(ctx, tx, state, result, body); e != nil {
				return e
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal("retained diagnostics prerequisite", err)
	}
	if got, err := f.media.mediaRetainProbeDecode(delivery, capability, record); err == nil || !reflect.DeepEqual(got, mediaProbeDecodeReceipt{}) {
		t.Fatal("proof retention exceeded shared diagnostic count", err)
	}
	var count int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.media_source_progress WHERE task_id=$1 AND kind='probe_evidence'", work.TaskID).Scan(&count); err != nil || count != 0 {
		t.Fatal("failed proof left a partial candidate", count, err)
	}
}

func TestMediaTransferResultRouting(t *testing.T) {
	at := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	claimAt, observed := at.Add(time.Second), at.Add(2*time.Second)
	for _, step := range []media.TransferStep{media.TransferBegin, media.TransferPart, media.TransferParts, media.TransferComplete} {
		t.Run(string(step), func(t *testing.T) {
			file := live.RecordingFile{Source: live.RecordingIdentity{AccountID: "synthetic-account", OwnerID: "synthetic-owner", MeetingID: "123456789", OccurrenceID: "synthetic-occurrence", FileID: "synthetic-file"}, Layout: media.DefaultLayout, Type: "MP4", Status: "completed", StartsAt: at.Add(-time.Hour), EndsAt: at.Add(-time.Minute), Size: 1024, ObservedAt: at}
			key, _ := media.SourceKey("local", file.Source)
			object := media.ObjectSpec{Environment: "local", SourceKey: key, Bucket: "synthetic-media", Key: "media/sources/local/" + key + "/1", Source: file.Source, SourceValidator: "synthetic-version", Generation: 1, Size: file.Size}
			upload := media.UploadCheckpoint{Object: object, UploadID: "synthetic-upload", Generation: 1}
			part := media.PartReceipt{Number: 1, Offset: 0, Size: file.Size, SHA256: strings.Repeat("a", 64), ETag: "synthetic-part"}
			work := media.Work{TaskID: uuid.NewString(), OperationID: uuid.NewString(), MutationOperationID: uuid.NewString(), ClassID: uuid.NewString(), BatchID: uuid.NewString(), ClassRevision: 1, Revision: 1, Authority: live.Authority{AccountID: uuid.NewString(), Issuer: "https://identity.invalid", Subject: "synthetic-subject"}, CheckedAt: at, Stage: media.StageTransfer}
			work.Transfer = &media.TransferWork{RecordingID: uuid.NewString(), PartID: uuid.NewString(), File: file, Object: object, Step: step}
			cp := media.TransferCheckpoint{TaskID: work.TaskID, OperationID: work.OperationID, Object: object, Upload: upload, Step: step, ObservedAt: observed}
			if step != media.TransferBegin {
				work.Transfer.Upload = &upload
			}
			switch step {
			case media.TransferPart:
				work.Transfer.PartNumber, cp.Part = 1, &part
			case media.TransferParts:
				prefix, _ := media.PartPrefixDigest(object, nil)
				work.Transfer.Batch = &media.PartBatch{FirstPart: 1, LastPart: 1, PrefixSHA256: prefix}
				cp.Parts = []media.PartReceipt{part}
				cp.PrefixSHA256, _ = media.PartPrefixDigest(object, cp.Parts)
			case media.TransferComplete:
				work.Transfer.RetainedParts = []media.PartReceipt{part}
				cp.Completed = &media.ObjectReceipt{Object: object, Version: "synthetic-version", ETag: "synthetic-object", Size: file.Size, ObservedAt: observed}
				cp.ManifestSHA256, _ = media.PartManifestDigest(object, work.Transfer.RetainedParts)
			}
			work.RequestSHA256, _ = media.WorkRequestDigest(work)
			request, err := mediaMakeRequest(work, uuid.NewString(), work.TaskID, "", "")
			if err != nil {
				t.Fatal("synthetic immutable work", err)
			}
			claim := &mediaClaim{2, work.TaskID, work.MutationOperationID, work.RequestSHA256, mediaDigest(request.Plan), claimAt, nil}
			result := mediaObserved(work, observed)
			result.Transfer = &cp
			if err := mediaValidateResult(request, claim, result, observed); err != nil {
				t.Fatal("complete result rejected", err)
			}
			for _, outcome := range []media.Outcome{media.OutcomeUnknown, media.OutcomeHeld, media.OutcomeRejected} {
				r := mediaObserved(work, observed)
				r.Outcome, r.ReasonCode = outcome, "provider_uncertain"
				err := mediaValidateObservation(request, claim, r, observed)
				if outcome == media.OutcomeRejected && !errors.Is(err, media.ErrValidation) || outcome != media.OutcomeRejected && err != nil {
					t.Fatal("provisional routing", outcome, err)
				}
				if err := mediaValidateResult(request, claim, r, observed); !errors.Is(err, media.ErrValidation) {
					t.Fatal("nonconclusive outcome consumed result route", err)
				}
			}
			if err := mediaValidateResult(request, nil, result, observed); !errors.Is(err, media.ErrRecovery) {
				t.Fatal("missing claim accepted", err)
			}
			if step == media.TransferComplete {
				cp.Completed.ObservedAt = at
				if err := mediaValidateResult(request, claim, result, observed); !errors.Is(err, media.ErrValidation) {
					t.Fatal("preclaim nested receipt accepted", err)
				}
			}
		})
	}
}

func mediaVerificationFixture(t *testing.T, size int64) (mediaTestFixture, media.Work) {
	t.Helper()
	f, work := mediaBatchFixture(t, size)
	for range 66 {
		work = mediaClaimWork(t, f, work)
		result := mediaCompleteStep(t, f, work)
		if err := f.media.RecordResult(f.ctx, work, result); err != nil {
			t.Fatal("confirmed transfer stage", err)
		}
		next, err := f.media.mediaPlanSuccessor(f.ctx, work.TaskID)
		if err != nil {
			t.Fatal("derive next work", err)
		}
		if next.Stage == media.StageVerification {
			return f, next
		}
		work = next
	}
	t.Fatal("transfer failed to reach verification")
	return f, media.Work{}
}

func mediaReadbackFixture(t *testing.T, f mediaTestFixture, work media.Work, offset int64) media.ReadbackCheckpoint {
	t.Helper()
	h := sha256.New()
	block := make([]byte, 64<<10)
	for written := int64(0); written < offset; {
		n := min(int64(len(block)), offset-written)
		if _, err := h.Write(block[:n]); err != nil {
			t.Fatal(err)
		}
		written += n
	}
	state, err := h.(encoding.BinaryMarshaler).MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	return media.ReadbackCheckpoint{Object: work.Verification.Object, ManifestSHA256: work.Verification.ManifestSHA256, VerifiedOffset: offset, StateFormat: media.ReadbackStateFormat, SHA256State: state, StateSHA256: hex.EncodeToString(hashBytes(state)), PrefixSHA256: hex.EncodeToString(h.Sum(nil)), ObservedAt: scheduleNow(t, f.liveTestFixture)}
}

func mediaVerifiedFixture(t *testing.T) (mediaTestFixture, media.Work, media.SourceObject) {
	t.Helper()
	f, work := mediaTransferFixture(t, 1024)
	content := sha256.Sum256(make([]byte, 1024))
	for work.Stage == media.StageTransfer {
		work = mediaClaimWork(t, f, work)
		result := mediaCompleteStep(t, f, work)
		if work.Transfer.Step == media.TransferParts {
			result.Transfer.Parts[0].SHA256 = hex.EncodeToString(content[:])
			result.Transfer.PrefixSHA256, _ = media.PartPrefixDigest(work.Transfer.Object, result.Transfer.Parts)
		}
		if err := f.media.RecordResult(f.ctx, work, result); err != nil {
			t.Fatal("source preservation prerequisite", err)
		}
		var err error
		work, err = f.media.mediaPlanSuccessor(f.ctx, work.TaskID)
		if err != nil {
			t.Fatal("source successor prerequisite", err)
		}
	}
	if work.Stage != media.StageVerification {
		t.Fatal("source prerequisite did not reach verification")
	}
	checkpoint := mediaReadbackFixture(t, f, work, 1024)
	if err := f.media.RecordReadback(f.ctx, work, checkpoint); err != nil {
		t.Fatal("independent complete byte readback prerequisite", err)
	}
	result := mediaObserved(work, scheduleNow(t, f.liveTestFixture))
	result.Verification = &media.VerificationResult{Source: media.SourceObject{Receipt: checkpoint.Object, SHA256: checkpoint.PrefixSHA256, VerifiedAt: checkpoint.ObservedAt}, Checkpoint: checkpoint}
	if err := f.media.RecordResult(f.ctx, work, result); err != nil {
		t.Fatal("confirmed source verification prerequisite", err)
	}
	source, err := f.media.mediaSourceVerified(f.ctx, work.TaskID)
	if err != nil || !reflect.DeepEqual(source, result.Verification.Source) || source.SHA256 != hex.EncodeToString(content[:]) {
		t.Fatal("verified source prerequisite", err)
	}
	return f, work, source
}

func TestDisposableMediaVerificationUnknownRecovery(t *testing.T) {
	f, work := mediaVerificationFixture(t, 1024)
	var resultID string
	if err := f.owner.QueryRow(f.ctx, "SELECT result_operation_id FROM app.media_work_requests WHERE task_id=$1", work.TaskID).Scan(&resultID); err != nil {
		t.Fatal(err)
	}
	unknown := mediaObserved(work, scheduleNow(t, f.liveTestFixture))
	unknown.Outcome, unknown.ReasonCode = media.OutcomeUnknown, "provider_uncertain"
	if err := f.media.RecordResult(f.ctx, work, unknown); err != nil {
		t.Fatal("provisional verification observation", err)
	}
	var count int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_operations WHERE id=$1", resultID).Scan(&count); err != nil || count != 0 {
		t.Fatal("verification uncertainty consumed conclusive result identity", count, err)
	}
	if source, err := f.media.mediaSourceVerified(f.ctx, work.TaskID); err == nil || !reflect.DeepEqual(source, media.SourceObject{}) {
		t.Fatal("unknown verification established preserved content")
	}
	checkpoint := mediaReadbackFixture(t, f, work, 1024)
	if err := f.media.RecordReadback(f.ctx, work, checkpoint); err != nil {
		t.Fatal("confirmed final readback", err)
	}
	result := mediaObserved(work, scheduleNow(t, f.liveTestFixture))
	result.Verification = &media.VerificationResult{Source: media.SourceObject{Receipt: checkpoint.Object, SHA256: checkpoint.PrefixSHA256, VerifiedAt: checkpoint.ObservedAt}, Checkpoint: checkpoint}
	for range 2 {
		if err := f.media.RecordResult(f.ctx, work, result); err != nil {
			t.Fatal("exact observed verification after uncertainty", err)
		}
	}
	if source, err := f.media.mediaSourceVerified(f.ctx, work.TaskID); err != nil || !reflect.DeepEqual(source, result.Verification.Source) {
		t.Fatal("conclusive verification missing", err)
	}
}

func TestDisposableMediaReadback(t *testing.T) {
	t.Run("only_confirmed_boundary_can_resume", func(t *testing.T) {
		f, work := mediaVerificationFixture(t, media.ReadbackReceiptBytes+1024)
		small := mediaReadbackFixture(t, f, work, media.TransferPartBytes)
		if err := f.media.RecordReadback(f.ctx, work, small); !errors.Is(err, media.ErrValidation) {
			t.Fatal("8MiB hint received resume authority", err)
		}
		boundary := mediaReadbackFixture(t, f, work, media.ReadbackReceiptBytes)
		f.journal.fail = "applied"
		if err := f.media.RecordReadback(f.ctx, work, boundary); !errors.Is(err, media.ErrPending) {
			t.Fatal("unconfirmed readback", err)
		}
		if got, err := f.media.LoadWork(f.ctx, work.TaskID); err == nil || !reflect.DeepEqual(got, media.Work{}) {
			t.Fatal("unconfirmed SQL checkpoint resumed")
		}
		f.journal.fail = ""
		if err := f.media.RecordReadback(f.ctx, work, boundary); err != nil {
			t.Fatal("exact readback recovery", err)
		}
		fresh, err := f.media.LoadWork(f.ctx, work.TaskID)
		if err != nil || fresh.Verification.Checkpoint == nil || !reflect.DeepEqual(*fresh.Verification.Checkpoint, boundary) {
			t.Fatal("confirmed checkpoint missing or restamped", err)
		}
		changed := boundary
		changed.ObservedAt = scheduleNow(t, f.liveTestFixture)
		if err := f.media.RecordReadback(f.ctx, fresh, changed); !errors.Is(err, media.ErrConflict) {
			t.Fatal("checkpoint observation replaced", err)
		}
		if source, err := f.media.mediaSourceVerified(f.ctx, work.TaskID); err == nil || !reflect.DeepEqual(source, media.SourceObject{}) {
			t.Fatal("partial readback marked verified")
		}
		final := mediaReadbackFixture(t, f, fresh, fresh.Verification.Object.Size)
		if err := f.media.RecordReadback(f.ctx, fresh, final); err != nil {
			t.Fatal("final confirmed boundary", err)
		}
		result := mediaObserved(fresh, scheduleNow(t, f.liveTestFixture))
		result.Verification = &media.VerificationResult{Source: media.SourceObject{Receipt: final.Object, SHA256: final.PrefixSHA256, VerifiedAt: final.ObservedAt}, Checkpoint: final}
		if err := f.media.RecordResult(f.ctx, fresh, result); err != nil {
			t.Fatal("final verification", err)
		}
		source, err := f.media.mediaSourceVerified(f.ctx, work.TaskID)
		if err != nil || !reflect.DeepEqual(source, result.Verification.Source) {
			t.Fatal("independently verified source", err)
		}
	})
}
