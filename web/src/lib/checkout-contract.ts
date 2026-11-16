import { z } from "zod";
import { canonicalIdSchema as id } from "./identifiers";
import { MAX_PAISE } from "./catalogue-money";

const time = z.iso.datetime({ offset: true });
const text = z.string().refine((value) => value.trim().length > 0);
const money = z.number().int().safe().nonnegative().max(MAX_PAISE);
export const quoteSchema = z
  .object({
    id,
    student_id: id,
    course_id: id,
    batch_id: id,
    course_title: text,
    batch_title: text,
    price_version_id: id,
    policy_version_id: id,
    tax_profile_version_id: id,
    course_revision: z.number().int().positive(),
    batch_revision: z.number().int().positive(),
    total_paise: money.positive(),
    currency: z.literal("INR"),
    tax_inclusive: z.literal(true),
    tax_breakdown: z.object({
      base_paise: money,
      total_tax_paise: money,
      components: z.array(z.object({ label: text, amount_paise: money })),
    }),
    refund_terms: text,
    schedule_disclosure: text,
    timezone: z.literal("Asia/Kolkata"),
    first_class_at: time,
    sales_close_at: time,
    issued_at: time,
    expires_at: time,
    server_now: time,
    access_years: z.literal(5),
    class_attendance_percent: z.literal(45),
    certificate_classes_percent: z.literal(45),
  })
  .refine((quote) => {
    const tax = quote.tax_breakdown;
    return (
      BigInt(tax.base_paise) + BigInt(tax.total_tax_paise) ===
        BigInt(quote.total_paise) &&
      tax.components.reduce(
        (sum, component) => sum + BigInt(component.amount_paise),
        BigInt(0),
      ) === BigInt(tax.total_tax_paise)
    );
  }, "Tax amounts must match the quoted total.");

export const orderSchema = z
  .object({
    id,
    quote: quoteSchema,
    status: z.enum([
      "created",
      "awaiting_payment",
      "paid",
      "expired",
      "canceled",
      "review_required",
    ]),
    payment_status: z.enum([
      "created",
      "authorized",
      "captured",
      "failed",
      "unknown",
    ]),
    enrollment_state: z
      .enum(["pending_admission", "active", "suspended", "revoked", "expired"])
      .nullable(),
    reconciliation_state: z.enum(["pending", "complete", "review_required"]),
    review_reasons: z.array(z.string()),
    purchase_confirmed_at: time.nullable(),
    access_expires_at: time.nullable(),
    provider_order_id: text.nullable(),
    revision: z.number().int().positive(),
    created_at: time,
    updated_at: time,
    allowed_actions: z.object({
      open_checkout: z.boolean(),
      verify: z.boolean(),
      reconcile: z.boolean(),
    }),
    checkout: z
      .object({
        key_id: text,
        provider_order_id: text,
        amount_paise: money.positive(),
        currency: z.literal("INR"),
        expires_at: time,
      })
      .nullable(),
  })
  .refine(
    (order) =>
      !order.checkout ||
      (order.checkout.amount_paise === order.quote.total_paise &&
        order.checkout.provider_order_id === order.provider_order_id &&
        Date.parse(order.checkout.expires_at) <=
          Date.parse(order.quote.expires_at)),
    "Checkout must match the stored order.",
  );

export const checkoutOperationSchema = z
  .object({
    operation_id: id,
    status: z.enum(["pending", "confirmed", "rejected"]),
    order_id: id.nullable(),
    error_code: z.string().nullable(),
  })
  .refine(
    (operation) =>
      (operation.order_id === null ||
        operation.order_id === operation.operation_id) &&
      (operation.status !== "confirmed" || operation.order_id !== null) &&
      (operation.status !== "rejected" || !!operation.error_code),
  );
export const paymentProofSchema = z.object({
  razorpay_order_id: text,
  razorpay_payment_id: text,
  razorpay_signature: text,
});
export const currentAttemptSchema = z
  .object({
    attempt: checkoutOperationSchema.nullable(),
    allowed_actions: z.object({ create_new: z.boolean() }),
    review_reasons: z.array(z.string()),
  })
  .refine(
    (value) =>
      !value.allowed_actions.create_new ||
      value.attempt === null ||
      value.attempt.status === "rejected",
  );
export type Quote = z.infer<typeof quoteSchema>;
export type Order = z.infer<typeof orderSchema>;
export type CheckoutOperation = z.infer<typeof checkoutOperationSchema>;
export type PaymentProof = z.infer<typeof paymentProofSchema>;
export type QuoteInput = {
  batch_id: string;
  price_version_id: string;
  policy_version_id: string;
};
