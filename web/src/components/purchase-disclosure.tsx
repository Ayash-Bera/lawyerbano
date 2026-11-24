import { quoteSchema, type Quote } from "@/lib/checkout-contract";
import { formatDate, formatMoney } from "@/lib/format";
import { Alert, AlertDescription, AlertTitle } from "./ui/alert";

export type PurchaseDisclosureState =
  | { status: "loading" | "unavailable" }
  | { status: "ready"; quote: Quote };

export function PurchaseDisclosure({ disclosure, quoteId }: {
  disclosure: PurchaseDisclosureState;
  quoteId: string;
}) {
  if (disclosure.status === "loading") return <p role="status">Loading purchase disclosures...</p>;
  const parsed = disclosure.status === "ready" ? quoteSchema.safeParse(disclosure.quote) : undefined;
  if (!parsed?.success || parsed.data.id !== quoteId) {
    return (
      <Alert>
        <AlertTitle>Purchase disclosures unavailable</AlertTitle>
        <AlertDescription>A complete server-issued quote is required to show approved purchase terms and tax amounts.</AlertDescription>
      </Alert>
    );
  }
  const quote = parsed.data;
  const expired = Date.parse(quote.server_now) >= Date.parse(quote.expires_at);
  return (
    <section aria-label="Purchase disclosures" className="space-y-6 rounded-lg border p-5 sm:p-7">
      <div>
        <h2 className="font-display text-2xl">{quote.course_title}</h2>
        <p className="mt-2 text-muted-foreground">{quote.batch_title}</p>
        <p className="mt-4 text-sm">One-time purchase for this batch</p>
        <p className="mt-1 font-display text-3xl">{formatMoney(quote.total_paise)}</p>
        <p className="mt-2 text-sm text-muted-foreground">Includes the tax amounts listed in this quote.</p>
      </div>
      <dl className="space-y-2 text-sm">
        <div className="flex justify-between gap-4"><dt>Before tax</dt><dd>{formatMoney(quote.tax_breakdown.base_paise)}</dd></div>
        {quote.tax_breakdown.components.map((component, index) => (
          <div key={index} className="flex justify-between gap-4"><dt>{component.label}</dt><dd>{formatMoney(component.amount_paise)}</dd></div>
        ))}
        <div className="flex justify-between gap-4"><dt>Total tax</dt><dd>{formatMoney(quote.tax_breakdown.total_tax_paise)}</dd></div>
      </dl>
      <section className="space-y-2 border-t pt-5">
        <h3 className="font-semibold">Batch schedule</h3>
        <p className="whitespace-pre-wrap text-sm leading-7">{quote.schedule_disclosure}</p>
        <p className="text-sm">First class: {formatDate(quote.first_class_at)} (India Standard Time).</p>
      </section>
      <section className="space-y-2">
        <h3 className="font-semibold">Refund terms in this quote</h3>
        <p className="whitespace-pre-wrap text-sm leading-7">{quote.refund_terms}</p>
      </section>
      <section className="space-y-2 text-sm leading-7">
        <h3 className="font-semibold">Learning access and certificate eligibility</h3>
        <p>Live classes belong to the selected batch. Recordings and materials last {quote.access_years} years from the server-confirmed purchase date.</p>
        <p>Certificate eligibility requires attendance in {quote.certificate_classes_percent}% of classes, with at least {quote.class_attendance_percent}% of each counted class attended. Marks do not determine eligibility.</p>
      </section>
      <p role="status" className="text-sm leading-6">
        {expired ? "This quote was expired at the last server check." : "Quote expiry:"} {formatDate(quote.expires_at)} (India Standard Time). An existing order may still need payment verification after quote expiry.
      </p>
      <details className="border-t pt-4 text-xs leading-6">
        <summary className="cursor-pointer font-medium">Quote reference and versions</summary>
        <dl className="mt-3 space-y-2 break-all">
          <div><dt>Quote reference</dt><dd>{quote.id}</dd></div>
          <div><dt>Price version</dt><dd>{quote.price_version_id}</dd></div>
          <div><dt>Policy version</dt><dd>{quote.policy_version_id}</dd></div>
          <div><dt>Tax profile version</dt><dd>{quote.tax_profile_version_id}</dd></div>
          <div><dt>Course revision</dt><dd>{quote.course_revision}</dd></div>
          <div><dt>Batch revision</dt><dd>{quote.batch_revision}</dd></div>
        </dl>
        <p className="mt-3">These terms belong to this quote. A different offer requires a new quote and a separate review.</p>
      </details>
    </section>
  );
}
