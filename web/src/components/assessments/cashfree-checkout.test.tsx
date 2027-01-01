// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vitest";
import { createApiClient } from "@/lib/api";
import type { AssessmentOrder } from "@/lib/assessments-contract";
import { createSessionController } from "@/lib/session";
import { SessionProvider } from "../session-provider";
import { AssessmentCheckoutPage } from "./checkout";
import { assessmentOrderFixture } from "../../../tests/assessment-fixture";
import { jsonReply, sessionFixture } from "../../../tests/session-fixture";

vi.mock("next/script", () => ({ default: ({ src, onReady, onError }: { src: string; onReady: () => void; onError: () => void }) => <div data-testid="sdk-source" data-src={src}><button onClick={onReady}>Load payment script</button><button onClick={onError}>Fail payment script</button></div> }));
afterEach(() => { cleanup(); sessionStorage.clear(); vi.unstubAllGlobals(); vi.restoreAllMocks(); vi.clearAllMocks(); });
function cashfreeOrder(): AssessmentOrder {
  const order = assessmentOrderFixture();
  return { ...order, choice: { ...order.choice, nonproduction: false }, checkout: { provider: "cashfree", api_version: "2025-01-01", environment: "sandbox", payment_session_id: "private-unit-session", provider_order_id: "cashfree-unit-order", amount_paise: order.choice.total_paise, currency: "INR", expires_at: order.expires_at } };
}
const openedKey = () => `lb:assessment:v1:opened:${sessionFixture().account.id}:${assessmentOrderFixture().id}`;
function mount(order = cashfreeOrder(), handle?: (url: URL, init: RequestInit) => Response | Promise<Response> | undefined, capabilities: { checkout: boolean; assessment_checkout?: boolean } = { checkout: true }) {
  const calls: { path: string; method: string; body: unknown }[] = [];
  vi.stubGlobal("fetch", async (url: URL, init: RequestInit) => {
    calls.push({ path: url.pathname, method: init.method ?? "GET", body: init.body ? JSON.parse(String(init.body)) : undefined });
    if (url.pathname === "/v1/me") return jsonReply(sessionFixture());
    if (url.pathname === "/v1/capabilities") return jsonReply({ authentication: true, callbacks: false, ...capabilities });
    const handled = handle?.(url, init);
    if (handled !== undefined) return handled;
    if (url.pathname.endsWith("/resources")) return jsonReply({ resources: [] });
    if (url.pathname.endsWith("/invoices")) return jsonReply({ invoices: [] });
    if (url.pathname === `/v1/assessment-orders/${order.id}/refund`) return jsonReply({ refund: { order_id: order.id, state: "none", eligible: false, reason: "not_paid" } });
    if (url.pathname === `/v1/assessment-orders/${order.id}`) return jsonReply({ order });
    if (url.pathname.endsWith("/reconcile")) return jsonReply({ order });
    return jsonReply({ code: "not_found", message: "Unit route unavailable" }, 404);
  });
  const controller = createSessionController({ client: createApiClient("http://localhost:8080") });
  render(<SessionProvider controller={controller}><AssessmentCheckoutPage id={order.id} /></SessionProvider>);
  return { calls, controller };
}
async function open() { await userEvent.click(await screen.findByRole("button", { name: "Open secure payment" })); }

it.each([
  [{ checkout: false, assessment_checkout: true }, true],
  [{ checkout: true, assessment_checkout: false }, false],
  [{ checkout: true }, true], [{ checkout: false }, false],
])("uses the assessment capability with absent-only legacy fallback: %j", async (capabilities, enabled) => {
  const checkout = vi.fn().mockResolvedValue({});
  vi.stubGlobal("Cashfree", () => ({ checkout }));
  mount(cashfreeOrder(), undefined, capabilities);
  await screen.findByRole("button", { name: "Check payment status" });
  if (enabled) {
    await open();
    await waitFor(() => expect(checkout).toHaveBeenCalledTimes(1));
  } else {
    expect(await screen.findByText("Payment service is currently unavailable. Your existing order can still be checked.")).toBeVisible();
    expect(screen.queryByRole("button", { name: "Open secure payment" })).not.toBeInTheDocument();
    expect(checkout).not.toHaveBeenCalled();
  }
});

it.each([true, false])("uses Razorpay availability for a historical order when Cashfree availability differs: %s", async enabled => {
  const order = cashfreeOrder();
  order.checkout = { key_id: "old-key", provider_order_id: "old-order", amount_paise: order.choice.total_paise, currency: "INR", expires_at: order.expires_at };
  const opened = vi.fn();
  vi.stubGlobal("Razorpay", class { on = vi.fn(); open = opened; close = vi.fn(); });
  mount(order, undefined, { checkout: enabled, assessment_checkout: !enabled });
  await screen.findByRole("button", { name: "Check payment status" });
  if (enabled) {
    await open();
    await waitFor(() => expect(opened).toHaveBeenCalledTimes(1));
  } else {
    expect(await screen.findByText("Payment service is currently unavailable. Your existing order can still be checked.")).toBeVisible();
    expect(screen.queryByRole("button", { name: "Open secure payment" })).not.toBeInTheDocument();
    expect(opened).not.toHaveBeenCalled();
  }
});

it("loads only Cashfree after an explicit click, and never trusts a success-shaped SDK response", async () => {
  const { calls } = mount();
  expect(screen.queryByTestId("sdk-source")).not.toBeInTheDocument();
  await open();
  expect(screen.getByTestId("sdk-source")).toHaveAttribute("data-src", "https://sdk.cashfree.com/js/v3/cashfree.js");
  const checkout = vi.fn().mockResolvedValue({ paymentDetails: { status: "SUCCESS" } });
  const factory = vi.fn(() => ({ checkout }));
  const razorpay = vi.fn();
  vi.stubGlobal("Cashfree", factory);
  vi.stubGlobal("Razorpay", razorpay);
  await userEvent.click(screen.getByRole("button", { name: "Load payment script" }));
  await screen.findByText("The server returned the current order status. A pending order does not confirm payment.");
  expect(factory).toHaveBeenCalledWith({ mode: "sandbox" });
  expect(checkout).toHaveBeenCalledExactlyOnceWith({ paymentSessionId: "private-unit-session", redirectTarget: "_self" });
  expect(razorpay).not.toHaveBeenCalled();
  expect(screen.queryByRole("link", { name: "View my certificates" })).not.toBeInTheDocument();
  const posts = calls.filter(call => call.method === "POST");
  expect(posts).toEqual([{ path: `/v1/assessment-orders/${cashfreeOrder().id}/reconcile`, method: "POST", body: {} }]);
  expect(calls.at(-1)?.path).toBe(`/v1/assessment-orders/${cashfreeOrder().id}`);
  expect(JSON.stringify(sessionStorage)).not.toContain("private-unit-session");
  expect(document.body.textContent).not.toContain("private-unit-session");
});

it("checks the current assessment capability again before opening the provider", async () => {
  const capabilities = { checkout: true, assessment_checkout: true };
  const checkout = vi.fn();
  vi.stubGlobal("Cashfree", () => ({ checkout }));
  mount(cashfreeOrder(), undefined, capabilities);
  await screen.findByRole("button", { name: "Open secure payment" });
  capabilities.assessment_checkout = false;
  await open();
  await waitFor(() => expect(screen.getByRole("button", { name: "Check payment status" })).toBeEnabled());
  expect(checkout).not.toHaveBeenCalled();
  expect(sessionStorage.getItem(openedKey())).toBeNull();
});

it("unlocks only after reconciliation and a confirmed owner order read", async () => {
  const order = cashfreeOrder();
  let reconciled = false;
  let finish: ((response: Response) => void) | undefined;
  mount(order, (url, init) => {
    if (url.pathname.endsWith("/reconcile")) {
      expect(new Headers(init.headers).get("X-CSRF-Token")).toBe("test-csrf");
      reconciled = true;
      return jsonReply({ order: { ...order, status: "paid", payment_state: "paid", checkout: null } });
    }
    if (reconciled && url.pathname.endsWith(order.id)) return new Promise(resolve => { finish = resolve; });
  });
  vi.stubGlobal("Cashfree", () => ({ checkout: vi.fn().mockResolvedValue({}) }));
  await open();
  await waitFor(() => expect(finish).toBeDefined());
  expect(screen.queryByRole("link", { name: "View my certificates" })).not.toBeInTheDocument();
  await act(async () => finish?.(jsonReply({ order: { ...order, status: "paid", payment_state: "paid", checkout: null } })));
  expect(await screen.findByRole("link", { name: "View my certificates" })).toBeVisible();
  expect(sessionStorage.getItem(openedKey())).toBeNull();
});

it.each(["pending", "network", "paid202"])("retains the opened order after uncertain %s reconciliation across reload", async kind => {
  const order = cashfreeOrder();
  const handler = (url: URL) => {
    if (!url.pathname.endsWith("/reconcile")) return;
    if (kind === "network") return Promise.reject(new Error("Response lost"));
    return jsonReply({ order: kind === "paid202" ? { ...order, status: "paid", payment_state: "paid", checkout: null } : { ...order, checkout: null, payment_state: "processing" } }, 202);
  };
  const { calls } = mount(order, handler);
  const checkout = vi.fn().mockResolvedValue({ paymentDetails: {} });
  vi.stubGlobal("Cashfree", () => ({ checkout }));
  await open();
  await screen.findByRole("alert");
  expect(sessionStorage.getItem(openedKey())).toBe("true");
  expect(screen.queryByRole("link", { name: "View my certificates" })).not.toBeInTheDocument();
  expect(screen.queryByRole("button", { name: "Open secure payment" })).not.toBeInTheDocument();
  cleanup();
  mount(order, handler);
  await screen.findByRole("button", { name: "Check payment status" });
  expect(sessionStorage.getItem(openedKey())).toBe("true");
  expect(checkout).toHaveBeenCalledTimes(1);
  expect(calls.filter(call => call.path.endsWith("/verify") || call.path === "/v1/assessment-orders")).toEqual([]);
});

it.each(["failed", "cancelled"])("keeps access locked after a %s SDK outcome", async kind => {
  const order = cashfreeOrder();
  let checked = false;
  mount(order, url => {
    if (url.pathname.endsWith("/reconcile")) checked = true;
    if (checked) return jsonReply({ order: { ...order, checkout: null, payment_state: "failed" } });
  });
  vi.stubGlobal("Cashfree", () => ({ checkout: vi.fn().mockRejectedValue(new Error(kind)) }));
  await open();
  await screen.findByRole("alert");
  expect(sessionStorage.getItem(openedKey())).toBe("true");
  expect(screen.queryByRole("link", { name: "View my certificates" })).not.toBeInTheDocument();
  await userEvent.click(screen.getByRole("button", { name: "Check payment status" }));
  await waitFor(() => expect(sessionStorage.getItem(openedKey())).toBeNull());
  expect(await screen.findByRole("heading", { name: "Payment was not completed." })).toBeVisible();
  expect(screen.queryByRole("link", { name: "View my certificates" })).not.toBeInTheDocument();
});

it.each(["unmount", "sign-out"])("retains the opened lock and makes no confirmation request after %s", async boundary => {
  let finish: ((value: unknown) => void) | undefined;
  const { calls, controller } = mount();
  vi.stubGlobal("Cashfree", () => ({ checkout: () => new Promise(resolve => { finish = resolve; }) }));
  await open();
  await waitFor(() => expect(finish).toBeDefined());
  if (boundary === "unmount") cleanup();
  else await act(async () => controller.forget());
  await act(async () => finish?.({ paymentDetails: { status: "SUCCESS" } }));
  expect(sessionStorage.getItem(openedKey())).toBe("true");
  expect(calls.filter(call => call.method === "POST")).toEqual([]);
});

it.each(["script", "factory"])("checks expiry again at the %s boundary", async boundary => {
  let elapsed = 0;
  vi.spyOn(performance, "now").mockImplementation(() => elapsed);
  const order = cashfreeOrder();
  let reads = 0;
  mount(order, url => {
    if (url.pathname.endsWith(order.id) && ++reads > 1 && boundary === "script") elapsed = 1_300_000;
    return undefined;
  });
  await open();
  const checkout = vi.fn();
  vi.stubGlobal("Cashfree", () => { if (boundary === "factory") elapsed = 1_300_000; return { checkout }; });
  await userEvent.click(screen.getByRole("button", { name: "Load payment script" }));
  await waitFor(() => expect(screen.getByRole("button", { name: "Check payment status" })).toBeEnabled());
  expect(checkout).not.toHaveBeenCalled();
  expect(sessionStorage.getItem(openedKey())).toBe(boundary === "factory" ? "true" : null);
});

it("preserves historical Razorpay handoff and its original proof endpoint", async () => {
  const order = cashfreeOrder();
  order.checkout = { key_id: "old-key", provider_order_id: "old-order", amount_paise: order.choice.total_paise, currency: "INR", expires_at: order.expires_at };
  const { calls } = mount(order, url => url.pathname.endsWith("/verify") ? jsonReply({ order: { ...order, status: "paid", payment_state: "paid", checkout: null } }) : undefined);
  let handler: ((proof: unknown) => void) | undefined;
  const opened = vi.fn();
  vi.stubGlobal("Razorpay", class { constructor(options: { handler: typeof handler }) { handler = options.handler; } on = vi.fn(); open = opened; close = vi.fn(); });
  const cashfree = vi.fn();
  vi.stubGlobal("Cashfree", cashfree);
  await open();
  await waitFor(() => expect(opened).toHaveBeenCalledTimes(1));
  const proof = { razorpay_order_id: "old-order", razorpay_payment_id: "old-payment", razorpay_signature: "unit-proof" };
  await act(async () => handler?.(proof));
  expect(await screen.findByRole("link", { name: "View my certificates" })).toBeVisible();
  expect(cashfree).not.toHaveBeenCalled();
  expect(calls.filter(call => call.method === "POST")).toEqual([{ path: `/v1/assessment-orders/${order.id}/verify`, method: "POST", body: proof }]);
});
