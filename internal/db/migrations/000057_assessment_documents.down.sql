DO $$ BEGIN
 IF EXISTS(SELECT 1 FROM app.assessment_billing) OR EXISTS(SELECT 1 FROM app.financial_operations WHERE kind IN ('assessment_billing','assessment_document','assessment_document_result','assessment_invoice_delivery','assessment_document_mail','assessment_document_mail_result')) THEN
  RAISE EXCEPTION 'assessment billing history must be retained';
 END IF;
END $$;
DROP FUNCTION app.enqueue_assessment_document(uuid,uuid);
DROP TRIGGER shared_document_number ON app.document_allocations;
DROP TRIGGER shared_document_number ON app.assessment_documents;
DROP FUNCTION app.guard_shared_document_number();
DROP TABLE app.assessment_document_jobs,app.assessment_document_mail_results,app.assessment_document_mail,app.assessment_document_results,app.assessment_documents,app.assessment_billing;
