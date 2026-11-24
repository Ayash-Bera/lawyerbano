// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import ReviewPage from "@/app/orders/[id]/review/page";
import OrderPage from "@/app/orders/[id]/page";
import { createApiClient } from "@/lib/api";
import { orderSchema } from "@/lib/checkout-contract";
import { createSessionController } from "@/lib/session";
import { checkoutIds as ids, orderFixture } from "../../tests/checkout-fixture";
import { jsonReply, sessionFixture } from "../../tests/session-fixture";
import { SessionProvider } from "./session-provider";

afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

async function mount(options: { id?: string; purchases?: boolean; capabilityStatus?: number; identityStatus?: number; foreignOwner?: boolean; pending?: boolean; incomplete?: boolean } = {}) {
  let me = sessionFixture();
  me.account.id = ids.student;
  if (options.incomplete) me.account.profile_complete = false;
  const order = orderSchema.parse(orderFixture());
  if (options.foreignOwner) order.quote.student_id = ids.course;
  let orderReply: () => Response | Promise<Response> = () => jsonReply({ order }, options.pending ? 202 : 200);
  const requests: { path: string; method: string }[] = [];
  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = new URL(String(input)).pathname;
    requests.push({ path, method: init?.method ?? "GET" });
    if (path === "/v1/me") return options.identityStatus === 401
      ? jsonReply({ code: "authentication_required", message: "Sign in" }, 401) : jsonReply(me);
    if (path === "/v1/capabilities") return options.capabilityStatus === 503
      ? jsonReply({ code: "unavailable", message: "Unavailable" }, 503)
      : jsonReply({ authentication: true, purchases: options.purchases ?? true, checkout: false, callbacks: false });
    if (path === `/v1/orders/${ids.order}`) return orderReply();
    throw new Error(`Unexpected request: ${path}`);
  });
  const controller = createSessionController({ client: createApiClient("http://127.0.0.1:18129") });
  await controller.bootstrap();
  const page = await ReviewPage({ params: Promise.resolve({ id: options.id ?? ids.order }) });
  await act(async () => { render(<SessionProvider controller={controller}>{page}</SessionProvider>); });
  return {
    controller, order, requests,
    reply: (next: () => Response | Promise<Response>) => { orderReply = next; },
    changeAccount: () => { me = { ...me, account: { ...me.account, id: ids.course } }; },
  };
}

it("mounts parsed owned evidence and frozen disclosures with no capture or payment invention", async () => {
  const h = await mount();
  await screen.findByRole("region", { name: "Purchase disclosures" });
  const evidence = screen.getByRole("region", { name: "Order evidence" });
  expect(within(evidence).getByText(h.order.quote.course_title)).toBeVisible();
  expect(within(evidence).getByText(/Capture records are not supplied by this view/)).toBeVisible();
  expect(within(evidence).queryByText("No capture records are reported.")).toBeNull();
  expect(screen.getByRole("region", { name: "Purchase disclosures" })).toBeVisible();
  expect(screen.queryByRole("button", { name: /Pay|Verify|Reconcile|Refund|Accept/ })).toBeNull();
  expect(document.body.textContent).not.toContain(h.order.checkout!.key_id);
  expect(h.requests.every(request => request.method === "GET" && ["/v1/me", "/v1/capabilities", `/v1/orders/${ids.order}`].includes(request.path))).toBe(true);
});

it("preserves a pending read as held while displaying only its parsed stored record", async () => {
  await mount({ pending: true });
  expect(await screen.findByText("Review on hold")).toBeVisible();
  expect(screen.queryByText("Purchase confirmed")).toBeVisible();
  expect(screen.queryByRole("button", { name: /Pay|Verify|Reconcile/ })).toBeNull();
});

it("refuses a parsed order whose quote belongs to another account", async () => {
  const h = await mount({ foreignOwner: true });
  expect(await screen.findByText("Outcome unknown")).toBeVisible();
  expect(screen.queryByText(h.order.quote.course_title)).toBeNull();
  expect(screen.queryByRole("region", { name: "Purchase disclosures" })).toBeNull();
});

it.each([403, 404, 503])("hides prior order and quote data during refresh and after %s", async status => {
  const h = await mount();
  await screen.findByRole("region", { name: "Purchase disclosures" });
  let resolve!: (reply: Response) => void;
  h.reply(() => new Promise<Response>(done => { resolve = done; }));
  fireEvent.click(screen.getByRole("button", { name: "Refresh records" }));
  await screen.findByText("Loading records");
  expect(screen.queryByText(h.order.quote.course_title)).toBeNull();
  expect(screen.queryByRole("region", { name: "Purchase disclosures" })).toBeNull();
  await act(async () => { resolve(jsonReply({ code: status === 503 ? "unavailable" : "not_found", message: "Unavailable" }, status)); });
  expect(await screen.findByText(status === 503 ? "Records could not be loaded" : "Review closed")).toBeVisible();
  expect(screen.queryByText(h.order.quote.course_title)).toBeNull();
});

it("hides cached records after changing account and rejects a late original response", async () => {
  const h = await mount();
  await screen.findByRole("region", { name: "Purchase disclosures" });
  let resolve!: (reply: Response) => void;
  let reads = 0;
  h.reply(() => ++reads === 1 ? new Promise<Response>(done => { resolve = done; })
    : jsonReply({ code: "not_found", message: "Not found" }, 404));
  fireEvent.click(screen.getByRole("button", { name: "Refresh records" }));
  await screen.findByText("Loading records");
  h.changeAccount();
  await act(() => h.controller.bootstrap());
  await act(async () => { resolve(jsonReply({ order: h.order })); });
  await screen.findByText("Review closed");
  expect(screen.queryByText(h.order.quote.course_title)).toBeNull();
  expect(screen.queryByRole("region", { name: "Purchase disclosures" })).toBeNull();
});

it("keeps historical owned evidence readable with an incomplete current profile", async () => {
  await mount({ incomplete: true });
  expect(await screen.findByRole("region", { name: "Purchase disclosures" })).toBeVisible();
});

it.each([{ purchases: false }, { capabilityStatus: 503 }, { identityStatus: 401 }, { id: "invalid" }])("does not read an order when the route cannot establish availability: %j", async options => {
  const h = await mount(options);
  expect(screen.queryByRole("region", { name: "Purchase disclosures" })).toBeNull();
  expect(h.requests.some(request => request.path.startsWith("/v1/orders/"))).toBe(false);
});

it("adds a canonical review link to the existing actual order page", async () => {
  const page = await OrderPage({ params: Promise.resolve({ id: ids.order }) });
  const controller = createSessionController({ client: createApiClient("") });
  render(<SessionProvider controller={controller}>{page}</SessionProvider>);
  expect(screen.getByRole("link", { name: "Review recorded purchase evidence" })).toHaveAttribute("href", `/orders/${ids.order}/review`);
});
