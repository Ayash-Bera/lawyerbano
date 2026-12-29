DROP FUNCTION app.fail_source_delivery(bigint,integer,uuid,text,boolean),app.archive_source_delivery(bigint,integer,uuid),app.complete_source_delivery(bigint,integer,uuid),app.claim_source_delivery(bigint,integer,uuid),app.check_source_delivery(bigint,integer,uuid),app.read_source_step(),app.enqueue_source_step(uuid);
SELECT lawyerbano_bootstrap.drop_queue('live_media_ingest');
DROP FUNCTION app.source_outcome_confirmed(uuid);
DROP TABLE app.media_ingest_selections,app.media_ingest_failures,app.media_ingest_deliveries,app.media_ingest_outbox,app.media_ingest_steps,app.media_ingest_work,app.media_ingest_episodes;
DROP TABLE app.live_capacity_charges,app.live_capacity_reservations;
DROP FUNCTION app.guard_media_ingest();
