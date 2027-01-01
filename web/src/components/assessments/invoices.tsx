"use client";

import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { z } from "zod";
import { Download, Mail } from "lucide-react";
import { readRecovery, writeRecovery } from "@/lib/assessment-recovery";
import { canonicalIdSchema } from "@/lib/identifiers";
import type { AssessmentOrder } from "@/lib/assessments-contract";
import type { AssessmentInvoice } from "@/lib/assessments-commercial-contract";
import { Button } from "../ui/button";
import { AssessmentError, AssessmentLoading } from "./common";
import { saveAssessmentFile, useCommercialAction } from "./commercial-action";

const deliveryRecoverySchema = z.object({ key: canonicalIdSchema }).strict();

export function OrderInvoices({ order }: { order: AssessmentOrder }) {
  const { controller, identity } = useCommercialAction();
  const cache = useQueryClient();
  const queryKey = ["assessment-invoices", identity, order.id, order.status, order.payment_state];
  const query = useQuery({ queryKey, queryFn: () => controller.request(() => controller.client.assessments.invoices(order.id)), enabled: !!identity });
  function accept(invoice: AssessmentInvoice) {
    cache.setQueryData(queryKey, (previous?: { invoices: AssessmentInvoice[] }) => previous && ({ invoices: previous.invoices.map(item => item.id === invoice.id ? invoice : item) }));
  }
  return <section className="assessment-card assessment-stack" aria-labelledby="invoice-heading">
    <div><p className="assessment-kicker">Purchase records</p><h2 id="invoice-heading">Invoices and credit notes</h2><p className="text-sm text-muted-foreground mt-3">Your original invoice remains available after a refund. Any credit note appears separately.</p></div>
    {order.choice.nonproduction && <p className="assessment-preview-label">TEST billing records. Local preview delivery only.</p>}
    {query.isPending || query.isFetching ? <AssessmentLoading>Checking invoice availability...</AssessmentLoading> : query.isError ? <AssessmentError error={query.error} readOnly retry={() => void query.refetch()} /> : query.data.invoices.length ? <div className="assessment-resource-list">{query.data.invoices.map(invoice => <InvoiceDocument key={invoice.id} invoice={invoice} accept={accept} />)}</div> : <p className="text-sm text-muted-foreground">No invoice is available yet. Confirmed payment and complete billing records are required.</p>}
    <Button variant="outline" disabled={query.isFetching} onClick={() => void query.refetch()}>Refresh invoice status</Button>
  </section>;
}

function InvoiceDocument({ invoice, accept }: { invoice: AssessmentInvoice; accept: (invoice: AssessmentInvoice) => void }) {
  const { controller, account, busy, error, run } = useCommercialAction();
  const [message, setMessage] = useState("");
  const [deliveryRequested, setDeliveryRequested] = useState(false);
  const storageKey = `invoice-delivery:${account?.id}:${invoice.id}`;
  async function download() {
    await run(async current => {
      setMessage("");
      const file = await controller.request(() => controller.client.assessments.invoiceDownload(invoice.id));
      if (!current()) return;
      saveAssessmentFile(file, `LawyerBano-${invoice.kind === "credit_note" ? "credit-note" : "invoice"}-${invoice.id}.pdf`);
      setMessage("The PDF was sent to your browser’s downloads.");
    });
  }
  async function deliver() {
    await run(async current => {
      setMessage(""); setDeliveryRequested(true);
      const request = readRecovery(storageKey, deliveryRecoverySchema) ?? { key: crypto.randomUUID() };
      writeRecovery(storageKey, request);
      const response = await controller.request(csrf => controller.client.assessments.deliverInvoice(invoice.id, csrf, request.key));
      if (!current()) return;
      accept(response.invoice);
      setMessage(response.invoice.delivery_state === "sent" ? "The delivery service confirms this document was sent." : "The delivery request was checked. Its current status is shown below.");
    });
  }
  return <article className="assessment-resource-row" id={`invoice-${invoice.id}`}>
    <div><p className="assessment-kicker">{invoice.kind === "credit_note" ? "Credit note" : "Invoice"}</p><h3>{invoice.number || "Document pending"}</h3>{invoice.related_document_id && <p className="text-xs text-muted-foreground mt-3 break-all">Related invoice: {invoice.related_document_id}</p>}</div>
    <dl className="assessment-document-status"><div><dt>Document</dt><dd>{invoice.status === "ready" ? "Ready" : invoice.status === "pending" ? "Being prepared" : "Currently unavailable"}</dd></div><div><dt>Delivery</dt><dd>{invoice.delivery_state === "sent" ? "Sent" : invoice.delivery_state === "failed" ? "Failed, retry available" : invoice.delivery_state === "pending" ? "Not yet confirmed" : "Currently unavailable"}</dd></div></dl>
    {invoice.status === "unavailable" && <p className="text-sm text-muted-foreground">Billing records or document preparation are unavailable. Contact support if this continues.</p>}
    {invoice.status === "ready" && <div className="assessment-actions">{invoice.download_path && <Button variant="outline" disabled={busy} onClick={() => void download()}><Download aria-hidden="true" size={16} />Download {invoice.kind === "credit_note" ? "credit note" : "invoice"}</Button>}{invoice.delivery_state !== "sent" && invoice.delivery_state !== "unavailable" && <Button variant="outline" disabled={busy} onClick={() => void deliver()}><Mail aria-hidden="true" size={16} />{invoice.delivery_state === "failed" || deliveryRequested ? "Retry delivery" : "Request delivery"}</Button>}</div>}
    {message && <p role="status" className="text-sm text-muted-foreground">{message}</p>}
    {error !== undefined && <AssessmentError error={error} />}
  </article>;
}
