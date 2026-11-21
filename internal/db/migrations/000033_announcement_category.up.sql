ALTER TABLE app.announcement_commands ADD CONSTRAINT announcement_command_binding UNIQUE(actor_id,command_key,announcement_id,request_hash);
ALTER TABLE app.announcement_publications
 ADD COLUMN category text CHECK(category IN('operational','promotional')),
 ADD COLUMN command_key uuid,
 ADD COLUMN request_hash bytea CHECK(octet_length(request_hash)=32),
 ADD COLUMN canonical_body bytea CHECK(octet_length(canonical_body) BETWEEN 1 AND 32768),
 ADD COLUMN body_hash bytea CHECK(octet_length(body_hash)=32 AND body_hash=sha256(canonical_body)),
 ADD CONSTRAINT announcement_classification_complete CHECK(
  (category IS NULL AND command_key IS NULL AND request_hash IS NULL AND canonical_body IS NULL AND body_hash IS NULL)
  OR (category IS NOT NULL AND command_key IS NOT NULL AND request_hash IS NOT NULL AND canonical_body IS NOT NULL AND body_hash IS NOT NULL)),
 ADD CONSTRAINT announcement_publication_command FOREIGN KEY(publisher_id,command_key,announcement_id,request_hash)
  REFERENCES app.announcement_commands(actor_id,command_key,announcement_id,request_hash) DEFERRABLE INITIALLY DEFERRED,
 ADD CONSTRAINT announcement_publication_operation UNIQUE(publisher_id,command_key);

CREATE FUNCTION app.announcement_classification_required() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $$
DECLARE expected jsonb;
BEGIN
 IF NEW.category IS NULL THEN RAISE EXCEPTION 'publication category required' USING ERRCODE='23514'; END IF;
 SELECT jsonb_build_object('event_id',NEW.event_id,'announcement_id',NEW.announcement_id,'revision',NEW.revision,
  'publisher_id',NEW.publisher_id,'command_key',NEW.command_key,'request_hash',encode(NEW.request_hash,'hex'),
  'category',NEW.category,'recipient_count',NEW.recipient_count,
  'scope',jsonb_build_object('kind',a.scope_kind,'id',coalesce(a.batch_id::text,a.course_id::text,'')),
  'title',r.title,'body',r.body) INTO expected
 FROM app.announcements a JOIN app.announcement_revisions r ON r.announcement_id=a.id
 WHERE a.id=NEW.announcement_id AND r.revision=NEW.revision;
 IF expected IS NULL OR convert_from(NEW.canonical_body,'UTF8')::jsonb IS DISTINCT FROM expected THEN
  RAISE EXCEPTION 'publication content binding mismatch' USING ERRCODE='23514';
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER announcement_classification_required BEFORE INSERT ON app.announcement_publications
 FOR EACH ROW EXECUTE FUNCTION app.announcement_classification_required();

CREATE FUNCTION app.announcement_publication_receipt() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $$
DECLARE receipt jsonb;
BEGIN
 SELECT convert_from(result,'UTF8')::jsonb INTO receipt FROM app.announcement_commands
 WHERE actor_id=NEW.publisher_id AND command_key=NEW.command_key AND announcement_id=NEW.announcement_id AND request_hash=NEW.request_hash;
 IF receipt->>'id' IS DISTINCT FROM NEW.announcement_id::text
 OR (receipt->>'revision')::bigint IS DISTINCT FROM NEW.revision
 OR receipt->'publication'->>'event_id' IS DISTINCT FROM NEW.event_id::text
 OR receipt->'publication'->>'category' IS DISTINCT FROM NEW.category
 OR (receipt->'publication'->>'revision')::bigint IS DISTINCT FROM NEW.revision
 OR (receipt->'publication'->>'recipient_count')::integer IS DISTINCT FROM NEW.recipient_count
 OR (receipt->'publication'->>'created_at')::timestamptz IS DISTINCT FROM NEW.created_at
 OR receipt->'publication'->>'delivery_status' IS DISTINCT FROM 'pending_delivery' THEN
  RAISE EXCEPTION 'publication receipt binding mismatch' USING ERRCODE='23514';
 END IF;
 RETURN NEW;
END $$;
CREATE CONSTRAINT TRIGGER announcement_publication_receipt AFTER INSERT ON app.announcement_publications
 DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION app.announcement_publication_receipt();
