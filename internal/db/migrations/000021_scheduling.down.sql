DROP TABLE app.schedule_reservations,app.classes,app.schedule_result_heads,app.schedule_results,app.schedule_dispatches,app.class_revisions,app.class_heads,app.schedule_requests;
DROP FUNCTION app.protect_schedule_reservation();
DROP TABLE app.host_accounts,app.host_readiness,app.host_fact_heads,app.host_observations,app.host_heads,app.host_requests;
DROP FUNCTION app.protect_schedule_history();
