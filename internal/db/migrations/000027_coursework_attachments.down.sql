DROP FUNCTION app.exhaust_attachment_scan(bigint,integer,text,uuid),app.defer_attachment_scan(bigint,integer,uuid,bigint),app.attachment_delivery_completed(bigint,integer,text,text),app.finish_attachment_delivery(bigint,integer,uuid,bigint),app.attachment_effect_complete(uuid),app.renew_attachment_delivery(bigint,integer,uuid,bigint),app.check_attachment_delivery(bigint,integer,uuid,bigint),app.claim_attachment_delivery(bigint,integer,text,uuid),app.enqueue_attachment_work(uuid);
DROP TABLE app.attachment_download_grants,app.coursework_material_files,app.attachment_scan_heads,app.attachment_scan_attempts,app.attachment_receipts,app.attachment_work,app.attachment_parts,app.attachment_uploads,app.coursework_operations;
ALTER TABLE app.coursework_materials DROP CONSTRAINT coursework_materials_id_batch_id_revision_fkey;
ALTER TABLE app.coursework_assignments DROP CONSTRAINT coursework_assignments_id_batch_id_revision_fkey;
DROP TABLE app.coursework_material_revisions,app.coursework_assignment_revisions,app.coursework_materials,app.coursework_assignments;
DROP FUNCTION app.protect_attachment_work();
DROP FUNCTION app.protect_attachment_transfer();
DROP FUNCTION app.protect_attachment_grant();
