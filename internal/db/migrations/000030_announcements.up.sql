CREATE TABLE app.announcements (
 id uuid PRIMARY KEY, scope_kind text NOT NULL CHECK(scope_kind IN('platform','course','batch')), course_id uuid REFERENCES app.courses(id), batch_id uuid,
 author_id uuid NOT NULL REFERENCES app.accounts(id), revision bigint NOT NULL CHECK(revision BETWEEN 1 AND 9007199254740991),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 FOREIGN KEY(batch_id,course_id) REFERENCES app.batches(id,course_id),
 CHECK((scope_kind='platform' AND course_id IS NULL AND batch_id IS NULL) OR (scope_kind='course' AND course_id IS NOT NULL AND batch_id IS NULL) OR (scope_kind='batch' AND course_id IS NOT NULL AND batch_id IS NOT NULL))
);
CREATE INDEX announcement_course ON app.announcements(course_id,id);
CREATE INDEX announcement_batch ON app.announcements(batch_id,course_id);
CREATE INDEX announcement_author ON app.announcements(author_id);
CREATE TABLE app.announcement_revisions (
 id uuid PRIMARY KEY, announcement_id uuid NOT NULL REFERENCES app.announcements(id), revision bigint NOT NULL CHECK(revision>0),
 author_id uuid NOT NULL REFERENCES app.accounts(id), title text NOT NULL CHECK(length(btrim(title)) BETWEEN 1 AND 160), body text NOT NULL CHECK(length(btrim(body)) BETWEEN 1 AND 4000),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(), UNIQUE(announcement_id,revision)
);
CREATE INDEX announcement_revision_author ON app.announcement_revisions(author_id);
CREATE TABLE app.announcement_publications (
 event_id uuid PRIMARY KEY, announcement_id uuid NOT NULL, revision bigint NOT NULL, publisher_id uuid NOT NULL REFERENCES app.accounts(id),
 recipient_count integer NOT NULL CHECK(recipient_count>=0), created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 UNIQUE(announcement_id,revision), FOREIGN KEY(announcement_id,revision) REFERENCES app.announcement_revisions(announcement_id,revision)
);
CREATE INDEX announcement_publication_publisher ON app.announcement_publications(publisher_id);
CREATE TABLE app.announcement_recipients (
 event_id uuid NOT NULL REFERENCES app.announcement_publications(event_id), account_id uuid NOT NULL REFERENCES app.accounts(id),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(), PRIMARY KEY(event_id,account_id)
);
CREATE INDEX announcement_recipient_account ON app.announcement_recipients(account_id,event_id);
CREATE TABLE app.announcement_recipient_batches (
 event_id uuid NOT NULL, account_id uuid NOT NULL, batch_id uuid NOT NULL REFERENCES app.batches(id),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(), PRIMARY KEY(event_id,account_id,batch_id),
 FOREIGN KEY(event_id,account_id) REFERENCES app.announcement_recipients(event_id,account_id)
);
CREATE INDEX announcement_recipient_batch ON app.announcement_recipient_batches(batch_id);
CREATE TABLE app.announcement_outbox (
 event_id uuid NOT NULL, account_id uuid NOT NULL, state text NOT NULL DEFAULT 'pending_delivery' CHECK(state='pending_delivery'),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(), PRIMARY KEY(event_id,account_id),
 FOREIGN KEY(event_id,account_id) REFERENCES app.announcement_recipients(event_id,account_id)
);
CREATE INDEX announcement_outbox_account ON app.announcement_outbox(account_id,event_id);
CREATE TABLE app.announcement_commands (
 actor_id uuid NOT NULL REFERENCES app.accounts(id), command_key uuid NOT NULL, request_hash bytea NOT NULL CHECK(octet_length(request_hash)=32),
 announcement_id uuid NOT NULL REFERENCES app.announcements(id), result bytea NOT NULL, created_at timestamptz NOT NULL DEFAULT clock_timestamp(), PRIMARY KEY(actor_id,command_key)
);
CREATE INDEX announcement_command_resource ON app.announcement_commands(announcement_id);
GRANT SELECT,INSERT ON app.announcements TO lawyerbano_runtime;
GRANT UPDATE(revision) ON app.announcements TO lawyerbano_runtime;
GRANT SELECT,INSERT ON app.announcement_revisions,app.announcement_publications,app.announcement_recipients,app.announcement_recipient_batches,app.announcement_outbox,app.announcement_commands TO lawyerbano_runtime;
DO $$ DECLARE t text; BEGIN
 FOREACH t IN ARRAY ARRAY['announcements','announcement_revisions','announcement_publications','announcement_recipients','announcement_recipient_batches','announcement_outbox','announcement_commands'] LOOP
  EXECUTE format('ALTER TABLE app.%I ENABLE ROW LEVEL SECURITY',t);
  EXECUTE format('ALTER TABLE app.%I FORCE ROW LEVEL SECURITY',t);
  EXECUTE format('CREATE POLICY %I ON app.%I TO lawyerbano_runtime USING(true) WITH CHECK(true)',t||'_backend',t);
  IF t<>'announcements' THEN
   EXECUTE format('CREATE TRIGGER %I BEFORE UPDATE OR DELETE ON app.%I FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version()',t||'_immutable',t);
  END IF;
 END LOOP;
END $$;
