// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { FinanceReportReview, RefundReview } from "./finance-review";
import { purchaseReviewFixtures as fixtures } from "./purchase-review.fixtures";
import { refundViewSchema, reconciliationSchema, settlementSchema } from "@/lib/finance-contract";
import { quoteSchema } from "@/lib/checkout-contract";

afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

it("keeps typed fixtures compatible with current read schemas", () => {
  expect(quoteSchema.safeParse(fixtures.orderEvidence.order.quote).success).toBe(true);
  expect(refundViewSchema.safeParse(fixtures.refunds).success).toBe(true);
  expect(reconciliationSchema.safeParse(fixtures.report.reconciliation).success).toBe(true);
  expect(settlementSchema.safeParse(fixtures.report.settlements[0]).success).toBe(true);
});

it("keeps refund approval, execution, access and processed evidence independent", () => {
  const fetch = vi.fn();
  vi.stubGlobal("fetch", fetch);
  const before = JSON.stringify(fixtures.refunds);
  render(<RefundReview source="fixture" state={{ status: "held", data: fixtures.refunds }} />);
  expect(screen.getByText("Review on hold")).toBeVisible();
  expect(screen.getByText("approved")).toBeVisible();
  expect(screen.getByText("unknown")).toBeVisible();
  expect(screen.getByText("revoke")).toBeVisible();
  expect(screen.getByText("pending review")).toBeVisible();
  expect(screen.getByText("Not confirmed")).toBeVisible();
  expect(screen.getByText(fixtures.refunds.policy.terms)).toBeVisible();
  expect(screen.getByText(fixtures.refunds.refunds[0].last_operation_id!)).toBeVisible();
  expect(screen.queryByRole("button")).not.toBeInTheDocument();
  expect(screen.queryByRole("link")).not.toBeInTheDocument();
  expect(fetch).not.toHaveBeenCalled();
  expect(JSON.stringify(fixtures.refunds)).toBe(before);
  expect(Object.isFrozen(fixtures.refunds.refunds[0])).toBe(true);
});

it("does not infer amount, approval or submission from a request", () => {
  const original = fixtures.refunds.refunds[0];
  render(<RefundReview source="fixture" state={{ status: "ready", data: {
    ...fixtures.refunds,
    refunds: [{ ...original, amount_paise: null, decision: null, access_treatment: null, approval_status: "requested", execution_status: "not_submitted", effective_access: "unchanged" }],
  } }} />);
  expect(screen.getAllByText("Not determined")).toHaveLength(2);
  expect(screen.getByText("No decision recorded")).toBeVisible();
  expect(screen.getByText("not submitted")).toBeVisible();
  expect(screen.getByText("unchanged")).toBeVisible();
});

it("exposes only read refresh even when server mutation capabilities are true", () => {
  const refresh = vi.fn();
  const original = fixtures.refunds.refunds[0];
  render(<RefundReview source="fixture" onRefresh={refresh} state={{ status: "ready", data: {
    ...fixtures.refunds,
    allowed_actions: { request: true },
    refunds: [{ ...original, allowed_actions: { approve: true, reject: true, cancel: true, execute: true, reconcile: true } }],
  } }} />);
  expect(screen.getAllByRole("button")).toHaveLength(1);
  fireEvent.click(screen.getByRole("button", { name: "Refresh records" }));
  expect(refresh).toHaveBeenCalledTimes(1);
});

it("shows report holds, missing observations, exact large totals and signed minor units", () => {
  const before = JSON.stringify(fixtures.report);
  render(<FinanceReportReview source="fixture" state={{ status: "ready", data: fixtures.report }} />);
  expect(screen.getByText("held")).toBeVisible();
  expect(screen.getByText("Not observed")).toBeVisible();
  expect(screen.getByText("provider window unverified")).toBeVisible();
  expect(screen.getByText("₹9,00,71,99,25,47,409.93")).toBeVisible();
  expect(screen.getByText("-₹1.01")).toBeVisible();
  expect(screen.getByText("₹0.00")).toBeVisible();
  expect(screen.getByText("Not reported")).toBeVisible();
  expect(screen.getByText("unmatched")).toBeVisible();
  expect(screen.queryByRole("button")).not.toBeInTheDocument();
  expect(screen.queryByRole("link")).not.toBeInTheDocument();
  expect(JSON.stringify(fixtures.report)).toBe(before);
});

it.each([null, "USD"])("does not assume rupees when settlement currency is %s", (currency) => {
  render(<FinanceReportReview source="fixture" state={{ status: "ready", data: {
    ...fixtures.report,
    settlements: [{ ...fixtures.report.settlements[0], currency, gross_paise: "101" }],
  } }} />);
  expect(screen.getByText(`101 minor units (${currency ?? "currency unavailable"})`)).toBeVisible();
  expect(screen.queryByText("₹1.01")).not.toBeInTheDocument();
});

it.each(["loading", "unknown", "retry", "held", "terminal"] as const)("does not render empty finance success for %s", (status) => {
  render(<FinanceReportReview source="service" state={{ status }} />);
  expect(screen.queryByText("No settlements are recorded on this page.")).not.toBeInTheDocument();
  expect(screen.queryByText("No exceptions are recorded in this snapshot.")).not.toBeInTheDocument();
});

it("marks refund and settlement pages as incomplete when their cursors remain", () => {
  render(<RefundReview source="fixture" state={{ status: "ready", data: { ...fixtures.refunds, next_cursor: "next-refunds" } }} />);
  render(<FinanceReportReview source="fixture" state={{ status: "ready", data: { ...fixtures.report, next_cursor: "next-settlements" } }} />);
  expect(screen.getByText("More refunds exist beyond this page.")).toBeVisible();
  expect(screen.getByText("More settlements exist beyond this page.")).toBeVisible();
});
