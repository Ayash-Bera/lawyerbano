DROP FUNCTION app.fence_notification_archive(uuid,bigint,integer,bigint),app.archive_notification(uuid,bigint,integer),app.fence_notification(uuid,bigint,integer,bigint),app.read_notification(),app.enqueue_notification(uuid),app.quarantine_notification(bigint,integer);
SELECT lawyerbano_bootstrap.drop_queue('lawyerbano_notifications');
DROP TABLE app.notification_queue_rejections,app.notification_attempts,app.notification_schedules,app.notification_commands,app.notification_reads,app.notification_inbox,app.notification_work,app.notification_preferences,app.notification_sources;
DROP FUNCTION app.notification_mutable_identity(),app.notification_work_source();
