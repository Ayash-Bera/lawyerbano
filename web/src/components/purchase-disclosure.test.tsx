// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, expect, it } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { quoteSchema } from "@/lib/checkout-contract";
import { quoteFixture } from "../../tests/checkout-fixture";
import { PurchaseDisclosure } from "./purchase-disclosure";

afterEach(cleanup);
const fixture = () => quoteSchema.parse(quoteFixture());

it("renders the frozen quote amounts, terms and version references", () => {
  const quote = fixture();
  render(<PurchaseDisclosure disclosure={{ status: "ready", quote }} quoteId={quote.id} />);
  expect(screen.getByText(quote.refund_terms)).toBeVisible();
  expect(screen.getByText(quote.schedule_disclosure)).toBeVisible();
  expect(screen.getByText("₹1,180.01")).toBeVisible();
  expect(screen.getByText(quote.price_version_id)).toBeInTheDocument();
  expect(screen.getByText(quote.policy_version_id)).toBeInTheDocument();
  expect(screen.getByText(quote.tax_profile_version_id)).toBeInTheDocument();
  expect(screen.getByText(/server-confirmed purchase date/)).toBeVisible();
  expect(screen.queryByRole("button")).not.toBeInTheDocument();
});
it("rejects a different quote instead of silently replacing the reviewed terms", () => {
  const quote = fixture();
  render(<PurchaseDisclosure disclosure={{ status: "ready", quote }} quoteId="99999999-9999-9999-9999-999999999999" />);
  expect(screen.getByRole("alert")).toHaveTextContent("Purchase disclosures unavailable");
  expect(screen.queryByText(quote.refund_terms)).not.toBeInTheDocument();
});
it.each(["loading", "unavailable"] as const)("shows no invented terms or tax for %s", (status) => {
  render(<PurchaseDisclosure disclosure={{ status }} quoteId="unknown" />);
  expect(screen.queryByText(/GST|₹|refund.*days/i)).not.toBeInTheDocument();
  expect(screen.queryByRole("button")).not.toBeInTheDocument();
});
it("rejects inconsistent tax arithmetic instead of displaying a partial quote", () => {
  const quote = fixture();
  quote.total_paise += 1;
  render(<PurchaseDisclosure disclosure={{ status: "ready", quote }} quoteId={quote.id} />);
  expect(screen.getByRole("alert")).toHaveTextContent("Purchase disclosures unavailable");
});
it("keeps an expired quote visible without implying that its order was canceled", () => {
  const quote = fixture();
  quote.server_now = quote.expires_at;
  render(<PurchaseDisclosure disclosure={{ status: "ready", quote }} quoteId={quote.id} />);
  expect(screen.getByRole("status")).toHaveTextContent("expired at the last server check");
  expect(screen.getByRole("status")).toHaveTextContent("existing order may still need payment verification");
  expect(screen.getByText(quote.refund_terms)).toBeVisible();
});
it("removes previous terms when the parent withdraws the disclosure", () => {
  const quote = fixture();
  const { rerender } = render(<PurchaseDisclosure disclosure={{ status: "ready", quote }} quoteId={quote.id} />);
  rerender(<PurchaseDisclosure disclosure={{ status: "unavailable" }} quoteId={quote.id} />);
  expect(screen.queryByText(quote.refund_terms)).not.toBeInTheDocument();
  expect(screen.queryByText(quote.tax_profile_version_id)).not.toBeInTheDocument();
});
