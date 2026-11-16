"use client";
import { useState } from "react";
import Link from "next/link";
import { CalendarDays, Check, ArrowUpRight } from "lucide-react";
import type { Batch } from "@/lib/api";
import { Button, buttonVariants } from "@/components/ui/button";
import { isCanonicalId } from "@/lib/identifiers";
import { formatDate, formatMoney } from "@/lib/format";

export function BatchPicker({
  batches,
  courseSlug,
  checkoutAvailable = false,
}: {
  batches: Batch[];
  courseSlug: string;
  checkoutAvailable?: boolean;
}) {
  const [selectedId, setSelectedId] = useState(batches[0]?.id);
  const selected =
    batches.find((batch) => batch.id === selectedId) ?? batches[0];
  if (!selected)
    return (
      <div className="surface p-7">
        <CalendarDays className="mb-5 size-7 text-[#7d602b]" />
        <h2 className="text-xl font-semibold">
          No batch is open for enrollment.
        </h2>
        <p className="mt-3 text-sm leading-6 text-muted-foreground">
          Ask us about upcoming availability. We will not take a payment until
          an offer is available.
        </p>
        <Link
          href={`/contact?course=${encodeURIComponent(courseSlug)}#callback`}
          className="text-link mt-6"
        >
          Ask about this course <ArrowUpRight className="size-4" />
        </Link>
      </div>
    );
  return (
    <div className="surface p-6 sm:p-8">
      <p className="eyebrow mb-5">Choose your batch</p>
      <fieldset className="space-y-3">
        <legend className="sr-only">Available batches</legend>
        {batches.map((batch) => (
          <label
            key={batch.id}
            className={`flex cursor-pointer gap-3 rounded-lg border p-4 transition-colors ${selected.id === batch.id ? "border-[#9f7a39] bg-[#f4eddf]" : "border-border hover:bg-muted"}`}
          >
            <input
              type="radio"
              name="batch"
              checked={selected.id === batch.id}
              onChange={() => setSelectedId(batch.id)}
              className="mt-1 size-4 shrink-0 accent-[#292929]"
            />
            <span className="min-w-0">
              <span className="block font-medium">{batch.title}</span>
              <span className="mt-1 block text-sm text-muted-foreground">
                Starts {formatDate(batch.starts_at, batch.timezone)}
              </span>
              {batch.instructor_names.length > 0 && (
                <span className="mt-1 block text-xs leading-5 text-muted-foreground">
                  With {batch.instructor_names.join(", ")}
                </span>
              )}
            </span>
          </label>
        ))}
      </fieldset>
      <div className="my-6 border-t border-border pt-6">
        <p className="font-display text-4xl" data-testid="selected-price">
          {formatMoney(selected.price_paise)}
        </p>
        <p className="mt-2 text-sm text-muted-foreground">
          One-time payment, inclusive of applicable taxes
        </p>
      </div>
      <ul className="mb-6 space-y-3 text-sm">
        {[
          "Live classes in your selected batch",
          "Recordings and materials for 5 years from purchase",
          "Downloadable study materials",
        ].map((text) => (
          <li key={text} className="flex items-start gap-2">
            <Check className="mt-0.5 size-4 shrink-0 text-[#7d602b]" />
            {text}
          </li>
        ))}
      </ul>
      <section className="mb-6 space-y-4 border-t border-border pt-5 text-sm">
        <div>
          <h3 className="font-semibold">Batch schedule</h3>
          <p className="mt-2 whitespace-pre-wrap leading-6 text-muted-foreground">
            {selected.schedule_disclosure}
          </p>
        </div>
        <div>
          <h3 className="font-semibold">Refund terms for this batch</h3>
          <p className="mt-2 whitespace-pre-wrap leading-6 text-muted-foreground">
            {selected.refund_terms}
          </p>
        </div>
        <p className="text-xs leading-5 text-muted-foreground">
          Certificate eligibility requires attendance in{" "}
          {selected.certificate_classes_percent}% of classes, with at least{" "}
          {selected.class_attendance_percent}% of each counted class attended.
          Marks do not determine eligibility.
        </p>
      </section>
      <p className="mb-4 text-xs leading-5 text-muted-foreground">
        Sales close {formatDate(selected.sales_close_at, selected.timezone)}.
        All times shown in India Standard Time ({selected.timezone}).
      </p>
      {checkoutAvailable && isCanonicalId(selected.id) ? (
        <Link
          className={buttonVariants({ className: "min-h-12 w-full" })}
          href={`/checkout?batch=${selected.id}`}
        >
          Review this batch <ArrowUpRight />
        </Link>
      ) : (
        <Button disabled className="min-h-12 w-full">
          Enrollment unavailable
        </Button>
      )}
      <p className="mt-3 text-xs leading-5 text-muted-foreground">
        {checkoutAvailable
          ? "Review the current quote and purchase terms before creating an order."
          : "Online enrollment is not available yet. No payment will be taken."}
      </p>
      <Link
        href={`/contact?course=${encodeURIComponent(courseSlug)}#callback`}
        className="text-link mt-5"
      >
        Ask about this course <ArrowUpRight className="size-4" />
      </Link>
    </div>
  );
}
