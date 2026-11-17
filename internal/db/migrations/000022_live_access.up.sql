CREATE TABLE app.live_permit_requests (
 operation_id uuid PRIMARY KEY REFERENCES app.live_operations(id),
 class_id uuid NOT NULL REFERENCES app.classes(id), revision bigint NOT NULL CHECK(revision BETWEEN 1 AND 9007199254740991),
 account_id uuid NOT NULL REFERENCES app.accounts(id), session_id uuid NOT NULL REFERENCES app.identity_sessions(id),
 purpose text NOT NULL CHECK(purpose IN('join','start')),
 issued_at timestamptz NOT NULL, expires_at timestamptz NOT NULL CHECK(expires_at=issued_at+interval '60 seconds'),
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 65536)
);
CREATE INDEX live_permit_current ON app.live_permit_requests(account_id,session_id,class_id,revision,purpose,expires_at);
CREATE INDEX live_permit_class ON app.live_permit_requests(class_id);
CREATE INDEX live_permit_session ON app.live_permit_requests(session_id);
CREATE TABLE app.live_permit_consumptions (
 operation_id uuid PRIMARY KEY REFERENCES app.live_operations(id),
 permit_id uuid NOT NULL UNIQUE REFERENCES app.live_permit_requests(operation_id),
 consumed_at timestamptz NOT NULL,
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 65536)
);
CREATE TABLE app.live_registration_requests (
 operation_id uuid PRIMARY KEY REFERENCES app.live_operations(id),
 binding_id uuid NOT NULL, class_id uuid NOT NULL REFERENCES app.classes(id),
 revision bigint NOT NULL CHECK(revision BETWEEN 1 AND 9007199254740991),
 target_id uuid NOT NULL REFERENCES app.accounts(id),
 session_id uuid NOT NULL REFERENCES app.identity_sessions(id),
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 65536),
 UNIQUE(binding_id,operation_id)
);
CREATE INDEX live_registration_class ON app.live_registration_requests(class_id,revision);
CREATE INDEX live_registration_target ON app.live_registration_requests(target_id);
CREATE INDEX live_registration_session ON app.live_registration_requests(session_id);
CREATE TABLE app.live_registration_heads (
 binding_id uuid PRIMARY KEY, request_id uuid NOT NULL UNIQUE,
 FOREIGN KEY(binding_id,request_id) REFERENCES app.live_registration_requests(binding_id,operation_id)
);
CREATE TABLE app.live_registration_dispatches (
 mutation_id uuid PRIMARY KEY REFERENCES app.live_registration_requests(operation_id),
 request_id uuid NOT NULL REFERENCES app.live_registration_requests(operation_id),
 operation_id uuid NOT NULL UNIQUE REFERENCES app.live_operations(id),
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 65536)
);
CREATE INDEX live_registration_dispatch_request ON app.live_registration_dispatches(request_id);
CREATE TABLE app.live_registration_results (
 operation_id uuid PRIMARY KEY REFERENCES app.live_operations(id),
 request_id uuid NOT NULL UNIQUE REFERENCES app.live_registration_requests(operation_id),
 body bytea NOT NULL CHECK(octet_length(body) BETWEEN 1 AND 8192)
);
CREATE TABLE app.live_registration_result_heads (
 request_id uuid PRIMARY KEY REFERENCES app.live_registration_requests(operation_id),
 operation_id uuid NOT NULL UNIQUE REFERENCES app.live_operations(id)
);
CREATE TABLE app.live_registration_bindings (
 binding_id uuid PRIMARY KEY, class_id uuid NOT NULL REFERENCES app.classes(id),
 revision bigint NOT NULL CHECK(revision BETWEEN 1 AND 9007199254740991),
 target_id uuid NOT NULL REFERENCES app.accounts(id),
 provider_account_id text NOT NULL CHECK(octet_length(provider_account_id) BETWEEN 1 AND 256),
 meeting_id text NOT NULL CHECK(meeting_id ~ '^[1-9][0-9]{8,10}$'),
 registrant_id text NOT NULL CHECK(octet_length(registrant_id) BETWEEN 1 AND 256),
 result_id uuid NOT NULL UNIQUE REFERENCES app.live_registration_results(operation_id),
 UNIQUE(class_id,revision,provider_account_id,meeting_id,target_id),
 UNIQUE(class_id,revision,provider_account_id,meeting_id,registrant_id)
);
CREATE INDEX live_registration_binding_target ON app.live_registration_bindings(target_id);
CREATE TABLE app.live_registration_permits (
 permit_id uuid NOT NULL REFERENCES app.live_permit_requests(operation_id),
 request_id uuid NOT NULL REFERENCES app.live_registration_requests(operation_id),
 PRIMARY KEY(permit_id,request_id)
);
CREATE INDEX live_registration_permit_request ON app.live_registration_permits(request_id);
CREATE FUNCTION app.protect_live_access_history() RETURNS trigger
LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN RAISE EXCEPTION 'live access history is immutable'; END $$;
REVOKE ALL ON FUNCTION app.protect_live_access_history() FROM PUBLIC;
CREATE FUNCTION app.protect_live_registration_head() RETURNS trigger
LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
 IF TG_OP='DELETE' OR NEW.binding_id<>OLD.binding_id THEN RAISE EXCEPTION 'invalid registration head'; END IF;
 RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION app.protect_live_registration_head() FROM PUBLIC;
CREATE TRIGGER registration_head_identity BEFORE UPDATE OR DELETE ON app.live_registration_heads FOR EACH ROW EXECUTE FUNCTION app.protect_live_registration_head();
DO $$
DECLARE tab text;
BEGIN
 FOREACH tab IN ARRAY ARRAY['live_permit_requests','live_permit_consumptions','live_registration_requests','live_registration_dispatches','live_registration_results','live_registration_result_heads','live_registration_bindings','live_registration_permits'] LOOP
  EXECUTE format('CREATE TRIGGER immutable_access_history BEFORE UPDATE OR DELETE ON app.%I FOR EACH ROW EXECUTE FUNCTION app.protect_live_access_history()',tab);
 END LOOP;
 FOREACH tab IN ARRAY ARRAY['live_permit_requests','live_permit_consumptions','live_registration_requests','live_registration_heads','live_registration_dispatches','live_registration_results','live_registration_result_heads','live_registration_bindings','live_registration_permits'] LOOP
  EXECUTE format('ALTER TABLE app.%I ENABLE ROW LEVEL SECURITY',tab);
  EXECUTE format('ALTER TABLE app.%I FORCE ROW LEVEL SECURITY',tab);
  EXECUTE format('CREATE POLICY runtime_live_access ON app.%I TO lawyerbano_runtime USING(true) WITH CHECK(true)',tab);
  EXECUTE format('CREATE POLICY owner_live_access ON app.%I TO lawyerbano_owner USING(true) WITH CHECK(true)',tab);
  EXECUTE format('GRANT SELECT,INSERT ON app.%I TO lawyerbano_runtime',tab);
  EXECUTE format('CREATE TRIGGER access_revision AFTER INSERT OR UPDATE ON app.%I FOR EACH ROW EXECUTE FUNCTION app.bump_live_revision()',tab);
 END LOOP;
END $$;
GRANT UPDATE(request_id) ON app.live_registration_heads TO lawyerbano_runtime;
