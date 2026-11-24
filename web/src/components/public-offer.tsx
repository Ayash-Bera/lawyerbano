"use client";

import { useEffect, useState } from "react";
import { z } from "zod";
import { canonicalIdSchema } from "@/lib/identifiers";
import { formatDate } from "@/lib/format";
import { Button } from "./ui/button";

const bindingSchema = z.object({
  course_id: canonicalIdSchema,
  batch_id: canonicalIdSchema,
  price_version_id: canonicalIdSchema,
  policy_version_id: canonicalIdSchema,
  course_revision: z.number().int().positive().safe(),
  batch_revision: z.number().int().positive().safe(),
});
const decisionSchema = z.object({
  state: z.enum(["unavailable", "upcoming", "open", "closed"]),
  binding: bindingSchema,
  can_request_quote: z.boolean(),
  effective_sales_close_at: z.iso.datetime({ offset: true }),
  server_now: z.iso.datetime({ offset: true }),
}).refine((value) => value.can_request_quote === (value.state === "open"));

export type OfferBinding = Readonly<z.infer<typeof bindingSchema>>;
export type PublicOfferDecision = Readonly<z.infer<typeof decisionSchema>>;
export type PublicOfferState =
  | { status: "loading" | "unavailable" | "stale" }
  | { status: "ready"; decision: PublicOfferDecision };

type Props = {
  offer: PublicOfferState;
  expected: OfferBinding;
  kind?: "default" | "late";
  busy?: boolean;
  onRequestQuote?: (binding: OfferBinding) => void;
};

export function PublicOffer(props: Props) {
  if (props.kind === "late") {
    return <OfferNotice title="Late offering unavailable" text="Late entry needs a separate offering with its own purchase disclosures. No late purchase is offered here." />;
  }
  if (props.offer.status === "loading") {
    return <OfferNotice title="Checking this offer" text="Current purchase availability is being checked." />;
  }
  const parsed = props.offer.status === "ready"
    ? decisionSchema.safeParse(props.offer.decision)
    : undefined;
  const expected = bindingSchema.safeParse(props.expected);
  if (!parsed?.success || !expected.success || parsed.data.state === "unavailable" ||
    (Object.keys(expected.data) as (keyof OfferBinding)[]).some(
      (key) => expected.data[key] !== parsed.data.binding[key],
    )) {
    return <OfferNotice title="Offer unavailable" text="Current purchase availability could not be confirmed. Check again before requesting a quote." />;
  }
  return <CurrentOffer key={JSON.stringify(parsed.data)} decision={parsed.data} busy={props.busy} onRequestQuote={props.onRequestQuote} />;
}

function OfferNotice({ title, text }: { title: string; text: string }) {
  return (
    <section aria-label="Public offer" className="space-y-3 rounded-lg border p-5">
      <h3 className="font-semibold">{title}</h3>
      <p role="status" className="text-sm leading-6 text-muted-foreground">{text}</p>
      <Button disabled>Review quote</Button>
    </section>
  );
}

function CurrentOffer({ decision, busy, onRequestQuote }: {
  decision: PublicOfferDecision;
  busy?: boolean;
  onRequestQuote?: Props["onRequestQuote"];
}) {
  const [receivedAt] = useState(() => performance.now());
  const [elapsed, setElapsed] = useState(0);
  const closeAt = Date.parse(decision.effective_sales_close_at);
  const serverNow = Date.parse(decision.server_now);
  useEffect(() => {
    if (decision.state !== "open") return;
    const timer = window.setInterval(() => {
      setElapsed(Math.max(0, performance.now() - receivedAt));
    }, 1000);
    return () => window.clearInterval(timer);
  }, [decision.state, receivedAt]);
  const state = serverNow + elapsed >= closeAt ? "closed" : decision.state;
  const eligible = state === "open" && decision.can_request_quote;
  return (
    <section aria-label="Public offer" className="space-y-3 rounded-lg border p-5">
      <h3 className="font-semibold">{state === "open" ? "Open for quote requests" : state === "upcoming" ? "Sales have not opened" : "Sales closed"}</h3>
      <p role="status" className="text-sm leading-6 text-muted-foreground">
        Default sales close {formatDate(decision.effective_sales_close_at)} (India Standard Time), or earlier if a class has already been held.
      </p>
      <Button disabled={!eligible || busy || !onRequestQuote} onClick={() => {
        const currentTime = serverNow + Math.max(0, performance.now() - receivedAt);
        if (eligible && !busy && currentTime < closeAt) onRequestQuote?.({ ...decision.binding });
      }}>
        {busy ? "Checking quote" : "Review quote"}
      </Button>
      <p className="text-xs leading-5 text-muted-foreground">
        Requesting a quote does not reserve admission. Review the server-issued price and purchase terms before creating an order.
      </p>
    </section>
  );
}
