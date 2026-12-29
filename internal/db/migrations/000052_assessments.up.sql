CREATE TABLE app.assessment_banks (
 id uuid PRIMARY KEY, subject_id uuid NOT NULL, version integer NOT NULL CHECK(version>0),
 body jsonb NOT NULL CHECK(jsonb_typeof(body)='object'),
 operation_id uuid NOT NULL REFERENCES app.financial_operations(id), UNIQUE(subject_id,version)
);
CREATE INDEX assessment_banks_operation ON app.assessment_banks(operation_id);
CREATE TABLE app.assessment_offers (
 id uuid PRIMARY KEY, subject_id uuid NOT NULL, version integer NOT NULL CHECK(version>0),
 bank_id uuid NOT NULL REFERENCES app.assessment_banks(id), body jsonb NOT NULL CHECK(jsonb_typeof(body)='object'),
 operation_id uuid NOT NULL REFERENCES app.financial_operations(id), UNIQUE(subject_id,version)
);
CREATE INDEX assessment_offers_bank ON app.assessment_offers(bank_id);
CREATE INDEX assessment_offers_operation ON app.assessment_offers(operation_id);
CREATE TABLE app.assessment_choices (
 id uuid PRIMARY KEY, body jsonb NOT NULL CHECK(jsonb_typeof(body)='object'),
 operation_id uuid NOT NULL REFERENCES app.financial_operations(id)
);
CREATE INDEX assessment_choices_operation ON app.assessment_choices(operation_id);
CREATE TABLE app.assessment_publications (
 kind text NOT NULL CHECK(kind IN ('offer','choice')), resource_id uuid NOT NULL,
 published boolean NOT NULL, approval_ref text NOT NULL CHECK(length(approval_ref) BETWEEN 1 AND 500),
 operation_id uuid NOT NULL REFERENCES app.financial_operations(id), PRIMARY KEY(kind,resource_id)
);
CREATE INDEX assessment_publications_operation ON app.assessment_publications(operation_id);
CREATE TABLE app.assessment_attempts (
 id uuid PRIMARY KEY, browser_hash bytea NOT NULL CHECK(octet_length(browser_hash)=32),
 offer_id uuid NOT NULL REFERENCES app.assessment_offers(id), request_hash bytea NOT NULL CHECK(octet_length(request_hash)=32),
 name text NOT NULL CHECK(length(name) BETWEEN 1 AND 160), profile text NOT NULL DEFAULT '' CHECK(length(profile)<=500),
 answers jsonb NOT NULL DEFAULT '[]' CHECK(jsonb_typeof(answers)='array'),
 revision bigint NOT NULL DEFAULT 1 CHECK(revision>0), status text NOT NULL DEFAULT 'in_progress' CHECK(status IN ('in_progress','submitted','timed_out')),
 started_at timestamptz NOT NULL DEFAULT clock_timestamp(), deadline_at timestamptz NOT NULL,
 result jsonb, account_id uuid REFERENCES app.accounts(id), bind_operation_id uuid UNIQUE REFERENCES app.financial_operations(id),
 CHECK(deadline_at>started_at), CHECK((status='in_progress')=(result IS NULL)), CHECK((account_id IS NULL)=(bind_operation_id IS NULL))
);
CREATE INDEX assessment_attempts_browser ON app.assessment_attempts(browser_hash,offer_id,started_at);
CREATE INDEX assessment_attempts_account ON app.assessment_attempts(account_id,offer_id,started_at);
CREATE INDEX assessment_attempts_offer ON app.assessment_attempts(offer_id);
CREATE TABLE app.assessment_orders (
 id uuid PRIMARY KEY REFERENCES app.financial_operations(id), account_id uuid NOT NULL REFERENCES app.accounts(id),
 choice_id uuid NOT NULL REFERENCES app.assessment_choices(id), attempt_id uuid NOT NULL REFERENCES app.assessment_attempts(id),
 snapshot jsonb NOT NULL CHECK(jsonb_typeof(snapshot)='object'),
 merchant_context text NOT NULL, receipt text NOT NULL CHECK(length(receipt)<=40), provider_order_id text,
 dispatch_state text NOT NULL DEFAULT 'prepared' CHECK(dispatch_state IN ('prepared','unknown','associated')),
 status text NOT NULL DEFAULT 'pending' CHECK(status IN ('pending','paid','held','revoked')),
 payment_id text, refunded_paise bigint NOT NULL DEFAULT 0 CHECK(refunded_paise>=0),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(), expires_at timestamptz NOT NULL,
 change_operation_id uuid NOT NULL REFERENCES app.financial_operations(id), revision bigint NOT NULL DEFAULT 1 CHECK(revision>0), reconcile_enqueued_at timestamptz,
 UNIQUE(merchant_context,receipt), UNIQUE(merchant_context,provider_order_id), UNIQUE(merchant_context,payment_id), CHECK(expires_at>created_at)
);
CREATE INDEX assessment_orders_account ON app.assessment_orders(account_id,id);
CREATE INDEX assessment_orders_choice ON app.assessment_orders(choice_id);
CREATE INDEX assessment_orders_attempt ON app.assessment_orders(attempt_id);
CREATE INDEX assessment_orders_operation ON app.assessment_orders(change_operation_id);
CREATE INDEX assessment_orders_reconciliation ON app.assessment_orders(reconcile_enqueued_at,id) WHERE dispatch_state IN ('unknown','associated');
CREATE FUNCTION app.immutable_assessment_order_terms() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
 IF (NEW.id,NEW.account_id,NEW.choice_id,NEW.attempt_id,NEW.snapshot,NEW.merchant_context,NEW.receipt,NEW.created_at,NEW.expires_at)
 IS DISTINCT FROM (OLD.id,OLD.account_id,OLD.choice_id,OLD.attempt_id,OLD.snapshot,OLD.merchant_context,OLD.receipt,OLD.created_at,OLD.expires_at)
 THEN RAISE EXCEPTION 'assessment order terms are immutable'; END IF;
 RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION app.immutable_assessment_order_terms() FROM PUBLIC;
CREATE TRIGGER immutable_assessment_order_terms BEFORE UPDATE ON app.assessment_orders FOR EACH ROW EXECUTE FUNCTION app.immutable_assessment_order_terms();
CREATE TABLE app.assessment_order_items (
 order_id uuid NOT NULL REFERENCES app.assessment_orders(id), offer_id uuid NOT NULL REFERENCES app.assessment_offers(id),
 title text NOT NULL, amount_paise bigint NOT NULL CHECK(amount_paise>0), PRIMARY KEY(order_id,offer_id)
);
CREATE INDEX assessment_order_items_offer ON app.assessment_order_items(offer_id);
CREATE TABLE app.assessment_certificates (
 id uuid PRIMARY KEY, account_id uuid NOT NULL REFERENCES app.accounts(id), offer_id uuid NOT NULL REFERENCES app.assessment_offers(id),
 order_id uuid NOT NULL, attempt_id uuid NOT NULL REFERENCES app.assessment_attempts(id), name text NOT NULL, title text NOT NULL,
 issued_at timestamptz NOT NULL DEFAULT clock_timestamp(), operation_id uuid NOT NULL REFERENCES app.financial_operations(id),
 UNIQUE(account_id,offer_id), FOREIGN KEY(order_id,offer_id) REFERENCES app.assessment_order_items(order_id,offer_id)
);
CREATE INDEX assessment_certificates_offer ON app.assessment_certificates(offer_id);
CREATE INDEX assessment_certificates_order ON app.assessment_certificates(order_id,offer_id);
CREATE INDEX assessment_certificates_attempt ON app.assessment_certificates(attempt_id);
CREATE INDEX assessment_certificates_operation ON app.assessment_certificates(operation_id);
CREATE TABLE app.assessment_revocations (
 order_id uuid PRIMARY KEY REFERENCES app.assessment_orders(id), reason text NOT NULL CHECK(length(reason) BETWEEN 1 AND 500),
 operation_id uuid NOT NULL REFERENCES app.financial_operations(id)
);
CREATE INDEX assessment_revocations_operation ON app.assessment_revocations(operation_id);
DO $$ DECLARE t text; BEGIN
 FOREACH t IN ARRAY ARRAY['assessment_banks','assessment_offers','assessment_choices','assessment_order_items','assessment_certificates','assessment_revocations'] LOOP
  EXECUTE format('CREATE TRIGGER immutable_assessment BEFORE UPDATE OR DELETE ON app.%I FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version()',t);
  EXECUTE format('GRANT SELECT,INSERT ON app.%I TO lawyerbano_runtime',t);
 END LOOP;
 FOREACH t IN ARRAY ARRAY['assessment_publications','assessment_attempts','assessment_orders'] LOOP
  EXECUTE format('GRANT SELECT,INSERT,UPDATE ON app.%I TO lawyerbano_runtime',t);
 END LOOP;
 FOREACH t IN ARRAY ARRAY['assessment_banks','assessment_offers','assessment_choices','assessment_publications','assessment_attempts','assessment_orders','assessment_order_items','assessment_certificates','assessment_revocations'] LOOP
  EXECUTE format('ALTER TABLE app.%I ENABLE ROW LEVEL SECURITY',t);
  EXECUTE format('CREATE POLICY assessment_backend ON app.%I TO lawyerbano_runtime USING(true) WITH CHECK(true)',t);
 END LOOP;
END $$;
