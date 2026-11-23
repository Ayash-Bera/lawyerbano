CREATE OR REPLACE FUNCTION app.read_product_job(intake boolean,scheduling boolean,joining boolean,discovery boolean,attachments boolean)
RETURNS TABLE(msg_id bigint,read_count integer,message jsonb)
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 WITH available AS (
  SELECT q.msg_id FROM pgmq.q_lawyerbano_jobs q
  LEFT JOIN app.attachment_work w ON w.message_id=q.msg_id
  WHERE q.vt<=clock_timestamp()
   AND coalesce(q.message->>'kind','') NOT IN ('certificate_evaluate','certificate_render')
   AND NOT EXISTS(SELECT 1 FROM app.certificate_tasks certificate WHERE certificate.msg_id=q.msg_id)
   AND CASE
   WHEN w.id IS NOT NULL OR q.message->>'kind' IN ('attachment_finalize','attachment_scan','attachment_cleanup')
   THEN $5 IS TRUE AND w.kind IN ('attachment_finalize','attachment_scan')
    AND NOT EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held)
    AND NOT EXISTS(SELECT 1 FROM app.job_failures f WHERE f.msg_id=q.msg_id AND f.terminal AND f.reason='invalid_contract')
    AND (w.kind='attachment_scan' OR NOT EXISTS(SELECT 1 FROM app.job_failures f WHERE f.msg_id=q.msg_id AND f.terminal))
   ELSE CASE q.message->>'kind'
    WHEN 'live_media_prepare' THEN $1 IS TRUE AND $4 IS TRUE AND NOT EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held)
    WHEN 'live_webhook' THEN $1 IS TRUE AND NOT EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held)
    WHEN 'live_recording' THEN $1 IS TRUE AND NOT EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held)
    WHEN 'live_host' THEN $1 IS TRUE AND $2 IS TRUE AND NOT EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held)
    WHEN 'live_schedule' THEN $1 IS TRUE AND $2 IS TRUE AND NOT EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held)
    WHEN 'live_registration' THEN $1 IS TRUE AND $2 IS TRUE AND $3 IS TRUE AND NOT EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held)
    WHEN 'live_permit_registration' THEN $1 IS TRUE AND $2 IS TRUE AND $3 IS TRUE AND NOT EXISTS(SELECT 1 FROM app.recovery_barrier WHERE held)
    ELSE true END END
  ORDER BY q.msg_id LIMIT 1 FOR UPDATE OF q SKIP LOCKED
 ), selected AS (
  UPDATE pgmq.q_lawyerbano_jobs q SET last_read_at=clock_timestamp(),
   vt=clock_timestamp()+CASE WHEN q.message->>'kind' IN ('finance_report','document_render','export_csv') THEN interval '90 seconds' ELSE interval '30 seconds' END,
   read_ct=q.read_ct+1 FROM available a WHERE q.msg_id=a.msg_id
  RETURNING q.msg_id,q.read_ct,q.message
 ) SELECT selected.msg_id,selected.read_ct,selected.message FROM selected;
$$;

CREATE OR REPLACE FUNCTION app.read_job() RETURNS TABLE(msg_id bigint,read_count integer,message jsonb)
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 WITH available AS (
  SELECT q.msg_id FROM pgmq.q_lawyerbano_jobs q WHERE q.vt<=clock_timestamp()
   AND coalesce(q.message->>'kind','') NOT IN ('certificate_evaluate','certificate_render')
   AND NOT EXISTS(SELECT 1 FROM app.certificate_tasks certificate WHERE certificate.msg_id=q.msg_id)
   AND coalesce(q.message->>'kind','') NOT IN ('attachment_finalize','attachment_scan','attachment_cleanup')
   AND NOT EXISTS(SELECT 1 FROM app.attachment_work w WHERE w.message_id=q.msg_id)
  ORDER BY q.msg_id LIMIT 1 FOR UPDATE SKIP LOCKED
 ), selected AS (
  UPDATE pgmq.q_lawyerbano_jobs q SET last_read_at=clock_timestamp(),
   vt=clock_timestamp()+CASE WHEN q.message->>'kind' IN ('finance_report','document_render','export_csv') THEN interval '90 seconds' ELSE interval '30 seconds' END,
   read_ct=q.read_ct+1 FROM available a WHERE q.msg_id=a.msg_id
  RETURNING q.msg_id,q.read_ct,q.message
 ) SELECT selected.msg_id,selected.read_ct,selected.message FROM selected;
$$;
