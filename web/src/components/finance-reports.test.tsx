// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { FinanceReports, Disputes } from "./finance-reports";
import { SessionProvider } from "./session-provider";
import { createSessionController } from "@/lib/session";
import { createApiClient } from "@/lib/api";
import { sessionFixture, jsonReply } from "../../tests/session-fixture";
import {
  financeIds as ids,
  disputeFixture,
  financeCapabilities,
} from "../../tests/finance-fixture";
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});
function setup(disputeCurrency = "INR") {
  vi.stubGlobal("fetch", async (url: URL) => {
    if (url.pathname === "/v1/me") return jsonReply(sessionFixture("admin"));
    if (url.pathname === "/v1/capabilities")
      return jsonReply(financeCapabilities);
    if (url.pathname.includes("/disputes/"))
      return jsonReply({
        dispute: { ...disputeFixture(), currency: disputeCurrency },
      });
    if (url.pathname.endsWith("reconciliation"))
      return jsonReply({
        id: null,
        revision: 0,
        date: url.searchParams.get("date"),
        timezone: "Asia/Kolkata",
        status: "held",
        observed_at: null,
        exceptions: [
          {
            code: "provider_window_unverified",
            order_id: null,
            provider_id: null,
          },
        ],
        allowed_actions: { reconcile: true },
        last_operation_id: null,
        operation_status: "confirmed",
      });
    return jsonReply({
      settlements: [
        {
          id: ids.order,
          provider_settlement_id: "test_settlement",
          status: "created",
          currency: null,
          gross_paise: "9007199254740993",
          fees_paise: null,
          fee_tax_paise: null,
          net_paise: "-9223372036854775808",
          bank_reference: null,
          settled_at: null,
          observed_at: "2027-01-01T00:00:00Z",
          reconciliation_status: "pending",
        },
      ],
      next_cursor: null,
    });
  });
  const controller = createSessionController({
    client: createApiClient("http://127.0.0.1:8080"),
  });
  return (child: React.ReactNode) =>
    render(<SessionProvider controller={controller}>{child}</SessionProvider>);
}
it("keeps report actions hidden from admin and unknown currency explicit", async () => {
  setup()(<FinanceReports />);
  expect(
    await screen.findByText(
      "9,00,71,99,25,47,40,993 minor units (currency unavailable)",
    ),
  ).toBeVisible();
  expect(
    screen.queryByRole("button", { name: "Reconcile reporting date" }),
  ).not.toBeInTheDocument();
  expect(screen.getByText("Bank arrival not confirmed")).toBeVisible();
});
it("separates local dispute review from provider resolution without admin mutations", async () => {
  setup()(<Disputes id={ids.dispute} />);
  expect(
    await screen.findByText(
      /Local review does not resolve the provider dispute/,
    ),
  ).toBeVisible();
  expect(
    screen.queryByRole("button", { name: "Mark reviewed" }),
  ).not.toBeInTheDocument();
  expect(
    screen.queryByRole("button", { name: "Suspend access for this case" }),
  ).not.toBeInTheDocument();
});
it.each(["USD", "JPY"])(
  "renders a supplied %s dispute in exact minor units without an inferred rupee value",
  async (currency) => {
    setup(currency)(<Disputes id={ids.dispute} />);
    expect(
      await screen.findByText(`10,000 minor units (${currency})`),
    ).toBeVisible();
    expect(screen.queryByText("₹100.00")).not.toBeInTheDocument();
  },
);
