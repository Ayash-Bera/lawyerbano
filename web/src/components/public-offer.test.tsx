// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { PublicOffer, type OfferBinding, type PublicOfferDecision } from "./public-offer";

const binding: OfferBinding = {
  course_id: "11111111-1111-1111-1111-111111111111",
  batch_id: "22222222-2222-2222-2222-222222222222",
  price_version_id: "33333333-3333-3333-3333-333333333333",
  policy_version_id: "44444444-4444-4444-4444-444444444444",
  course_revision: 2,
  batch_revision: 3,
};
function decision(overrides: Partial<PublicOfferDecision> = {}): PublicOfferDecision {
  return {
    state: "open", binding, can_request_quote: true,
    effective_sales_close_at: "2026-12-01T04:30:00Z",
    server_now: "2026-12-01T04:00:00Z", ...overrides,
  };
}
afterEach(() => { cleanup(); vi.restoreAllMocks(); vi.useRealTimers(); });

it("passes exactly the displayed immutable binding to quote review", () => {
  const request = vi.fn();
  render(<PublicOffer offer={{ status: "ready", decision: decision() }} expected={binding} onRequestQuote={request} />);
  fireEvent.click(screen.getByRole("button", { name: "Review quote" }));
  expect(request).toHaveBeenCalledExactlyOnceWith(binding);
  expect(screen.getByText(/does not reserve admission/)).toBeVisible();
});
it.each(["loading", "unavailable", "stale"] as const)("denies %s availability", (status) => {
  render(<PublicOffer offer={{ status }} expected={binding} onRequestQuote={vi.fn()} />);
  expect(screen.getByRole("button")).toBeDisabled();
});
it.each(["course_id", "batch_id", "price_version_id", "policy_version_id", "course_revision", "batch_revision"] as const)("rejects a mismatched %s", (key) => {
  const mismatch = { ...binding, [key]: typeof binding[key] === "number" ? 9 : "99999999-9999-9999-9999-999999999999" };
  render(<PublicOffer offer={{ status: "ready", decision: decision() }} expected={mismatch} onRequestQuote={vi.fn()} />);
  expect(screen.getByRole("heading")).toHaveTextContent("Offer unavailable");
  expect(screen.getByRole("button")).toBeDisabled();
});
it.each(["upcoming", "closed", "unavailable"] as const)("never upgrades the server %s state", (state) => {
  render(<PublicOffer offer={{ status: "ready", decision: decision({ state, can_request_quote: false }) }} expected={binding} onRequestQuote={vi.fn()} />);
  expect(screen.getByRole("button")).toBeDisabled();
});
it("rejects an inconsistent server eligibility flag", () => {
  render(<PublicOffer offer={{ status: "ready", decision: decision({ state: "closed" }) }} expected={binding} onRequestQuote={vi.fn()} />);
  expect(screen.getByRole("heading")).toHaveTextContent("Offer unavailable");
});
it("closes at the exact server cutoff regardless of the device date", () => {
  vi.spyOn(Date, "now").mockReturnValue(0);
  render(<PublicOffer offer={{ status: "ready", decision: decision({ server_now: "2026-12-01T04:30:00Z" }) }} expected={binding} onRequestQuote={vi.fn()} />);
  expect(screen.getByRole("heading")).toHaveTextContent("Sales closed");
  expect(screen.getByRole("button")).toBeDisabled();
});
it("rechecks elapsed time at click even before the display timer updates", () => {
  const clock = vi.spyOn(performance, "now").mockReturnValue(0);
  const request = vi.fn();
  render(<PublicOffer offer={{ status: "ready", decision: decision({ server_now: "2026-12-01T04:29:59Z" }) }} expected={binding} onRequestQuote={request} />);
  clock.mockReturnValue(1000);
  fireEvent.click(screen.getByRole("button"));
  expect(request).not.toHaveBeenCalled();
});
it("updates the display at the cutoff and resets its clock for a fresh decision", () => {
  vi.useFakeTimers();
  const clock = vi.spyOn(performance, "now").mockReturnValue(0);
  const request = vi.fn();
  const { rerender } = render(<PublicOffer offer={{ status: "ready", decision: decision({ server_now: "2026-12-01T04:29:59Z" }) }} expected={binding} onRequestQuote={request} />);
  clock.mockReturnValue(1000);
  act(() => { vi.advanceTimersByTime(1000); });
  expect(screen.getByRole("heading")).toHaveTextContent("Sales closed");
  expect(screen.getByRole("button")).toBeDisabled();
  rerender(<PublicOffer offer={{ status: "ready", decision: decision({ server_now: "2026-12-01T04:30:00Z", effective_sales_close_at: "2026-12-01T05:00:00Z" }) }} expected={binding} onRequestQuote={request} />);
  expect(screen.getByRole("button")).toBeEnabled();
});
it("keeps late offerings separate and unavailable", () => {
  render(<PublicOffer kind="late" offer={{ status: "ready", decision: decision() }} expected={binding} onRequestQuote={vi.fn()} />);
  expect(screen.getByRole("heading")).toHaveTextContent("Late offering unavailable");
  expect(screen.getByRole("button")).toBeDisabled();
});
it("requires an integrated quote action and respects pending work", () => {
  const { rerender } = render(<PublicOffer offer={{ status: "ready", decision: decision() }} expected={binding} />);
  expect(screen.getByRole("button")).toBeDisabled();
  rerender(<PublicOffer busy offer={{ status: "ready", decision: decision() }} expected={binding} onRequestQuote={vi.fn()} />);
  expect(screen.getByRole("button")).toBeDisabled();
});
