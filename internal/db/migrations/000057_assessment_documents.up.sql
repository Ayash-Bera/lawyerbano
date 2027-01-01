CREATE TABLE app.assessment_billing (
 order_id uuid PRIMARY KEY REFERENCES app.assessment_orders(id),
 operation_id uuid UNIQUE NOT NULL REFERENCES app.financial_operations(id),
 invoice_series_id uuid NOT NULL REFERENCES app.document_series(id),
 credit_series_id uuid NOT NULL REFERENCES app.document_series(id),
 body jsonb NOT NULL CHECK(jsonb_typeof(body)='object')
);
CREATE INDEX assessment_billing_invoice_series ON app.assessment_billing(invoice_series_id);
CREATE INDEX assessment_billing_credit_series ON app.assessment_billing(credit_series_id);
CREATE TABLE app.assessment_documents (
 id uuid PRIMARY KEY REFERENCES app.financial_operations(id),
 order_id uuid NOT NULL REFERENCES app.assessment_billing(order_id),
 kind text NOT NULL CHECK(kind IN ('invoice','credit_note')),
 body jsonb NOT NULL CHECK(jsonb_typeof(body)='object'),
 UNIQUE(order_id,kind)
);
CREATE TABLE app.assessment_document_results (
 operation_id uuid PRIMARY KEY REFERENCES app.financial_operations(id),
 document_id uuid NOT NULL REFERENCES app.assessment_documents(id),
 body jsonb NOT NULL CHECK(jsonb_typeof(body)='object')
);
CREATE UNIQUE INDEX assessment_document_number ON app.assessment_documents(kind,(body->'Snapshot'->>'financial_period'),(body->'Snapshot'->>'number'));
CREATE FUNCTION app.guard_shared_document_number() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $$
DECLARE document_kind text; period text; number_value text;
BEGIN
 IF TG_TABLE_NAME='assessment_documents' THEN
  document_kind:=NEW.kind; period:=NEW.body->'Snapshot'->>'financial_period'; number_value:=NEW.body->'Snapshot'->>'number';
 ELSE
  document_kind:=NEW.kind; period:=NEW.financial_period; number_value:=NEW.number;
 END IF;
 IF period IS NULL OR number_value IS NULL THEN RAISE EXCEPTION 'missing document number'; END IF;
 PERFORM pg_advisory_xact_lock(hashtextextended('document-number:'||document_kind||':'||period||':'||number_value,0));
 IF (TG_TABLE_NAME='assessment_documents' AND EXISTS(SELECT 1 FROM app.document_allocations WHERE kind=document_kind AND financial_period=period AND number=number_value))
 OR (TG_TABLE_NAME='document_allocations' AND EXISTS(SELECT 1 FROM app.assessment_documents WHERE kind=document_kind AND body->'Snapshot'->>'financial_period'=period AND body->'Snapshot'->>'number'=number_value))
 THEN RAISE EXCEPTION 'document number already allocated' USING ERRCODE='23505'; END IF;
 RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION app.guard_shared_document_number() FROM PUBLIC;
CREATE TRIGGER shared_document_number BEFORE INSERT ON app.assessment_documents FOR EACH ROW EXECUTE FUNCTION app.guard_shared_document_number();
CREATE TRIGGER shared_document_number BEFORE INSERT ON app.document_allocations FOR EACH ROW EXECUTE FUNCTION app.guard_shared_document_number();
CREATE INDEX assessment_document_results_document ON app.assessment_document_results(document_id);
CREATE TABLE app.assessment_document_mail (
 document_id uuid PRIMARY KEY REFERENCES app.assessment_documents(id),
 operation_id uuid UNIQUE NOT NULL REFERENCES app.financial_operations(id),
 body jsonb NOT NULL CHECK(jsonb_typeof(body)='object')
);
CREATE TABLE app.assessment_document_mail_results (
 operation_id uuid PRIMARY KEY REFERENCES app.financial_operations(id),
 document_id uuid NOT NULL REFERENCES app.assessment_document_mail(document_id),
 body jsonb NOT NULL CHECK(jsonb_typeof(body)='object')
);
CREATE INDEX assessment_document_mail_results_document ON app.assessment_document_mail_results(document_id);
CREATE TABLE app.assessment_document_jobs (
 request_id uuid PRIMARY KEY REFERENCES app.financial_operations(id),
 document_id uuid NOT NULL REFERENCES app.assessment_documents(id),
 message_id bigint UNIQUE NOT NULL
);
CREATE INDEX assessment_document_jobs_document ON app.assessment_document_jobs(document_id);
DO $$ DECLARE t text; BEGIN
 FOREACH t IN ARRAY ARRAY['assessment_billing','assessment_documents','assessment_document_results','assessment_document_mail','assessment_document_mail_results','assessment_document_jobs'] LOOP
  EXECUTE format('CREATE TRIGGER immutable_assessment_document BEFORE UPDATE OR DELETE ON app.%I FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version()',t);
  EXECUTE format('ALTER TABLE app.%I ENABLE ROW LEVEL SECURITY',t);
  EXECUTE format('CREATE POLICY assessment_backend ON app.%I TO lawyerbano_runtime USING(true) WITH CHECK(true)',t);
  EXECUTE format('GRANT SELECT,INSERT ON app.%I TO lawyerbano_runtime',t);
 END LOOP;
END $$;
REVOKE INSERT ON app.assessment_document_jobs FROM lawyerbano_runtime;
CREATE FUNCTION app.enqueue_assessment_document(target uuid,request uuid) RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE queued bigint;
BEGIN
 PERFORM app.lock_recovery_epoch();
 PERFORM pg_advisory_xact_lock(hashtextextended('assessment-document:'||request::text,0));
 SELECT message_id INTO queued FROM app.assessment_document_jobs WHERE request_id=request AND document_id=target;
 IF FOUND THEN RETURN queued; END IF;
 IF EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held) OR NOT EXISTS(
  SELECT 1 FROM app.assessment_documents d JOIN app.financial_operations o ON o.order_id=d.order_id
  WHERE d.id=target AND o.id=request AND o.state='confirmed' AND
  ((o.kind='assessment_document' AND o.id=d.id) OR
   (o.kind='assessment_invoice_delivery' AND convert_from(o.result_body,'UTF8')::jsonb->'data'->>'document_id'=target::text))
 ) THEN RAISE EXCEPTION 'assessment document unavailable'; END IF;
 SELECT pgmq.send('lawyerbano_jobs',jsonb_build_object('kind','document_render','operation_key',request::text)) INTO queued;
 INSERT INTO app.assessment_document_jobs(request_id,document_id,message_id) VALUES(request,target,queued);
 RETURN queued;
END $$;
REVOKE ALL ON FUNCTION app.enqueue_assessment_document(uuid,uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.enqueue_assessment_document(uuid,uuid) TO lawyerbano_runtime;
