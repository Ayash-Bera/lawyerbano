"use client";

import type { ReactNode } from "react";
import { formatDate, formatMoney } from "@/lib/format";
import type { OrderEvidenceSnapshot, PurchaseRecord, PurchasesSnapshot, ReviewProps } from "./purchase-review-contract";
import { Alert, AlertDescription, AlertTitle } from "./ui/alert";
import { Badge } from "./ui/badge";
import { Button } from "./ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "./ui/card";

const outcomes = {
  loading: ["Loading records", "The current record has not loaded yet."],
  unknown: ["Outcome unknown", "The latest outcome could not be confirmed. Check the existing record before taking further action."],
  retry: ["Records could not be loaded", "A read request did not complete. You can retry loading the same records."],
  held: ["Review on hold", "The record is held for review. Any evidence shown below remains a recorded snapshot."],
  terminal: ["Review closed", "This view cannot continue. No replacement operation has been created."],
} as const;

export function ReviewFrame<T>({ title, description, state, source, onRefresh, refreshing = false, children }: ReviewProps<T> & {
  title: string;
  description: string;
  children: (data: T) => ReactNode;
}) {
  return (
    <section className="space-y-6" aria-label={title} aria-busy={state.status === "loading" || refreshing}>
      <div className="flex flex-wrap items-start justify-between gap-4">
        <div className="space-y-2">
          <h2 className="font-display text-3xl">{title}</h2>
          <p className="max-w-2xl text-sm leading-7 text-muted-foreground">{description}</p>
        </div>
        <Badge variant="outline">Read only</Badge>
      </div>
      {source === "fixture" && (
        <Alert>
          <AlertTitle>Development fixture</AlertTitle>
          <AlertDescription>Sample records for interface development. These records do not verify a real purchase, refund or report.</AlertDescription>
        </Alert>
      )}
      {state.status !== "ready" && (
        <Alert role={state.status === "retry" ? "alert" : "status"}>
          <AlertTitle>{outcomes[state.status][0]}</AlertTitle>
          <AlertDescription>{outcomes[state.status][1]}</AlertDescription>
        </Alert>
      )}
      {(state.status === "ready" || state.status === "held") && state.data !== undefined && children(state.data)}
      {state.status !== "terminal" && onRefresh && (
        <Button type="button" variant="outline" disabled={refreshing || state.status === "loading"} onClick={onRefresh}>
          {refreshing ? "Refreshing records..." : state.status === "retry" ? "Retry loading records" : "Refresh records"}
        </Button>
      )}
    </section>
  );
}

export function EvidenceField({ label, children }: { label: string; children: ReactNode }) {
  return <div className="min-w-0 space-y-1"><dt className="text-xs text-muted-foreground">{label}</dt><dd className="break-words text-sm">{children}</dd></div>;
}

export function RecordStatus({ value }: { value: string }) {
  return <Badge variant="secondary">{value.replaceAll("_", " ")}</Badge>;
}

function PurchaseStates({ order }: { order: PurchaseRecord }) {
  return (
    <dl className="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
      <EvidenceField label="Order status"><RecordStatus value={order.status} /></EvidenceField>
      <EvidenceField label="Payment status"><RecordStatus value={order.payment_status} /></EvidenceField>
      <EvidenceField label="Enrollment status"><RecordStatus value={order.enrollment_state ?? "not_confirmed"} /></EvidenceField>
      <EvidenceField label="Reconciliation"><RecordStatus value={order.reconciliation_state} /></EvidenceField>
    </dl>
  );
}

export function PurchasesReview(props: ReviewProps<PurchasesSnapshot>) {
  return (
    <ReviewFrame {...props} title="Your purchases" description="Review batch-specific orders and their recorded payment and enrollment status.">
      {(data) => <>
        {data.orders.length === 0 ? <p className="rounded-lg border p-6">No purchases are recorded on this page.</p> : (
          <ul className="space-y-4">
            {data.orders.map((order) => (
              <li key={order.id}>
                <Card>
                  <CardHeader><CardTitle>{order.quote.course_title}</CardTitle><p className="text-sm text-muted-foreground">{order.quote.batch_title}</p></CardHeader>
                  <CardContent className="space-y-5">
                    <dl className="grid gap-4 sm:grid-cols-2">
                      <EvidenceField label="Order reference">{order.id}</EvidenceField>
                      <EvidenceField label="Quoted total">{formatMoney(order.quote.total_paise)}</EvidenceField>
                    </dl>
                    <PurchaseStates order={order} />
                  </CardContent>
                </Card>
              </li>
            ))}
          </ul>
        )}
        {data.next_cursor !== null && <p role="status" className="text-sm text-muted-foreground">More purchases exist beyond this page.</p>}
      </>}
    </ReviewFrame>
  );
}

export function OrderEvidenceReview(props: ReviewProps<OrderEvidenceSnapshot>) {
  return (
    <ReviewFrame {...props} title="Order evidence" description="The accepted quote, recorded capture evidence and current enrollment status are shown separately.">
      {({ order, captures }) => <>
        <Card>
          <CardHeader><CardTitle>{order.quote.course_title}</CardTitle><p className="text-sm text-muted-foreground">{order.quote.batch_title}</p></CardHeader>
          <CardContent className="space-y-5">
            <dl className="grid gap-4 sm:grid-cols-2">
              <EvidenceField label="Order reference">{order.id}</EvidenceField>
              <EvidenceField label="Record revision">{order.revision}</EvidenceField>
              <EvidenceField label="Purchase confirmed">{order.purchase_confirmed_at ? formatDate(order.purchase_confirmed_at) : "Not confirmed"}</EvidenceField>
              <EvidenceField label="Access expires">{order.access_expires_at ? formatDate(order.access_expires_at) : "Not confirmed"}</EvidenceField>
            </dl>
            <PurchaseStates order={order} />
            <p className="text-sm text-muted-foreground">Payment status does not grant course access. Enrollment is recorded separately.</p>
            {order.review_reasons.length > 0 && <ul className="list-disc space-y-1 pl-5 text-sm" aria-label="Order review reasons">{order.review_reasons.map((reason, index) => <li key={index}>{reason.replaceAll("_", " ")}</li>)}</ul>}
          </CardContent>
        </Card>
        <Card>
          <CardHeader><CardTitle>Stored quote</CardTitle></CardHeader>
          <CardContent className="space-y-5">
            <dl className="grid gap-4 sm:grid-cols-2">
              <EvidenceField label="Quote reference">{order.quote.id}</EvidenceField>
              <EvidenceField label="Batch reference">{order.quote.batch_id}</EvidenceField>
              <EvidenceField label="Price version">{order.quote.price_version_id}</EvidenceField>
              <EvidenceField label="Policy version">{order.quote.policy_version_id}</EvidenceField>
              <EvidenceField label="Tax profile version">{order.quote.tax_profile_version_id}</EvidenceField>
              <EvidenceField label="Quoted total (tax included)">{formatMoney(order.quote.total_paise)}</EvidenceField>
              <EvidenceField label="Base amount">{formatMoney(order.quote.tax_breakdown.base_paise)}</EvidenceField>
              <EvidenceField label="Total tax">{formatMoney(order.quote.tax_breakdown.total_tax_paise)}</EvidenceField>
              <EvidenceField label="Issued at">{formatDate(order.quote.issued_at)}</EvidenceField>
              <EvidenceField label="Quote expires at">{formatDate(order.quote.expires_at)}</EvidenceField>
            </dl>
            <dl className="space-y-4">
              {order.quote.tax_breakdown.components.map((tax, index) => <EvidenceField key={index} label={tax.label}>{formatMoney(tax.amount_paise)}</EvidenceField>)}
              <EvidenceField label="Purchased refund terms"><p className="whitespace-pre-wrap">{order.quote.refund_terms}</p></EvidenceField>
              <EvidenceField label="Schedule disclosure"><p className="whitespace-pre-wrap">{order.quote.schedule_disclosure}</p></EvidenceField>
            </dl>
          </CardContent>
        </Card>
        <Card>
          <CardHeader><CardTitle>Capture evidence</CardTitle></CardHeader>
          <CardContent>
            {captures === null ? <p className="text-sm">Capture records are not supplied by this view. The quote total is not proof of a captured amount.</p> : captures.length === 0 ? <p className="text-sm">No capture records are reported.</p> : (
              <ul className="space-y-4">{captures.map((capture) => <li key={capture.reference} className="rounded-lg border p-4"><dl className="grid gap-4 sm:grid-cols-3">
                <EvidenceField label="Capture reference">{capture.reference}</EvidenceField>
                <EvidenceField label="Captured amount">{formatMoney(capture.amount_paise)}</EvidenceField>
                <EvidenceField label="Captured at">{formatDate(capture.captured_at)}</EvidenceField>
              </dl></li>)}</ul>
            )}
          </CardContent>
        </Card>
      </>}
    </ReviewFrame>
  );
}
