// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, expect, it, vi } from "vitest";
import { cleanup, render, screen, within } from "@testing-library/react";
import { createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import { SessionProvider } from "../session-provider";
import { AssessmentPurchasesPage } from "./purchases";
import { assessmentIds, assessmentOrderFixture } from "../../../tests/assessment-fixture";
import { jsonReply, sessionFixture } from "../../../tests/session-fixture";

vi.mock("next/navigation", () => ({ usePathname: () => "/assessments/purchases", useRouter: () => ({ push: vi.fn() }) }));
afterEach(() => { cleanup(); vi.unstubAllGlobals(); vi.unstubAllEnvs(); });

function setup(response: () => Response, signedIn = true) {
  const orders = vi.fn(response);
  vi.stubGlobal("fetch", async (url: URL) => {
    if (url.pathname === "/v1/me") return signedIn ? jsonReply(sessionFixture()) : jsonReply({ code: "unauthorized", message: "Signed out" }, 401);
    if (url.pathname === "/v1/capabilities") return jsonReply({ authentication: false, staff: false, staff_catalogue: false, instructor_catalogue: false, checkout: false, callbacks: false });
    if (url.pathname === "/v1/me/assessment-orders") return orders();
    return jsonReply({ code: "not_found", message: "Unit route unavailable" }, 404);
  });
  render(<SessionProvider controller={createSessionController({ client: createApiClient("http://localhost:8080") })}><AssessmentPurchasesPage /></SessionProvider>);
  return orders;
}

it("lists actual order totals and states without granting downloads or creating another checkout", async () => {
  const original = assessmentOrderFixture();
  const refunded = { ...original, id: assessmentIds.second, status: "revoked", payment_state: "refunded" };
  setup(() => jsonReply({ orders: [original, refunded] }));
  expect(await screen.findByText("Payment pending")).toBeVisible();
  expect(screen.getByText("Refunded")).toBeVisible();
  const orders = screen.getAllByRole("article");
  expect(orders).toHaveLength(2);
  expect(within(orders[0]).getByText("₹7")).toBeVisible();
  expect(within(orders[0]).getByRole("link", { name: "View purchase" })).toHaveAttribute("href", `/assessments/checkout/${original.id}`);
  expect(within(orders[1]).getByRole("link", { name: "View purchase" })).toHaveAttribute("href", `/assessments/checkout/${refunded.id}`);
  expect(screen.queryByRole("button", { name: /download|checkout|buy/i })).not.toBeInTheDocument();
});

it("distinguishes an empty purchase history from an unavailable order service", async () => {
  setup(() => jsonReply({ code: "dependency_unavailable", message: "Offline" }, 503));
  expect(await screen.findByRole("alert")).toHaveTextContent("We cannot load this information right now.");
  expect(screen.queryByText("No purchases yet.")).not.toBeInTheDocument();
});

it("does not read private purchase history while signed out", async () => {
  const orders = setup(() => jsonReply({ orders: [] }), false);
  expect(await screen.findByRole("heading", { name: "Your account comes first." })).toBeVisible();
  expect(orders).not.toHaveBeenCalled();
});
