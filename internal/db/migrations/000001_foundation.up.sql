CREATE SCHEMA app;
REVOKE ALL ON SCHEMA app FROM PUBLIC;
GRANT USAGE ON SCHEMA app TO lawyerbano_runtime;

CREATE TABLE app.accounts (
 id uuid PRIMARY KEY,
 provider_subject text UNIQUE NOT NULL,
 role text NOT NULL CHECK (role IN ('super_admin','admin','instructor','student')),
 blocked boolean NOT NULL DEFAULT false,
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE app.authorization_anchors (
 account_id uuid PRIMARY KEY REFERENCES app.accounts(id),
 revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0)
);
CREATE TABLE app.permission_grants (
 id uuid PRIMARY KEY,
 account_id uuid NOT NULL REFERENCES app.accounts(id),
 granted_by uuid NOT NULL REFERENCES app.accounts(id),
 action text NOT NULL,
 resource_type text NOT NULL,
 resource_id uuid,
 expires_at timestamptz,
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX permission_grants_account ON app.permission_grants(account_id);
CREATE INDEX permission_grants_grantor ON app.permission_grants(granted_by);
CREATE TABLE app.audit_events (
 id uuid PRIMARY KEY,
 actor_id uuid REFERENCES app.accounts(id),
 action text NOT NULL,
 resource_id uuid,
 revision bigint NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX audit_events_actor ON app.audit_events(actor_id,created_at);
CREATE TABLE app.provider_receipts (
 provider text NOT NULL,
 event_id text NOT NULL,
 body_sha256 bytea NOT NULL CHECK (octet_length(body_sha256)=32),
 received_at timestamptz NOT NULL DEFAULT now(),
 processed_at timestamptz,
 PRIMARY KEY(provider,event_id)
);
CREATE TABLE app.recovery_barrier (
 singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
 epoch bigint NOT NULL DEFAULT 1 CHECK (epoch>0),
 held boolean NOT NULL DEFAULT true,
 reason text NOT NULL DEFAULT 'independent_journal_unconfigured',
 changed_at timestamptz NOT NULL DEFAULT now()
);
INSERT INTO app.recovery_barrier(singleton) VALUES(true);
CREATE TABLE app.critical_operations (
 operation_key uuid PRIMARY KEY,
 payload_sha256 bytea NOT NULL CHECK (octet_length(payload_sha256)=32),
 recovery_epoch bigint NOT NULL,
 revision bigint NOT NULL DEFAULT 1,
 state text NOT NULL CHECK (state IN ('prepared','journal_confirmed','applied','review_required')),
 journal_receipt text,
 created_at timestamptz NOT NULL DEFAULT now(),
 CHECK (state NOT IN ('journal_confirmed','applied') OR journal_receipt IS NOT NULL)
);
CREATE TABLE app.job_attempts (
 operation_key text PRIMARY KEY,
 revision bigint NOT NULL DEFAULT 1,
 lease_until timestamptz NOT NULL,
 completed_at timestamptz,
 created_at timestamptz NOT NULL DEFAULT now()
);
GRANT SELECT ON app.recovery_barrier TO lawyerbano_runtime;

ALTER TABLE app.accounts ENABLE ROW LEVEL SECURITY;
ALTER TABLE app.authorization_anchors ENABLE ROW LEVEL SECURITY;
ALTER TABLE app.permission_grants ENABLE ROW LEVEL SECURITY;
ALTER TABLE app.audit_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE app.provider_receipts ENABLE ROW LEVEL SECURITY;
ALTER TABLE app.critical_operations ENABLE ROW LEVEL SECURITY;
ALTER TABLE app.job_attempts ENABLE ROW LEVEL SECURITY;
