CREATE TABLE app.followup_exports (
 id uuid PRIMARY KEY, actor_id uuid NOT NULL REFERENCES app.accounts(id), request_hash bytea NOT NULL CHECK(octet_length(request_hash)=32),
 scope_kind text NOT NULL CHECK(scope_kind IN('platform','course','batch')), course_id uuid REFERENCES app.courses(id), batch_id uuid,
 query bytea NOT NULL CHECK(octet_length(query)<=4096), proof bytea NOT NULL CHECK(octet_length(proof)<=4096),
 as_of timestamptz NOT NULL, expires_at timestamptz NOT NULL CHECK(expires_at>as_of AND expires_at<=as_of+interval '1 day'),
 row_count integer NOT NULL CHECK(row_count BETWEEN 0 AND 500), csv bytea NOT NULL CHECK(octet_length(csv)<=1048576), csv_hash bytea NOT NULL CHECK(octet_length(csv_hash)=32),
 UNIQUE(id,actor_id), FOREIGN KEY(batch_id,course_id) REFERENCES app.batches(id,course_id),
 CHECK((scope_kind='platform' AND course_id IS NULL AND batch_id IS NULL) OR (scope_kind='course' AND course_id IS NOT NULL AND batch_id IS NULL) OR (scope_kind='batch' AND course_id IS NOT NULL AND batch_id IS NOT NULL))
);
CREATE INDEX followup_exports_actor ON app.followup_exports(actor_id,id);
CREATE INDEX followup_exports_course ON app.followup_exports(course_id,id);
CREATE INDEX followup_exports_batch ON app.followup_exports(batch_id,course_id);
CREATE TABLE app.followup_export_rows (
 export_id uuid NOT NULL, actor_id uuid NOT NULL, ordinal integer NOT NULL CHECK(ordinal BETWEEN 0 AND 499),
 source_kind text NOT NULL CHECK(source_kind IN('callback','account')), source_id uuid NOT NULL,
 callback_id uuid REFERENCES app.callback_requests(id), account_id uuid REFERENCES app.accounts(id),
 PRIMARY KEY(export_id,source_kind,source_id), UNIQUE(export_id,ordinal),
 FOREIGN KEY(export_id,actor_id) REFERENCES app.followup_exports(id,actor_id),
 CHECK((source_kind='callback' AND callback_id=source_id AND callback_id IS NOT NULL AND account_id IS NULL) OR (source_kind='account' AND account_id=source_id AND account_id IS NOT NULL AND callback_id IS NULL))
);
CREATE INDEX followup_export_rows_actor ON app.followup_export_rows(actor_id,export_id);
CREATE INDEX followup_export_rows_callback ON app.followup_export_rows(callback_id);
CREATE INDEX followup_export_rows_account ON app.followup_export_rows(account_id);
CREATE TABLE app.followup_read_markers (
 actor_id uuid NOT NULL REFERENCES app.accounts(id), event_id text NOT NULL CHECK(length(event_id) BETWEEN 38 AND 50),
 version text NOT NULL CHECK(version ~ '^[0-9a-f]{64}$'), revision bigint NOT NULL CHECK(revision BETWEEN 1 AND 9007199254740991),
 is_read boolean NOT NULL, updated_at timestamptz NOT NULL DEFAULT clock_timestamp(), PRIMARY KEY(actor_id,event_id)
);
CREATE TABLE app.followup_read_history (
 actor_id uuid NOT NULL REFERENCES app.accounts(id), command_key uuid NOT NULL,
 event_id text NOT NULL, request_hash bytea NOT NULL CHECK(octet_length(request_hash)=32),
 result bytea NOT NULL CHECK(octet_length(result)<=4096), created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(actor_id,command_key), FOREIGN KEY(actor_id,event_id) REFERENCES app.followup_read_markers(actor_id,event_id)
);
CREATE INDEX followup_read_history_event ON app.followup_read_history(actor_id,event_id);
GRANT SELECT,INSERT ON app.followup_exports,app.followup_export_rows,app.followup_read_markers,app.followup_read_history TO lawyerbano_runtime;
GRANT UPDATE(version,revision,is_read,updated_at) ON app.followup_read_markers TO lawyerbano_runtime;
DO $$ DECLARE t text; BEGIN
 FOREACH t IN ARRAY ARRAY['followup_exports','followup_export_rows','followup_read_markers','followup_read_history'] LOOP
  EXECUTE format('ALTER TABLE app.%I ENABLE ROW LEVEL SECURITY',t);
  EXECUTE format('ALTER TABLE app.%I FORCE ROW LEVEL SECURITY',t);
  EXECUTE format('CREATE POLICY %I ON app.%I TO lawyerbano_runtime USING(actor_id=nullif(current_setting(''app.followup_actor'',true),'''')::uuid) WITH CHECK(actor_id=nullif(current_setting(''app.followup_actor'',true),'''')::uuid)',t||'_actor',t);
  IF t<>'followup_read_markers' THEN
   EXECUTE format('CREATE TRIGGER %I BEFORE UPDATE OR DELETE ON app.%I FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version()',t||'_immutable',t);
  END IF;
 END LOOP;
END $$;
CREATE FUNCTION app.followup_marker_transition() RETURNS trigger
LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
 IF (NEW.actor_id,NEW.event_id) IS DISTINCT FROM (OLD.actor_id,OLD.event_id) OR NEW.revision<>OLD.revision+1 OR NEW.updated_at<OLD.updated_at THEN
  RAISE EXCEPTION 'invalid read marker transition';
 END IF;
 RETURN NEW;
END;
$$;
REVOKE ALL ON FUNCTION app.followup_marker_transition() FROM PUBLIC;
CREATE TRIGGER followup_marker_transition BEFORE UPDATE ON app.followup_read_markers FOR EACH ROW EXECUTE FUNCTION app.followup_marker_transition();
