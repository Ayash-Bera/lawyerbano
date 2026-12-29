DO $$
BEGIN
 IF (SELECT pg_get_userbyid(extowner) FROM pg_extension WHERE extname='pgmq') IS DISTINCT FROM current_user THEN
  RAISE EXCEPTION 'queue bootstrap requires the extension owner';
 END IF;
END $$;
REVOKE ALL ON SCHEMA pgmq FROM PUBLIC,lawyerbano_runtime,lawyerbano_app,lawyerbano_owner;
GRANT USAGE ON SCHEMA pgmq TO lawyerbano_owner;
REVOKE ALL ON pgmq.meta FROM PUBLIC,lawyerbano_runtime,lawyerbano_app,lawyerbano_owner;
GRANT SELECT ON pgmq.meta TO lawyerbano_owner;
CREATE SCHEMA lawyerbano_bootstrap;
REVOKE ALL ON SCHEMA lawyerbano_bootstrap FROM PUBLIC;
GRANT USAGE ON SCHEMA lawyerbano_bootstrap TO lawyerbano_owner;

CREATE FUNCTION lawyerbano_bootstrap.create_queue(queue_name text) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,pg_temp AS $$
DECLARE q text := 'q_'||queue_name; a text := 'a_'||queue_name; seq text := 'q_'||queue_name||'_msg_id_seq'; extension_owner oid;
BEGIN
 IF queue_name IS NULL OR queue_name NOT IN ('lawyerbano_jobs','lawyerbano_notifications','live_media_ingest','attendance_reports') THEN
  RAISE EXCEPTION 'queue is outside application scope' USING ERRCODE='42501';
 END IF;
 PERFORM pg_advisory_xact_lock(184891,hashtext(queue_name));
 SELECT extowner INTO extension_owner FROM pg_extension WHERE extname='pgmq';
 IF extension_owner IS DISTINCT FROM current_user::regrole::oid
  OR has_schema_privilege('lawyerbano_owner','pgmq','CREATE')
  OR EXISTS(SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
   WHERE n.nspname='pgmq' AND c.relname IN (q,a,seq) AND c.relowner<>extension_owner) THEN
  RAISE EXCEPTION 'queue infrastructure ownership changed';
 END IF;
 PERFORM pgmq.create(queue_name);
 IF queue_name IN ('lawyerbano_jobs','attendance_reports') THEN
  EXECUTE format('ALTER TABLE pgmq.%I ADD COLUMN IF NOT EXISTS last_read_at timestamptz',q);
 END IF;
 EXECUTE format('REVOKE ALL ON pgmq.%I,pgmq.%I FROM PUBLIC,lawyerbano_runtime,lawyerbano_app',q,a);
 EXECUTE format('GRANT SELECT,INSERT,UPDATE,DELETE,TRUNCATE ON pgmq.%I,pgmq.%I TO lawyerbano_owner',q,a);
 EXECUTE format('REVOKE ALL ON SEQUENCE pgmq.%I FROM PUBLIC,lawyerbano_runtime,lawyerbano_app',seq);
 EXECUTE format('GRANT USAGE,SELECT ON SEQUENCE pgmq.%I TO lawyerbano_owner',seq);
END $$;
CREATE FUNCTION lawyerbano_bootstrap.drop_queue(queue_name text) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,pg_temp AS $$
DECLARE extension_owner oid;
BEGIN
 IF queue_name IS NULL OR queue_name NOT IN ('lawyerbano_jobs','lawyerbano_notifications','live_media_ingest','attendance_reports') THEN
  RAISE EXCEPTION 'queue is outside application scope' USING ERRCODE='42501';
 END IF;
 PERFORM pg_advisory_xact_lock(184891,hashtext(queue_name));
 SELECT extowner INTO extension_owner FROM pg_extension WHERE extname='pgmq';
 IF extension_owner IS DISTINCT FROM current_user::regrole::oid
  OR has_schema_privilege('lawyerbano_owner','pgmq','CREATE')
  OR EXISTS(SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
   WHERE n.nspname='pgmq' AND c.relname IN ('q_'||queue_name,'a_'||queue_name,'q_'||queue_name||'_msg_id_seq')
   AND c.relowner<>extension_owner) THEN
  RAISE EXCEPTION 'queue infrastructure ownership changed';
 END IF;
 RETURN pgmq.drop_queue(queue_name);
END $$;
REVOKE ALL ON FUNCTION lawyerbano_bootstrap.create_queue(text),lawyerbano_bootstrap.drop_queue(text) FROM PUBLIC,lawyerbano_runtime,lawyerbano_app;
GRANT EXECUTE ON FUNCTION lawyerbano_bootstrap.create_queue(text),lawyerbano_bootstrap.drop_queue(text) TO lawyerbano_owner;
