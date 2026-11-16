CREATE TABLE app.finance_job_schedules (
 kind text NOT NULL CHECK(kind IN ('finance_report','document_render','export_csv')),
 target_id uuid NOT NULL,
 request_operation_id uuid NOT NULL REFERENCES app.financial_operations(id),
 msg_id bigint UNIQUE NOT NULL,
 scheduled_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(kind,request_operation_id)
);
CREATE TRIGGER finance_job_schedule_immutable BEFORE UPDATE OR DELETE ON app.finance_job_schedules FOR EACH ROW EXECUTE FUNCTION app.immutable_catalog_version();
ALTER TABLE app.finance_job_schedules ENABLE ROW LEVEL SECURITY;
CREATE POLICY finance_job_schedule_backend ON app.finance_job_schedules FOR SELECT TO lawyerbano_runtime USING(true);
GRANT SELECT ON app.finance_job_schedules TO lawyerbano_runtime;

CREATE FUNCTION app.enqueue_finance_job(task_kind text,target uuid,request uuid) RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE queued bigint; eligible boolean;
BEGIN
 IF task_kind NOT IN ('finance_report','document_render','export_csv') THEN RAISE EXCEPTION 'invalid finance job'; END IF;
 PERFORM pg_advisory_xact_lock(hashtextextended('finance-job:'||task_kind||':'||request::text,0));
 SELECT msg_id INTO queued FROM app.finance_job_schedules WHERE kind=task_kind AND request_operation_id=request AND target_id=target;
 IF FOUND THEN RETURN queued; END IF;
 IF task_kind='finance_report' THEN
  SELECT EXISTS(SELECT 1 FROM app.finance_reports r JOIN app.finance_report_requests q ON q.id=r.id
   JOIN app.finance_report_dates d ON d.request_id=q.id AND d.merchant_context=q.merchant_context AND d.report_date=q.report_date
   JOIN app.financial_operations o ON o.id=r.id
   WHERE r.id=target AND r.id=request AND r.status='pending' AND r.last_operation_id=request AND r.change_operation_id=request
    AND o.state='confirmed' AND o.kind IN ('report_request','dispute_reconcile')) INTO eligible;
 ELSIF task_kind='document_render' THEN
  SELECT EXISTS(SELECT 1 FROM app.finance_documents d JOIN app.document_render_requests r ON r.document_id=d.id
   JOIN app.financial_operations o ON o.id=r.operation_id
   WHERE d.id=target AND r.operation_id=request AND d.status='render_pending' AND d.change_operation_id=request AND d.last_operation_id=request
    AND o.state='confirmed' AND o.kind='document_render') INTO eligible;
 ELSE
  SELECT EXISTS(SELECT 1 FROM app.finance_exports e JOIN app.finance_export_current_requests c ON c.operation_id=e.id
   JOIN app.financial_operations o ON o.id=e.id
   WHERE e.id=target AND e.id=request AND e.last_operation_id=request AND e.status IN ('queued','running') AND o.state='confirmed' AND o.kind='export_request'
    AND c.actor_id=e.actor_id AND c.dataset=e.dataset AND c.scope_kind=e.scope_kind AND c.scope_id=e.scope_id AND c.from_day=e.from_day AND c.to_day=e.to_day) INTO eligible;
 END IF;
 IF NOT eligible OR EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held) THEN RAISE EXCEPTION 'finance job unavailable'; END IF;
 SELECT pgmq.send('lawyerbano_jobs',jsonb_build_object('kind',task_kind,'operation_key',request::text)) INTO queued;
 INSERT INTO app.finance_job_schedules(kind,target_id,request_operation_id,msg_id) VALUES(task_kind,target,request,queued);
 RETURN queued;
END $$;
REVOKE ALL ON FUNCTION app.enqueue_finance_job(text,uuid,uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION app.enqueue_finance_job(text,uuid,uuid) TO lawyerbano_runtime;

CREATE OR REPLACE FUNCTION app.read_job() RETURNS TABLE(msg_id bigint,read_count integer,message jsonb)
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE item record;
BEGIN
 FOR item IN SELECT * FROM pgmq.read('lawyerbano_jobs',30,1) LOOP
  IF item.message->>'kind' IN ('finance_report','document_render','export_csv') THEN
   UPDATE pgmq.q_lawyerbano_jobs SET vt=clock_timestamp()+interval '90 seconds' WHERE pgmq.q_lawyerbano_jobs.msg_id=item.msg_id;
  END IF;
  RETURN QUERY SELECT item.msg_id,item.read_ct,item.message;
 END LOOP;
END $$;

CREATE OR REPLACE FUNCTION app.claim_payment_delivery(id bigint,delivery integer,kind text,operation text) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE current_delivery integer; until_at timestamptz; body jsonb;
BEGIN
 SELECT read_ct,vt,message INTO current_delivery,until_at,body FROM pgmq.q_lawyerbano_jobs WHERE msg_id=id FOR UPDATE;
 IF NOT FOUND OR current_delivery<>delivery OR until_at<=clock_timestamp() OR kind NOT IN ('payment_event','payment_reconcile','finance_report','document_render','export_csv') OR body->>'kind'<>kind OR body->>'operation_key'<>operation THEN RETURN false; END IF;
 INSERT INTO app.job_attempts(operation_key,revision,lease_until) VALUES('payment-delivery:'||id,delivery,until_at)
 ON CONFLICT(operation_key) DO UPDATE SET revision=EXCLUDED.revision,lease_until=EXCLUDED.lease_until,completed_at=NULL WHERE app.job_attempts.revision<EXCLUDED.revision;
 RETURN EXISTS(SELECT 1 FROM app.job_attempts WHERE operation_key='payment-delivery:'||id AND revision=delivery AND lease_until>clock_timestamp());
END $$;

CREATE OR REPLACE FUNCTION app.archive_job(id bigint,delivery integer) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE current_delivery integer; until_at timestamptz; kind text;
BEGIN
 SELECT read_ct,vt,message->>'kind' INTO current_delivery,until_at,kind FROM pgmq.q_lawyerbano_jobs WHERE msg_id=id FOR UPDATE;
 IF NOT FOUND OR current_delivery<>delivery OR until_at<=clock_timestamp() THEN RETURN false; END IF;
 IF kind IN ('payment_event','payment_reconcile','finance_report','document_render','export_csv') AND NOT EXISTS(SELECT 1 FROM app.job_attempts WHERE operation_key='payment-delivery:'||id AND revision=delivery AND completed_at IS NOT NULL) THEN RETURN false; END IF;
 RETURN pgmq.archive('lawyerbano_jobs',id);
END $$;
