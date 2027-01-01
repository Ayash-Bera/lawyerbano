"use client";

import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { z } from "zod";
import { readRecovery, writeRecovery } from "@/lib/assessment-recovery";
import { canonicalIdSchema } from "@/lib/identifiers";
import { assessmentRefundInputSchema, type AssessmentRefund, type AssessmentRefundInput } from "@/lib/assessments-commercial-contract";
import type { AssessmentOrder } from "@/lib/assessments-contract";
import Link from "../document-policy-link";
import { Button } from "../ui/button";
import { Textarea } from "../ui/textarea";
import { AssessmentError, AssessmentLoading } from "./common";
import { useCommercialAction } from "./commercial-action";

const refundRecoverySchema = z.object({ key: canonicalIdSchema, input: assessmentRefundInputSchema }).strict();
const refundLabels: Record<AssessmentRefund["state"], string> = {
  none: "No refund requested", review: "Awaiting review", approved: "Approved, awaiting processing", pending: "Processing, not yet confirmed",
  processed: "Refund confirmed", failed: "Processing needs attention", rejected: "Request not approved",
};

export function OrderRefund({ order, refreshOrder }: { order: AssessmentOrder; refreshOrder: () => Promise<void> }) {
  const { controller, account, identity, busy, error, run } = useCommercialAction();
  const cache = useQueryClient();
  const [reason, setReason] = useState<AssessmentRefundInput["reason"]>();
  const [details, setDetails] = useState("");
  const storageKey = `refund:${account?.id}:${order.id}`;
  const queryKey = ["assessment-refund", identity, order.id, order.status, order.payment_state];
  const query = useQuery({ queryKey, queryFn: () => controller.request(() => controller.client.assessments.refund(order.id)), enabled: !!identity });
  const recovery = useQuery({ queryKey: ["assessment-refund-recovery", identity, order.id], queryFn: async () => readRecovery(storageKey, refundRecoverySchema), enabled: !!identity });
  const refund = query.data?.refund;
  const needsTimingReview = refund?.reason === "capture_time_unavailable";
  const canRequestChangeOfMind = refund?.eligible || needsTimingReview;
  const selectedReason = recovery.data?.input.reason ?? reason ?? (canRequestChangeOfMind ? "change_of_mind" : "duplicate");
  const input = recovery.data?.input ?? { reason: selectedReason, details: details.trim() };
  async function request(event: React.FormEvent) {
    event.preventDefault();
    await run(async current => {
      const request = readRecovery(storageKey, refundRecoverySchema) ?? { key: crypto.randomUUID(), input: assessmentRefundInputSchema.parse(input) };
      writeRecovery(storageKey, request);
      await recovery.refetch();
      if (!current()) return;
      const response = await controller.request(csrf => controller.client.assessments.requestRefund(order.id, request.input, csrf, request.key));
      if (!current()) return;
      cache.setQueryData(queryKey, response);
      await refreshOrder();
    });
  }
  async function reconcile() {
    await run(async current => {
      const response = await controller.request(csrf => controller.client.assessments.reconcileRefund(order.id, csrf));
      if (!current()) return;
      cache.setQueryData(queryKey, response);
      await refreshOrder();
    });
  }
  return <section className="assessment-card assessment-stack" aria-labelledby="refund-heading">
    <div><p className="assessment-kicker">Purchase support</p><h2 id="refund-heading">Refund request</h2><p className="text-sm text-muted-foreground mt-3">A full change-of-mind refund is available within 7 days of payment if no assessment attempt has started. Downloading included resources does not remove that eligibility.</p><Link href="/assessments/policies#refunds" className="assessment-text-link inline-block mt-3">Read the refund policy</Link></div>
    {query.isPending || query.isFetching || recovery.isPending ? <AssessmentLoading>Checking refund eligibility...</AssessmentLoading> : query.isError ? <AssessmentError error={query.error} readOnly retry={() => void query.refetch()} /> : recovery.isError ? <AssessmentError error={recovery.error} retry={() => void recovery.refetch()} /> : refund && <>
      <div className="assessment-notice" role="status"><strong>{refundLabels[refund.state]}</strong>{refund.requested_at && <p className="text-xs mt-2">Requested {new Date(refund.requested_at).toLocaleString("en-IN", { timeZone: "Asia/Kolkata" })} IST</p>}</div>
      {refund.state === "none" ? <form className="assessment-stack assessment-form" onSubmit={request} aria-label="Request a refund">
        {!refund.eligible && <p className="text-sm text-muted-foreground">{needsTimingReview ? "The payment capture time needs verification. You can request a change-of-mind review; this does not confirm eligibility or approval." : refund.reason === "assessment_started" ? "An assessment attempt has started, so a change-of-mind refund is unavailable. Duplicate payments and platform failures can still be submitted for review." : refund.reason === "refund_window_closed" ? "The 7-day change-of-mind window has closed. Duplicate payments and platform failures can still be submitted for review." : refund.reason === "not_paid" ? "Confirmed payment is required for a change-of-mind refund. A duplicate payment or platform failure can be submitted for review." : "Automatic change-of-mind eligibility is not confirmed for this order. Duplicate payments and platform failures can be submitted for review."}</p>}
        {recovery.data && <p className="assessment-notice">An existing request is awaiting confirmation. Retry its original details and reference.</p>}
        <fieldset disabled={busy || !!recovery.data}><legend>Reason for your request</legend><div className="assessment-stack mt-4">{([
          ["change_of_mind", "Changed my mind"], ["duplicate", "Duplicate payment"], ["platform_failure", "Platform failure"],
        ] as const).map(([value, label]) => <label className="assessment-checkbox" key={value}><input type="radio" name={`refund-reason-${order.id}`} value={value} checked={selectedReason === value} disabled={value === "change_of_mind" && !canRequestChangeOfMind} onChange={() => setReason(value)} /><span>{label}</span></label>)}</div></fieldset>
        <label htmlFor={`refund-details-${order.id}`}>Details</label><Textarea id={`refund-details-${order.id}`} value={recovery.data?.input.details ?? details} onChange={event => setDetails(event.target.value)} disabled={busy || !!recovery.data} required maxLength={1000} aria-describedby={`refund-details-help-${order.id}`} /><p id={`refund-details-help-${order.id}`} className="text-xs text-muted-foreground">Describe the issue briefly. Do not include card details, passwords or payment credentials.</p>
        <Button type="submit" disabled={busy || !assessmentRefundInputSchema.safeParse(input).success || !recovery.data && selectedReason === "change_of_mind" && !canRequestChangeOfMind}>{busy ? "Checking request..." : recovery.data ? "Retry existing refund request" : needsTimingReview && selectedReason === "change_of_mind" ? "Request refund review" : "Request full refund"}</Button>
      </form> : <>
        <p className="text-sm text-muted-foreground">{refund.state === "review" ? "Your request needs a review. This does not confirm a refund." : refund.state === "processed" ? "The provider confirmed the refund. Future assessment, certificate and resource access for this purchase is closed; billing records remain available." : refund.state === "rejected" ? "Contact support if you need to discuss this decision or your statutory rights." : "Keep this purchase reference. Checking this refund will not create a new purchase or a second refund request."}</p>
        {refund.state !== "processed" && refund.state !== "rejected" && <Button variant="outline" disabled={busy} onClick={() => void reconcile()}>Check existing refund</Button>}
      </>}
    </>}
    {error !== undefined && <AssessmentError error={error} />}
    <div className="assessment-actions"><Button variant="outline" disabled={busy || query.isFetching} onClick={() => void query.refetch()}>Refresh refund status</Button><Link href="/support" className="assessment-text-link">Contact support</Link></div>
  </section>;
}
