import type { z } from "zod";
import type { Order } from "@/lib/checkout-contract";
import type {
  RefundView,
  reconciliationSchema,
  settlementSchema,
} from "@/lib/finance-contract";

export type Immutable<T> = T extends readonly (infer Item)[]
  ? readonly Immutable<Item>[]
  : T extends object
    ? { readonly [Key in keyof T]: Immutable<T[Key]> }
    : T;

export type ReviewState<T> =
  | { readonly status: "loading" }
  | { readonly status: "unknown" }
  | { readonly status: "retry" }
  | { readonly status: "held"; readonly data?: T }
  | { readonly status: "terminal" }
  | { readonly status: "ready"; readonly data: T };

export type ReviewProps<T> = {
  readonly state: ReviewState<T>;
  readonly source: "fixture" | "service";
  readonly onRefresh?: () => void;
  readonly refreshing?: boolean;
};

// Transport validation and identity scoping belong to the calling route.
export type PurchaseRecord = Immutable<Omit<Order, "checkout" | "allowed_actions">>;
export type PurchasesSnapshot = {
  readonly orders: readonly PurchaseRecord[];
  readonly next_cursor: string | null;
};
export type CaptureEvidence = {
  readonly reference: string;
  readonly amount_paise: number;
  readonly currency: "INR";
  readonly captured_at: string;
};
export type OrderEvidenceSnapshot = {
  readonly order: PurchaseRecord;
  // Null means this read projection does not supply capture records.
  readonly captures: readonly CaptureEvidence[] | null;
};
export type RefundReviewSnapshot = Immutable<RefundView>;
export type FinanceReportSnapshot = {
  readonly reconciliation: Immutable<z.infer<typeof reconciliationSchema>>;
  readonly settlements: readonly Immutable<z.infer<typeof settlementSchema>>[];
  readonly next_cursor: string | null;
};
