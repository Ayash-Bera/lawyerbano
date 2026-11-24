// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { OrderEvidenceReview, PurchasesReview } from "./purchase-review";
import { purchaseReviewFixtures as fixtures } from "./purchase-review.fixtures";
import type { OrderEvidenceSnapshot, ReviewState } from "./purchase-review-contract";

afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

it.each([
  ["loading", "Loading records"],
  ["unknown", "Outcome unknown"],
  ["retry", "Records could not be loaded"],
  ["held", "Review on hold"],
  ["terminal", "Review closed"],
] as const)("keeps %s distinct from a loaded empty purchase page", (status, title) => {
  const refresh = vi.fn();
  render(<PurchasesReview source="service" state={{ status }} onRefresh={refresh} />);
  expect(screen.getByText(title)).toBeVisible();
  expect(screen.queryByText("No purchases are recorded on this page.")).not.toBeInTheDocument();
  expect(screen.queryByText("Development fixture")).not.toBeInTheDocument();
  expect(refresh).not.toHaveBeenCalled();
  if (status === "terminal") expect(screen.queryByRole("button")).not.toBeInTheDocument();
  else if (status === "loading") expect(screen.getByRole("button")).toBeDisabled();
  else {
    fireEvent.click(screen.getByRole("button"));
    expect(refresh).toHaveBeenCalledTimes(1);
  }
});

it("renders an explicit empty page only after a successful read", () => {
  render(<PurchasesReview source="service" state={{ status: "ready", data: { orders: [], next_cursor: null } }} />);
  expect(screen.getByText("No purchases are recorded on this page.")).toBeVisible();
});

it("preserves the stored quote and separate admission status without network or transactional controls", () => {
  const fetch = vi.fn();
  vi.stubGlobal("fetch", fetch);
  const before = JSON.stringify(fixtures.orderEvidence);
  render(<OrderEvidenceReview source={fixtures.source} state={{ status: "ready", data: fixtures.orderEvidence }} />);
  expect(screen.getByText("Development fixture")).toBeVisible();
  expect(screen.getByText(fixtures.orderEvidence.order.quote.refund_terms)).toBeVisible();
  expect(screen.getByText(fixtures.orderEvidence.order.quote.schedule_disclosure)).toBeVisible();
  expect(screen.getByText(fixtures.orderEvidence.order.quote.price_version_id)).toBeVisible();
  expect(screen.getByText("captured")).toBeVisible();
  expect(screen.getByText("pending admission")).toBeVisible();
  expect(screen.getByText("sample_capture_reference")).toBeVisible();
  expect(screen.getAllByText("₹1,180.01")).toHaveLength(2);
  expect(screen.queryByRole("button")).not.toBeInTheDocument();
  expect(screen.queryByRole("link")).not.toBeInTheDocument();
  expect(document.querySelector("script")).toBeNull();
  expect(fetch).not.toHaveBeenCalled();
  expect(JSON.stringify(fixtures.orderEvidence)).toBe(before);
  expect(Object.isFrozen(fixtures.orderEvidence.order.quote.tax_breakdown.components)).toBe(true);
});

it.each([
  { label: "missing capture projection", captures: null },
  { label: "empty capture records", captures: [] },
])("does not invent capture evidence for $label", ({ captures }) => {
  render(<OrderEvidenceReview source="fixture" state={{ status: "ready", data: { ...fixtures.orderEvidence, captures } }} />);
  expect(screen.queryByText("Captured amount")).not.toBeInTheDocument();
  expect(screen.getByText(captures === null ? /Capture records are not supplied/ : "No capture records are reported.")).toBeVisible();
  expect(screen.getAllByText("₹1,180.01")).toHaveLength(1);
});

it("renders a captured amount from its own evidence rather than the quote", () => {
  render(<OrderEvidenceReview source="fixture" state={{ status: "ready", data: {
    ...fixtures.orderEvidence,
    captures: [{ ...fixtures.orderEvidence.captures![0], amount_paise: 100 }],
  } }} />);
  expect(screen.getByText("₹1")).toBeVisible();
  expect(screen.getByText("₹1,180.01")).toBeVisible();
});

it("keeps held evidence visible, suppresses stale records when authority becomes unknown and disables refresh in flight", () => {
  const refresh = vi.fn();
  const held: ReviewState<OrderEvidenceSnapshot> = { status: "held", data: fixtures.orderEvidence };
  const view = render(<OrderEvidenceReview source="fixture" state={held} onRefresh={refresh} refreshing />);
  expect(screen.getByText("Review on hold")).toBeVisible();
  expect(screen.getByText(fixtures.orderEvidence.order.id)).toBeVisible();
  expect(screen.getByRole("button", { name: "Refreshing records..." })).toBeDisabled();
  expect(screen.getByRole("region", { name: "Order evidence" })).toHaveAttribute("aria-busy", "true");
  view.rerender(<OrderEvidenceReview source="service" state={{ status: "unknown" }} onRefresh={refresh} />);
  expect(screen.queryByText(fixtures.orderEvidence.order.id)).not.toBeInTheDocument();
  expect(screen.getByText("Outcome unknown")).toBeVisible();
});

it("does not imply that a cursor page is the complete purchase history", () => {
  render(<PurchasesReview source="fixture" state={{ status: "ready", data: { ...fixtures.purchases, next_cursor: "next-page" } }} />);
  expect(screen.getByText("More purchases exist beyond this page.")).toBeVisible();
  expect(screen.getByText("pending admission")).toBeVisible();
});
