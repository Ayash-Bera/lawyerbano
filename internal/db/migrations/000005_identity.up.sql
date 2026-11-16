ALTER TABLE app.accounts DROP CONSTRAINT accounts_provider_subject_key;
ALTER TABLE app.accounts ADD COLUMN provider_issuer text NOT NULL DEFAULT '',
 ADD COLUMN email text NOT NULL DEFAULT '',
 ADD COLUMN email_verified boolean NOT NULL DEFAULT false,
 ADD COLUMN name text NOT NULL DEFAULT '',
 ADD COLUMN phone text NOT NULL DEFAULT '',
 ADD COLUMN security_pending uuid;
CREATE UNIQUE INDEX account_identity ON app.accounts(provider_issuer,provider_subject);
CREATE UNIQUE INDEX account_email ON app.accounts(lower(email)) WHERE email<>'';
CREATE INDEX account_role_page ON app.accounts(role,id);
ALTER TABLE app.permission_grants ADD COLUMN starts_at timestamptz NOT NULL DEFAULT now(), ADD COLUMN revoked_at timestamptz;
ALTER TABLE app.audit_events ADD COLUMN operation_id uuid, ADD COLUMN reason text NOT NULL DEFAULT '';
CREATE UNIQUE INDEX audit_operation ON app.audit_events(operation_id) WHERE operation_id IS NOT NULL;

CREATE TABLE app.security_guard(singleton boolean PRIMARY KEY DEFAULT true CHECK(singleton), bootstrap_complete boolean NOT NULL DEFAULT false);
INSERT INTO app.security_guard(singleton) VALUES(true);
CREATE TABLE app.identity_security(
 issuer text NOT NULL,subject text NOT NULL,exists_at_provider boolean NOT NULL DEFAULT false,
 blocked boolean NOT NULL DEFAULT false,password_reset text NOT NULL DEFAULT '',
 checked_at timestamptz,revision bigint NOT NULL DEFAULT 1 CHECK(revision>0),
 lease_id uuid,lease_until timestamptz,
 PRIMARY KEY(issuer,subject)
);
CREATE TABLE app.login_transactions(
 state_hash bytea PRIMARY KEY CHECK(octet_length(state_hash)=32),
 browser_hash bytea NOT NULL CHECK(octet_length(browser_hash)=32),
 nonce text NOT NULL,verifier text NOT NULL,return_path text NOT NULL,expires_at timestamptz NOT NULL
);
CREATE INDEX login_expiry ON app.login_transactions(expires_at);
CREATE TABLE app.identity_sessions(
 id uuid PRIMARY KEY,account_id uuid NOT NULL REFERENCES app.accounts(id),
 generation bigint NOT NULL DEFAULT 1 CHECK(generation>0),
 access_hash bytea UNIQUE NOT NULL CHECK(octet_length(access_hash)=32),
 refresh_ciphertext bytea NOT NULL,csrf_token text NOT NULL,
 access_expires_at timestamptz NOT NULL,absolute_expires_at timestamptz NOT NULL,idle_expires_at timestamptz NOT NULL,
 password_reset_baseline text NOT NULL DEFAULT '',revoked boolean NOT NULL DEFAULT false,
 rotation_id uuid,security_pending uuid,created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX sessions_account ON app.identity_sessions(account_id);
CREATE INDEX sessions_expiry ON app.identity_sessions(absolute_expires_at);
CREATE TABLE app.retired_session_tokens(
 token_hash bytea PRIMARY KEY CHECK(octet_length(token_hash)=32),
 expires_at timestamptz NOT NULL
);
CREATE TABLE app.security_operations(
 id uuid PRIMARY KEY,kind text NOT NULL,actor_id uuid,target_id uuid,
 request_hash bytea NOT NULL CHECK(octet_length(request_hash)=32),intent_body bytea NOT NULL,
 state text NOT NULL DEFAULT 'prepared' CHECK(state IN('prepared','applied','confirmed')),
 result_body bytea,created_at timestamptz NOT NULL DEFAULT now(),confirmed_at timestamptz
);
CREATE INDEX security_operations_target ON app.security_operations(target_id,created_at);
CREATE INDEX security_operations_pending ON app.security_operations(created_at) WHERE state<>'confirmed';

CREATE FUNCTION app.lock_recovery_epoch() RETURNS bigint
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 SELECT epoch FROM app.recovery_barrier WHERE singleton FOR SHARE;
$$;
REVOKE ALL ON FUNCTION app.lock_recovery_epoch() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.lock_recovery_epoch() TO lawyerbano_runtime;

GRANT SELECT,INSERT,UPDATE ON app.accounts,app.authorization_anchors,app.permission_grants,app.identity_security,app.identity_sessions,app.security_operations,app.security_guard TO lawyerbano_runtime;
GRANT SELECT,INSERT,DELETE ON app.login_transactions,app.retired_session_tokens TO lawyerbano_runtime;
GRANT SELECT,INSERT ON app.audit_events TO lawyerbano_runtime;
GRANT SELECT ON app.callback_requests TO lawyerbano_runtime;
CREATE POLICY account_backend ON app.accounts TO lawyerbano_runtime USING(true) WITH CHECK(true);
CREATE POLICY anchor_backend ON app.authorization_anchors TO lawyerbano_runtime USING(true) WITH CHECK(true);
CREATE POLICY grant_backend ON app.permission_grants TO lawyerbano_runtime USING(true) WITH CHECK(true);
CREATE POLICY audit_backend ON app.audit_events TO lawyerbano_runtime USING(true) WITH CHECK(true);
CREATE POLICY callback_staff_read ON app.callback_requests FOR SELECT TO lawyerbano_runtime USING(true);
ALTER TABLE app.security_guard ENABLE ROW LEVEL SECURITY;
ALTER TABLE app.identity_security ENABLE ROW LEVEL SECURITY;
ALTER TABLE app.identity_sessions ENABLE ROW LEVEL SECURITY;
ALTER TABLE app.login_transactions ENABLE ROW LEVEL SECURITY;
ALTER TABLE app.retired_session_tokens ENABLE ROW LEVEL SECURITY;
ALTER TABLE app.security_operations ENABLE ROW LEVEL SECURITY;
CREATE POLICY guard_backend ON app.security_guard TO lawyerbano_runtime USING(true) WITH CHECK(true);
CREATE POLICY identity_security_backend ON app.identity_security TO lawyerbano_runtime USING(true) WITH CHECK(true);
CREATE POLICY session_backend ON app.identity_sessions TO lawyerbano_runtime USING(true) WITH CHECK(true);
CREATE POLICY login_transaction_backend ON app.login_transactions TO lawyerbano_runtime USING(true) WITH CHECK(true);
CREATE POLICY retired_token_backend ON app.retired_session_tokens TO lawyerbano_runtime USING(true) WITH CHECK(true);
CREATE POLICY security_operation_backend ON app.security_operations TO lawyerbano_runtime USING(true) WITH CHECK(true);
