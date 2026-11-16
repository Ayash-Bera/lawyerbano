"use client";
import Link from "next/link";
import { useEffect, useState } from "react";
import { ArrowUpRight, ReceiptText } from "lucide-react";
import { ApiError } from "@/lib/api";
import type { Order, Quote } from "@/lib/checkout-contract";
import { formatDate, formatMoney } from "@/lib/format";
import { RequestError } from "./account";
import { buttonVariants } from "./ui/button";
import { Badge } from "./ui/badge";
import { Alert, AlertTitle, AlertDescription } from "./ui/alert";
import { Card, CardHeader, CardTitle, CardContent } from "./ui/card";

export function useQuoteClock(quote: Quote) {
  const [receivedAt] = useState(() => performance.now());
  const [, tick] = useState(0);
  useEffect(() => {
    const timer = window.setInterval(() => tick((value) => value + 1), 1000);
    return () => window.clearInterval(timer);
  }, []);
  return () =>
    Date.parse(quote.server_now) + Math.max(0, performance.now() - receivedAt);
}
export function PurchaseError({ error }: { error: unknown }) {
  if (error instanceof ApiError && error.code === "quote_expired")
    return (
      <Alert>
        <AlertTitle>The payment window for this quote has expired.</AlertTitle>
        <AlertDescription>
          Check your existing order before taking another step. Quote expiry
          does not cancel an order already held by the payment provider.
        </AlertDescription>
      </Alert>
    );
  if (error instanceof ApiError && error.code === "operation_conflict")
    return (
      <Alert>
        <AlertTitle>
          This request conflicts with an existing purchase reference.
        </AlertTitle>
        <AlertDescription>
          Recover the original order or review a fresh quote when a new attempt
          is permitted. Refreshing an old quote does not make it reusable.
        </AlertDescription>
      </Alert>
    );
  if (error instanceof ApiError && error.status === 404)
    return (
      <Alert>
        <AlertTitle>No confirmed record is available yet.</AlertTitle>
        <AlertDescription>
          This lookup does not establish that an earlier request failed. Keep
          its reference and check again.
        </AlertDescription>
      </Alert>
    );
  return <RequestError error={error} />;
}
export function QuoteSummary({ quote }: { quote: Quote }) {
  return (
    <Card className="p-3 sm:p-6">
      <CardHeader>
        <p className="eyebrow">Your purchase terms</p>
        <CardTitle className="font-display text-3xl">
          {quote.course_title}
        </CardTitle>
        <p className="text-base text-muted-foreground">{quote.batch_title}</p>
      </CardHeader>
      <CardContent className="space-y-7">
        <div className="grid gap-6 sm:grid-cols-[1fr_auto]">
          <div>
            <p className="text-sm text-muted-foreground">
              One-time total, taxes included
            </p>
            <p className="mt-2 font-display text-4xl">
              {formatMoney(quote.total_paise)}
            </p>
          </div>
          <dl className="space-y-2 text-sm">
            <div className="flex justify-between gap-8">
              <dt>Before tax</dt>
              <dd>{formatMoney(quote.tax_breakdown.base_paise)}</dd>
            </div>
            {quote.tax_breakdown.components.map((component, index) => (
              <div key={index} className="flex justify-between gap-8">
                <dt>{component.label}</dt>
                <dd>{formatMoney(component.amount_paise)}</dd>
              </div>
            ))}
            <div className="flex justify-between gap-8 border-t pt-2">
              <dt>Total tax</dt>
              <dd>{formatMoney(quote.tax_breakdown.total_tax_paise)}</dd>
            </div>
          </dl>
        </div>
        <section className="border-t pt-5">
          <h3 className="font-semibold">Live classes in this batch</h3>
          <p className="mt-2 whitespace-pre-wrap text-sm leading-7">
            {quote.schedule_disclosure}
          </p>
          <p className="mt-3 text-sm text-muted-foreground">
            First class {formatDate(quote.first_class_at)}. All times are India
            Standard Time.
          </p>
        </section>
        <section>
          <h3 className="font-semibold">Refund terms for this purchase</h3>
          <p className="mt-2 whitespace-pre-wrap text-sm leading-7">
            {quote.refund_terms}
          </p>
        </section>
        <section className="rounded-lg bg-secondary p-5 text-sm leading-7">
          <h3 className="font-semibold">Your learning access</h3>
          <p>
            Live classes belong to this selected batch. Recordings and materials
            last five years from the server-confirmed purchase date.
          </p>
          <p className="mt-2">
            Certificate eligibility requires attendance in 45% of classes, with
            at least 45% of each counted class attended. Marks do not determine
            eligibility.
          </p>
        </section>
      </CardContent>
    </Card>
  );
}
export function OrderStatus({ order }: { order: Order }) {
  const active =
    order.payment_status === "captured" &&
    order.enrollment_state === "active" &&
    !!order.purchase_confirmed_at &&
    !!order.access_expires_at;
  const title = active
    ? "Your enrolment is active."
    : order.payment_status === "captured" &&
        order.enrollment_state === "pending_admission"
      ? "Money received. Admission is under review."
      : order.payment_status === "authorized"
        ? "Payment is authorized, awaiting capture."
        : order.payment_status === "captured"
          ? "Payment received. Check your access status below."
          : order.payment_status === "failed"
            ? "The latest payment attempt failed."
            : order.status === "expired"
              ? "This order's quote has expired."
              : order.status === "canceled"
                ? "This order is canceled."
                : "Your payment is not confirmed yet.";
  return (
    <Card className="p-3 sm:p-6">
      <CardHeader>
        <ReceiptText className="mb-3 size-7 text-[#7d602b]" />
        <CardTitle className="font-display text-3xl">{title}</CardTitle>
      </CardHeader>
      <CardContent className="space-y-5">
        <div className="flex flex-wrap gap-2">
          <Badge variant="secondary">Payment: {order.payment_status}</Badge>
          <Badge variant="outline">
            Access:{" "}
            {order.enrollment_state?.replaceAll("_", " ") ?? "not granted"}
          </Badge>
          <Badge variant="outline">
            Reconciliation: {order.reconciliation_state.replaceAll("_", " ")}
          </Badge>
        </div>
        {!active && (
          <p className="text-sm leading-7 text-muted-foreground">
            A browser result or payment authorization does not confirm
            admission. Keep this order reference while the server verifies
            payment and access.
          </p>
        )}
        {order.review_reasons.length > 0 && (
          <p className="text-sm leading-7">
            Review:{" "}
            {order.review_reasons
              .map((reason) => reason.replaceAll("_", " "))
              .join(", ")}
          </p>
        )}
        {order.purchase_confirmed_at && (
          <p className="text-sm">
            Purchase confirmed {formatDate(order.purchase_confirmed_at)}.
          </p>
        )}
        {order.access_expires_at && (
          <p className="text-sm">
            Recordings and materials expire{" "}
            {formatDate(order.access_expires_at)}. Access ends at this time.
          </p>
        )}
        {active && (
          <Link href="/learn" className={buttonVariants()}>
            Go to learning <ArrowUpRight />
          </Link>
        )}
      </CardContent>
    </Card>
  );
}
