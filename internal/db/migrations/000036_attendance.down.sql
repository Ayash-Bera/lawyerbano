DO $$ BEGIN
 IF EXISTS(SELECT 1 FROM app.attendance_episodes) OR EXISTS(SELECT 1 FROM app.attendance_manifests)
  OR EXISTS(SELECT 1 FROM app.attendance_reviews) OR EXISTS(SELECT 1 FROM app.attendance_command_candidates) OR EXISTS(SELECT 1 FROM pgmq.q_attendance_reports)
 THEN RAISE EXCEPTION 'attendance history requires explicit retention disposition before rollback'; END IF;
END $$;
DROP FUNCTION app.finish_attendance_delivery(bigint,integer,uuid,boolean,text),app.enqueue_attendance_task(uuid),app.attendance_delivery_deadline(bigint,integer,uuid),app.check_attendance_delivery(bigint,integer,uuid),app.claim_attendance_delivery(bigint,integer,uuid),app.read_attendance_job();
SELECT lawyerbano_bootstrap.drop_queue('attendance_reports');
DROP TABLE app.attendance_task_state,app.attendance_outbox,app.attendance_reviews,app.attendance_heads,app.attendance_class_heads,app.attendance_evaluations,app.attendance_publications,app.attendance_manifests,app.attendance_seals,app.attendance_pages,app.attendance_page_candidates,app.attendance_tasks,app.attendance_scans,app.attendance_episodes,app.attendance_command_candidates;
ALTER TABLE app.purchase_enrollments DROP CONSTRAINT attendance_enrollment_origin;
