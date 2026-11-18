CREATE TABLE app.media_retention_batches (
 batch_id uuid PRIMARY KEY REFERENCES app.batches(id),
 obligation_revision bigint NOT NULL DEFAULT 1 CHECK(obligation_revision BETWEEN 1 AND 9007199254740991),
 hold_revision bigint NOT NULL DEFAULT 1 CHECK(hold_revision BETWEEN 1 AND 9007199254740991)
);
CREATE TABLE app.media_recordings (
 id uuid PRIMARY KEY,
 class_id uuid NOT NULL REFERENCES app.classes(id),
 class_revision bigint NOT NULL CHECK(class_revision BETWEEN 1 AND 9007199254740991),
 batch_id uuid NOT NULL REFERENCES app.media_retention_batches(batch_id),
 environment text NOT NULL CHECK(environment ~ '^[A-Za-z0-9._-]{1,64}$'),
 provider_account_id text NOT NULL CHECK(octet_length(provider_account_id) BETWEEN 1 AND 256),
 owner_id text NOT NULL CHECK(octet_length(owner_id) BETWEEN 1 AND 256),
 meeting_id text NOT NULL CHECK(octet_length(meeting_id) BETWEEN 1 AND 256),
 occurrence_id text NOT NULL CHECK(octet_length(occurrence_id) BETWEEN 1 AND 2048),
 revision bigint NOT NULL DEFAULT 1 CHECK(revision BETWEEN 1 AND 9007199254740991),
 visibility_revision bigint NOT NULL DEFAULT 1 CHECK(visibility_revision BETWEEN 1 AND 9007199254740991),
 visible boolean NOT NULL DEFAULT false, removed boolean NOT NULL DEFAULT false,
 source_operation_id uuid NOT NULL REFERENCES app.live_operations(id),
 change_operation_id uuid NOT NULL REFERENCES app.live_operations(id),
 UNIQUE(environment,provider_account_id,occurrence_id),
 CHECK(NOT removed OR NOT visible)
);
CREATE INDEX media_recording_class ON app.media_recordings(class_id,class_revision);
CREATE INDEX media_recording_batch ON app.media_recordings(batch_id,id);
CREATE INDEX media_recording_source ON app.media_recordings(source_operation_id);
CREATE INDEX media_recording_change ON app.media_recordings(change_operation_id);
CREATE TABLE app.media_work_requests (
 task_id uuid PRIMARY KEY,
 operation_id uuid NOT NULL REFERENCES app.live_operations(id),
 mutation_id uuid NOT NULL,
 class_id uuid NOT NULL REFERENCES app.classes(id),
 class_revision bigint NOT NULL CHECK(class_revision BETWEEN 1 AND 9007199254740991),
 batch_id uuid NOT NULL REFERENCES app.media_retention_batches(batch_id),
 revision bigint NOT NULL CHECK(revision BETWEEN 1 AND 9007199254740991),
 stage text NOT NULL CHECK(stage IN('discovery','transfer','verification','encoding','reconciliation','probe','retention')),
 event_receipt_id uuid NOT NULL REFERENCES app.live_webhook_receipts(id),
 predecessor_id uuid REFERENCES app.media_work_requests(task_id),
 predecessor_result_id uuid,
 predecessor_claim_id uuid,
 plan_receipt_id uuid REFERENCES app.live_operations(id),
 root_task_id uuid NOT NULL REFERENCES app.media_work_requests(task_id),
 source_generation bigint CHECK(source_generation BETWEEN 1 AND 9007199254740991),
 step text CHECK(step IN('begin','parts','complete')),
 first_part integer CHECK(first_part BETWEEN 1 AND 2048),
 last_part integer CHECK(last_part BETWEEN first_part AND least(2048,first_part+31)),
 prefix_sha256 text CHECK(prefix_sha256 ~ '^[0-9a-f]{64}$'),
 natural_sha256 text NOT NULL UNIQUE CHECK(natural_sha256 ~ '^[0-9a-f]{64}$'),
 snapshot_at timestamptz NOT NULL,
 request_sha256 text NOT NULL CHECK(request_sha256 ~ '^[0-9a-f]{64}$'),
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 4194304),
 body_sha256 bytea NOT NULL CHECK(octet_length(body_sha256)=32),
 result_operation_id uuid NOT NULL UNIQUE,
 claim_body bytea CHECK(octet_length(claim_body) BETWEEN 1 AND 4194304),
 claim_body_sha256 bytea CHECK(octet_length(claim_body_sha256)=32),
 result_body bytea CHECK(octet_length(result_body) BETWEEN 1 AND 4194304),
 result_body_sha256 bytea CHECK(octet_length(result_body_sha256)=32),
 UNIQUE(task_id,operation_id),
 UNIQUE(task_id,mutation_id),
 UNIQUE(task_id,result_operation_id),
 CHECK((predecessor_id IS NULL AND predecessor_result_id IS NULL AND predecessor_claim_id IS NULL) OR
       (predecessor_id IS NOT NULL AND ((predecessor_result_id IS NOT NULL)::integer+(predecessor_claim_id IS NOT NULL)::integer)=1)),
 CHECK(predecessor_claim_id IS NULL OR (stage='reconciliation' AND plan_receipt_id IS NOT NULL)),
 CHECK((step='parts') IS NOT TRUE OR (first_part IS NOT NULL AND last_part IS NOT NULL AND prefix_sha256 IS NOT NULL)),
 CHECK(step IS NOT DISTINCT FROM 'parts' OR (first_part IS NULL AND last_part IS NULL AND prefix_sha256 IS NULL)),
 CHECK((claim_body IS NULL)=(claim_body_sha256 IS NULL)),
 CHECK((result_body IS NULL)=(result_body_sha256 IS NULL))
);
CREATE UNIQUE INDEX media_plan_root ON app.media_work_requests(operation_id) WHERE task_id=root_task_id;
CREATE INDEX media_work_operation ON app.media_work_requests(operation_id);
CREATE INDEX media_work_root ON app.media_work_requests(root_task_id);
CREATE INDEX media_work_class ON app.media_work_requests(class_id,class_revision);
CREATE INDEX media_work_batch ON app.media_work_requests(batch_id);
CREATE INDEX media_work_event ON app.media_work_requests(event_receipt_id);
CREATE INDEX media_work_predecessor ON app.media_work_requests(predecessor_id);
CREATE INDEX media_work_mutation ON app.media_work_requests(mutation_id);
CREATE TABLE app.media_work_claims (
 operation_id uuid PRIMARY KEY REFERENCES app.live_operations(id),
 task_id uuid NOT NULL UNIQUE REFERENCES app.media_work_requests(task_id),
 mutation_id uuid NOT NULL UNIQUE,
 claimed_at timestamptz NOT NULL,
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 4194304),
 body_sha256 bytea NOT NULL CHECK(octet_length(body_sha256)=32),
 UNIQUE(task_id,operation_id),
 CHECK(operation_id=mutation_id),
 FOREIGN KEY(task_id,mutation_id) REFERENCES app.media_work_requests(task_id,mutation_id)
);
CREATE TABLE app.media_work_results (
 operation_id uuid PRIMARY KEY REFERENCES app.live_operations(id),
 task_id uuid NOT NULL UNIQUE REFERENCES app.media_work_requests(task_id),
 observed_at timestamptz NOT NULL,
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 4194304),
 body_sha256 bytea NOT NULL CHECK(octet_length(body_sha256)=32),
 FOREIGN KEY(task_id,operation_id) REFERENCES app.media_work_requests(task_id,result_operation_id)
);
ALTER TABLE app.media_work_requests ADD FOREIGN KEY(predecessor_id,predecessor_claim_id) REFERENCES app.media_work_claims(task_id,operation_id);
CREATE INDEX media_work_predecessor_claim ON app.media_work_requests(predecessor_claim_id);
CREATE INDEX media_work_plan_receipt ON app.media_work_requests(plan_receipt_id);
ALTER TABLE app.media_work_requests ADD FOREIGN KEY(predecessor_result_id) REFERENCES app.media_work_results(operation_id);
CREATE INDEX media_work_predecessor_result ON app.media_work_requests(predecessor_result_id);
CREATE TABLE app.media_sources (
 id uuid PRIMARY KEY, recording_id uuid NOT NULL REFERENCES app.media_recordings(id),
 environment text NOT NULL CHECK(environment ~ '^[A-Za-z0-9._-]{1,64}$'),
 source_key text NOT NULL CHECK(source_key ~ '^[0-9a-f]{64}$'),
 source_generation bigint NOT NULL CHECK(source_generation BETWEEN 1 AND 9007199254740991),
 size_bytes bigint NOT NULL CHECK(size_bytes BETWEEN 1 AND 17179869184),
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 65536),
 body_sha256 bytea NOT NULL CHECK(octet_length(body_sha256)=32),
 discovery_operation_id uuid NOT NULL REFERENCES app.media_work_results(operation_id),
 receipt_operation_id uuid REFERENCES app.media_work_results(operation_id),
 verification_operation_id uuid REFERENCES app.media_work_results(operation_id),
 UNIQUE(environment,source_key,source_generation), UNIQUE(id,recording_id,source_generation),
 CHECK(verification_operation_id IS NULL OR receipt_operation_id IS NOT NULL)
);
CREATE INDEX media_source_recording ON app.media_sources(recording_id);
CREATE INDEX media_source_discovery ON app.media_sources(discovery_operation_id);
CREATE INDEX media_source_receipt ON app.media_sources(receipt_operation_id);
CREATE INDEX media_source_verification ON app.media_sources(verification_operation_id);
CREATE TABLE app.media_recording_parts (
 id uuid PRIMARY KEY, recording_id uuid NOT NULL REFERENCES app.media_recordings(id),
 sequence bigint NOT NULL CHECK(sequence BETWEEN 1 AND 256),
 source_id uuid NOT NULL,
 source_generation bigint NOT NULL CHECK(source_generation BETWEEN 1 AND 9007199254740991),
 stream_generation bigint CHECK(stream_generation BETWEEN 1 AND 9007199254740991),
 revision bigint NOT NULL DEFAULT 1 CHECK(revision BETWEEN 1 AND 9007199254740991),
 change_operation_id uuid NOT NULL REFERENCES app.live_operations(id),
 UNIQUE(recording_id,sequence), FOREIGN KEY(source_id,recording_id,source_generation) REFERENCES app.media_sources(id,recording_id,source_generation)
);
CREATE INDEX media_part_source ON app.media_recording_parts(source_id,recording_id);
CREATE INDEX media_part_change ON app.media_recording_parts(change_operation_id);
CREATE TABLE app.media_source_progress (
 id text PRIMARY KEY CHECK(id ~ '^[0-9a-f]{64}$'),
 task_id uuid NOT NULL REFERENCES app.media_work_requests(task_id),
 kind text NOT NULL CHECK(kind IN('checkpoint','observation','capacity','probe_header','probe_descriptor','probe_evidence')),
 phase text NOT NULL DEFAULT 'transfer' CHECK(phase IN('transfer','read','preflight','postclaim')),
 claim_operation_id uuid REFERENCES app.media_work_claims(operation_id),
 claim_task_id uuid,
 receipt_operation_id uuid REFERENCES app.live_operations(id),
 candidate_operation_id uuid,
 chunk_kind text,
 chunk_count integer,
 total_bytes integer,
 request_sha256 text NOT NULL CHECK(request_sha256 ~ '^[0-9a-f]{64}$'),
 step text NOT NULL CHECK(step IN('begin','parts','complete','discovery','verification','encoding','reconciliation','probe','retention')),
 part_number integer NOT NULL CHECK(part_number BETWEEN 0 AND 2048),
 operation_id uuid NOT NULL,
 object_sha256 text NOT NULL CHECK(object_sha256 ~ '^[0-9a-f]{64}$'),
 manifest_sha256 text CHECK(manifest_sha256 ~ '^[0-9a-f]{64}$'),
 observed_at timestamptz NOT NULL,
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 4194304),
 body_sha256 bytea NOT NULL CHECK(octet_length(body_sha256)=32),
 FOREIGN KEY(task_id,operation_id) REFERENCES app.media_work_requests(task_id,operation_id),
 FOREIGN KEY(claim_task_id,claim_operation_id) REFERENCES app.media_work_claims(task_id,operation_id),
 CHECK((claim_task_id IS NULL)=(claim_operation_id IS NULL)),
 CHECK(phase<>'transfer' OR (claim_task_id=task_id AND claim_operation_id IS NOT NULL AND step IN('begin','parts','complete'))),
 CHECK(phase<>'postclaim' OR claim_operation_id IS NOT NULL),
 CHECK(phase NOT IN('read','preflight') OR claim_operation_id IS NULL),
 CHECK((kind='capacity')=(receipt_operation_id IS NOT NULL)),
 CHECK((kind IN('probe_header','probe_descriptor','probe_evidence'))=(candidate_operation_id IS NOT NULL)),
 CHECK(candidate_operation_id IS NULL OR (chunk_kind IS NOT NULL AND chunk_count IS NOT NULL AND total_bytes IS NOT NULL)),
 CHECK(kind NOT IN('probe_header','probe_descriptor','probe_evidence') OR (phase='read' AND claim_operation_id IS NULL AND receipt_operation_id IS NULL)),
 CHECK((kind='probe_descriptor' AND chunk_kind IN('selected_delivery','local_presentation') AND chunk_count BETWEEN 1 AND 8 AND part_number BETWEEN 0 AND chunk_count-1 AND total_bytes BETWEEN 1 AND 8388608 AND octet_length(body)<=1048576) OR
       (kind='probe_evidence' AND chunk_kind IN('evidence','proof','runtime','commitment') AND part_number=0 AND chunk_count=1 AND total_bytes=octet_length(body) AND octet_length(body)<=1048576) OR
       (kind='probe_header' AND chunk_kind='header' AND part_number=0 AND chunk_count=1 AND total_bytes=octet_length(body) AND octet_length(body)<=65536) OR
       (kind IN('checkpoint','observation','capacity') AND part_number=0 AND chunk_kind IS NULL AND chunk_count IS NULL AND total_bytes IS NULL)),
 CHECK(kind<>'checkpoint' OR step<>'complete' OR manifest_sha256 IS NOT NULL)
);
CREATE INDEX media_progress_task ON app.media_source_progress(task_id,observed_at,id);
CREATE INDEX media_progress_claim ON app.media_source_progress(claim_operation_id);
CREATE UNIQUE INDEX media_progress_chunk ON app.media_source_progress(task_id,candidate_operation_id,chunk_kind,part_number) WHERE candidate_operation_id IS NOT NULL;
CREATE TABLE app.media_readback_checkpoints (
 task_id uuid NOT NULL REFERENCES app.media_work_requests(task_id),
 verified_offset bigint NOT NULL CHECK(verified_offset BETWEEN 1 AND 17179869184),
 object_sha256 text NOT NULL CHECK(object_sha256 ~ '^[0-9a-f]{64}$'),
 manifest_sha256 text NOT NULL CHECK(manifest_sha256 ~ '^[0-9a-f]{64}$'),
 state_format text NOT NULL CHECK(state_format='go-sha256-binary-v1'),
 state_sha256 text NOT NULL CHECK(state_sha256 ~ '^[0-9a-f]{64}$'),
 prefix_sha256 text NOT NULL CHECK(prefix_sha256 ~ '^[0-9a-f]{64}$'),
 observed_at timestamptz NOT NULL,
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 65536),
 body_sha256 bytea NOT NULL CHECK(octet_length(body_sha256)=32),
 operation_id uuid NOT NULL UNIQUE,
 receipt_operation_id uuid UNIQUE REFERENCES app.live_operations(id),
 previous_operation_id uuid REFERENCES app.live_operations(id),
 CHECK(receipt_operation_id IS NULL OR receipt_operation_id=operation_id),
 PRIMARY KEY(task_id,verified_offset)
);
CREATE INDEX media_readback_previous ON app.media_readback_checkpoints(previous_operation_id);
CREATE TABLE app.media_assets (
 id uuid PRIMARY KEY, part_id uuid NOT NULL REFERENCES app.media_recording_parts(id),
 stream_account_id text NOT NULL CHECK(octet_length(stream_account_id) BETWEEN 1 AND 256),
 uid text NOT NULL CHECK(uid ~ '^[0-9a-f]{32}$'),
 generation bigint NOT NULL CHECK(generation BETWEEN 1 AND 9007199254740991),
 source_id uuid NOT NULL REFERENCES app.media_sources(id),
 source_generation bigint NOT NULL CHECK(source_generation BETWEEN 1 AND 9007199254740991),
 source_sha256 text NOT NULL CHECK(source_sha256 ~ '^[0-9a-f]{64}$'),
 copy_operation_id uuid NOT NULL REFERENCES app.media_work_claims(operation_id),
 origin_task_id uuid NOT NULL REFERENCES app.media_work_requests(task_id),
 origin_envelope_sha256 text NOT NULL CHECK(origin_envelope_sha256 ~ '^[0-9a-f]{64}$'),
 source_plan_operation_id uuid NOT NULL REFERENCES app.live_operations(id),
 original_claimed_at timestamptz NOT NULL,
 initial_observation_operation_id uuid NOT NULL REFERENCES app.media_work_results(operation_id),
 FOREIGN KEY(origin_task_id,copy_operation_id) REFERENCES app.media_work_claims(task_id,operation_id),
 marker text NOT NULL CHECK(octet_length(marker) BETWEEN 1 AND 256),
 observation_operation_id uuid NOT NULL REFERENCES app.media_work_results(operation_id),
 probe_operation_id uuid REFERENCES app.media_work_results(operation_id),
 UNIQUE(stream_account_id,uid), UNIQUE(part_id,generation)
);
CREATE INDEX media_asset_source ON app.media_assets(source_id);
CREATE INDEX media_asset_origin ON app.media_assets(origin_task_id);
CREATE INDEX media_asset_plan ON app.media_assets(source_plan_operation_id);
CREATE INDEX media_asset_initial_observation ON app.media_assets(initial_observation_operation_id);
CREATE INDEX media_asset_copy ON app.media_assets(copy_operation_id);
CREATE INDEX media_asset_observation ON app.media_assets(observation_operation_id);
CREATE INDEX media_asset_probe ON app.media_assets(probe_operation_id);
CREATE TABLE app.media_retention_anchors (
 id uuid PRIMARY KEY, batch_id uuid NOT NULL REFERENCES app.media_retention_batches(batch_id),
 source_key text NOT NULL CHECK(source_key ~ '^[0-9a-f]{64}$'),
 generation bigint NOT NULL CHECK(generation BETWEEN 1 AND 9007199254740991),
 hold_revision bigint NOT NULL CHECK(hold_revision BETWEEN 1 AND 9007199254740991),
 obligation_revision bigint NOT NULL CHECK(obligation_revision BETWEEN 1 AND 9007199254740991),
 state text NOT NULL CHECK(state IN('retained','deletion_approved','deletion_claimed','deletion_unknown','deletion_confirmed')),
 claim_operation_id uuid REFERENCES app.media_work_claims(operation_id), claimed_at timestamptz,
 replacement_source_key text CHECK(replacement_source_key ~ '^[0-9a-f]{64}$' AND replacement_source_key<>source_key),
 change_operation_id uuid NOT NULL REFERENCES app.live_operations(id),
 UNIQUE(batch_id,source_key,generation),
 CHECK((claim_operation_id IS NULL)=(claimed_at IS NULL)),
 CHECK((state IN('deletion_claimed','deletion_unknown','deletion_confirmed'))=(claim_operation_id IS NOT NULL))
);
CREATE INDEX media_anchor_claim ON app.media_retention_anchors(claim_operation_id);
CREATE INDEX media_anchor_change ON app.media_retention_anchors(change_operation_id);
CREATE FUNCTION app.protect_media_history() RETURNS trigger
LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN RAISE EXCEPTION 'media history is immutable'; END $$;
REVOKE ALL ON FUNCTION app.protect_media_history() FROM PUBLIC;
CREATE FUNCTION app.protect_media_projection() RETURNS trigger
LANGUAGE plpgsql SET search_path=pg_catalog AS $$
DECLARE mutable text[];
BEGIN
 IF TG_OP='DELETE' THEN RAISE EXCEPTION 'media history cannot be deleted'; END IF;
 CASE TG_TABLE_NAME
 WHEN 'media_retention_batches' THEN
  mutable:=ARRAY['hold_revision','obligation_revision'];
  IF NEW.hold_revision<OLD.hold_revision OR NEW.obligation_revision<OLD.obligation_revision THEN RAISE EXCEPTION 'media fence cannot regress'; END IF;
 WHEN 'media_recordings' THEN
  mutable:=ARRAY['revision','visibility_revision','visible','removed','change_operation_id'];
  IF NEW.revision<OLD.revision OR NEW.visibility_revision<OLD.visibility_revision OR OLD.removed AND NOT NEW.removed THEN RAISE EXCEPTION 'media recording cannot regress'; END IF;
 WHEN 'media_work_requests' THEN
  mutable:=ARRAY['claim_body','claim_body_sha256','result_body','result_body_sha256'];
  IF OLD.claim_body IS NOT NULL AND (NEW.claim_body IS DISTINCT FROM OLD.claim_body OR NEW.claim_body_sha256 IS DISTINCT FROM OLD.claim_body_sha256) OR OLD.result_body IS NOT NULL AND (NEW.result_body IS DISTINCT FROM OLD.result_body OR NEW.result_body_sha256 IS DISTINCT FROM OLD.result_body_sha256) THEN RAISE EXCEPTION 'media candidate is immutable'; END IF;
 WHEN 'media_readback_checkpoints' THEN
  mutable:=ARRAY['receipt_operation_id'];
  IF OLD.receipt_operation_id IS NOT NULL AND NEW.receipt_operation_id IS DISTINCT FROM OLD.receipt_operation_id THEN RAISE EXCEPTION 'media readback receipt is immutable'; END IF;
 WHEN 'media_sources' THEN
  mutable:=ARRAY['receipt_operation_id','verification_operation_id'];
  IF OLD.receipt_operation_id IS NOT NULL AND NEW.receipt_operation_id IS DISTINCT FROM OLD.receipt_operation_id OR OLD.verification_operation_id IS NOT NULL AND NEW.verification_operation_id IS DISTINCT FROM OLD.verification_operation_id THEN RAISE EXCEPTION 'media source evidence is immutable'; END IF;
 WHEN 'media_recording_parts' THEN
  mutable:=ARRAY['source_id','source_generation','stream_generation','revision','change_operation_id'];
  IF NEW.revision<OLD.revision OR NEW.source_generation<OLD.source_generation OR OLD.stream_generation IS NOT NULL AND (NEW.stream_generation IS NULL OR NEW.stream_generation<OLD.stream_generation) THEN RAISE EXCEPTION 'media generation cannot regress'; END IF;
 WHEN 'media_assets' THEN mutable:=ARRAY['observation_operation_id','probe_operation_id'];
 WHEN 'media_retention_anchors' THEN
  mutable:=ARRAY['hold_revision','obligation_revision','state','claim_operation_id','claimed_at','replacement_source_key','change_operation_id'];
  IF NEW.hold_revision<OLD.hold_revision OR NEW.obligation_revision<OLD.obligation_revision OR OLD.claim_operation_id IS NOT NULL AND (NEW.claim_operation_id IS DISTINCT FROM OLD.claim_operation_id OR NEW.claimed_at IS DISTINCT FROM OLD.claimed_at) OR OLD.state='deletion_confirmed' AND NEW.state<>OLD.state THEN RAISE EXCEPTION 'media retention evidence cannot regress'; END IF;
 ELSE RAISE EXCEPTION 'unknown media projection';
 END CASE;
 IF to_jsonb(NEW)-mutable IS DISTINCT FROM to_jsonb(OLD)-mutable THEN RAISE EXCEPTION 'media identity is immutable'; END IF;
 RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION app.protect_media_projection() FROM PUBLIC;
DO $$
DECLARE tab text;
BEGIN
 FOREACH tab IN ARRAY ARRAY['media_work_claims','media_work_results','media_source_progress'] LOOP
  EXECUTE format('CREATE TRIGGER immutable_media BEFORE UPDATE OR DELETE ON app.%I FOR EACH ROW EXECUTE FUNCTION app.protect_media_history()',tab);
 END LOOP;
 FOREACH tab IN ARRAY ARRAY['media_retention_batches','media_recordings','media_work_requests','media_sources','media_recording_parts','media_assets','media_retention_anchors','media_readback_checkpoints'] LOOP
  EXECUTE format('CREATE TRIGGER media_projection_identity BEFORE UPDATE OR DELETE ON app.%I FOR EACH ROW EXECUTE FUNCTION app.protect_media_projection()',tab);
 END LOOP;
 FOREACH tab IN ARRAY ARRAY['media_recordings','media_recording_parts','media_sources','media_source_progress','media_readback_checkpoints','media_assets','media_work_requests','media_work_claims','media_work_results','media_retention_batches','media_retention_anchors'] LOOP
  EXECUTE format('ALTER TABLE app.%I ENABLE ROW LEVEL SECURITY',tab);
  EXECUTE format('ALTER TABLE app.%I FORCE ROW LEVEL SECURITY',tab);
  EXECUTE format('REVOKE ALL ON app.%I FROM PUBLIC',tab);
  EXECUTE format('CREATE POLICY runtime_media ON app.%I TO lawyerbano_runtime USING(true) WITH CHECK(true)',tab);
  EXECUTE format('CREATE POLICY owner_media ON app.%I TO lawyerbano_owner USING(true) WITH CHECK(true)',tab);
  EXECUTE format('GRANT SELECT,INSERT ON app.%I TO lawyerbano_runtime',tab);
  EXECUTE format('CREATE TRIGGER media_revision AFTER INSERT OR UPDATE ON app.%I FOR EACH ROW EXECUTE FUNCTION app.bump_live_revision()',tab);
 END LOOP;
END $$;
GRANT UPDATE(hold_revision,obligation_revision) ON app.media_retention_batches TO lawyerbano_runtime;
GRANT UPDATE(revision,visibility_revision,visible,removed,change_operation_id) ON app.media_recordings TO lawyerbano_runtime;
GRANT UPDATE(claim_body,claim_body_sha256,result_body,result_body_sha256) ON app.media_work_requests TO lawyerbano_runtime;
GRANT UPDATE(receipt_operation_id) ON app.media_readback_checkpoints TO lawyerbano_runtime;
GRANT UPDATE(receipt_operation_id,verification_operation_id) ON app.media_sources TO lawyerbano_runtime;
GRANT UPDATE(source_id,source_generation,stream_generation,revision,change_operation_id) ON app.media_recording_parts TO lawyerbano_runtime;
GRANT UPDATE(observation_operation_id,probe_operation_id) ON app.media_assets TO lawyerbano_runtime;
GRANT UPDATE(hold_revision,obligation_revision,state,claim_operation_id,claimed_at,replacement_source_key,change_operation_id) ON app.media_retention_anchors TO lawyerbano_runtime;
