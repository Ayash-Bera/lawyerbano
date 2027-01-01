// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { webcrypto } from "node:crypto";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vitest";
import { createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import type { AssessmentInvoice, AssessmentRefund } from "@/lib/assessments-commercial-contract";
import { SessionProvider } from "../session-provider";
import { OrderResources } from "./resources";
import { OrderRefund } from "./refunds";
import { OrderInvoices } from "./invoices";
import { PublicPrices } from "./purchase";
import { commercialChoiceFixture, commercialIds } from "../../../tests/assessment-commercial-fixture";
import { assessmentIds, assessmentOrderFixture } from "../../../tests/assessment-fixture";
import { jsonReply, sessionFixture } from "../../../tests/session-fixture";

const downloads = vi.hoisted(() => vi.fn());
vi.mock("./commercial-action", async importOriginal => ({ ...await importOriginal<object>(), saveAssessmentFile: downloads }));
vi.mock("next/navigation", () => ({ useRouter: () => ({ push: vi.fn() }), usePathname: () => "/" }));
afterEach(() => { cleanup(); sessionStorage.clear(); vi.unstubAllGlobals(); vi.clearAllMocks(); });
const order = () => ({ ...assessmentOrderFixture(), choice: commercialChoiceFixture(), status: "paid" as const, payment_state: "paid" as const });
const refund = (): AssessmentRefund => ({ order_id: assessmentIds.order, state: "none", eligible: true, reason: "eligible" });
const invoice = (): AssessmentInvoice => ({ id: commercialIds.invoice, number: "TEST-INVOICE-1", kind: "invoice", status: "ready", download_path: `/v1/assessment-invoices/${commercialIds.invoice}/download`, delivery_state: "pending" });
function mount(children: React.ReactNode, handle: (url: URL, init: RequestInit) => Response | Promise<Response> | undefined) {
  vi.stubGlobal("crypto", webcrypto);
  vi.stubGlobal("fetch", (url: URL, init: RequestInit) => {
    if (url.pathname === "/v1/me") return Promise.resolve(jsonReply(sessionFixture()));
    if (url.pathname === "/v1/capabilities") return Promise.resolve(jsonReply({ authentication: true, callbacks: false, checkout: false }));
    return Promise.resolve(handle(url, init) ?? jsonReply({ code: "not_found", message: "Not available" }, 404));
  });
  const controller = createSessionController({ client: createApiClient("http://localhost:8080") });
  render(<SessionProvider controller={controller}>{children}</SessionProvider>);
  return controller;
}

it("shows the same assessment with explicit server tier resources and total", () => {
  render(<PublicPrices choices={[commercialChoiceFixture("certificate"), commercialChoiceFixture()]} />);
  const certificate = screen.getByRole("heading", { name: "TEST assessment and certificate" }).closest("section")!;
  const resources = screen.getByRole("heading", { name: "TEST assessment and resource pack" }).closest("section")!;
  expect(within(certificate).queryByText("Included resources")).not.toBeInTheDocument();
  expect(within(resources).getByText("TEST Legal dictionary")).toBeVisible();
  expect(within(resources).getByText("₹399")).toBeVisible();
  expect(within(certificate).getAllByText("₹299")).toHaveLength(2);
  expect(screen.queryByText(/16,549/)).not.toBeInTheDocument();
});

it.each(["grant", "redemption"])("keeps a lost grant request key, then permits a fresh link after an expired %s", async expiresAt => {
  const resource = commercialChoiceFixture().commercial!.resources[0];
  const grant = { id: commercialIds.grant, download_path: `/v1/assessment-resource-downloads/${commercialIds.grant}`, expires_at: "2027-01-01T12:00:00Z" };
  const posted: string[] = [];
  let redemptions = 0;
  mount(<OrderResources order={order()} />, (url, init) => {
    if (url.pathname.endsWith("/resources")) return jsonReply({ resources: [{ resource, state: "active" }] });
    if (url.pathname.endsWith("/download-grants")) {
      posted.push(new Headers(init.headers).get("Idempotency-Key")!);
      if (posted.length === 1) return Promise.reject(new Error("Lost grant response"));
      if (posted.length === 2 && expiresAt === "grant") return jsonReply({ code: "operation_conflict", message: "Grant expired" }, 409);
      return jsonReply({ download: grant });
    }
    if (url.pathname === grant.download_path) {
      redemptions++;
      return redemptions === 1 && expiresAt === "redemption" ? jsonReply({ code: "operation_conflict", message: "Grant expired" }, 409) : new Response("test", { headers: { "Content-Type": "application/octet-stream" } });
    }
  });
  await userEvent.click(await screen.findByRole("button", { name: "Download TEST Legal bundle" }));
  await screen.findByRole("alert");
  expect(screen.queryByRole("button", { name: "Request a new download link" })).not.toBeInTheDocument();
  await userEvent.click(screen.getByRole("button", { name: "Retry download TEST Legal bundle" }));
  await userEvent.click(await screen.findByRole("button", { name: "Request a new download link" }));
  await waitFor(() => expect(downloads).toHaveBeenCalledExactlyOnceWith(expect.any(Blob), resource.filename));
  expect(posted).toHaveLength(3);
  expect(posted[1]).toBe(posted[0]);
  expect(posted[2]).not.toBe(posted[0]);
  expect(redemptions).toBe(expiresAt === "grant" ? 1 : 2);
});

it.each(["unavailable", "revoked"])("never mints a download when server access is %s", async state => {
  const mutations = vi.fn();
  mount(<OrderResources order={order()} />, (url, init) => {
    if (init.method === "POST") mutations();
    if (url.pathname.endsWith("/resources")) return jsonReply({ resources: [{ resource: commercialChoiceFixture().commercial!.resources[0], state }] });
  });
  await screen.findByRole("heading", { name: "TEST Legal bundle" });
  expect(screen.queryByRole("button", { name: /Download TEST/ })).not.toBeInTheDocument();
  expect(mutations).not.toHaveBeenCalled();
});

it("retries an uncertain refund with unchanged details and key, then refreshes the owner order", async () => {
  const posted: { key: string | null; body: string }[] = [];
  const refresh = vi.fn().mockResolvedValue(undefined);
  mount(<OrderRefund order={order()} refreshOrder={refresh} />, (url, init) => {
    if (!url.pathname.endsWith("/refund")) return;
    if (init.method !== "POST") return jsonReply({ refund: refund() });
    posted.push({ key: new Headers(init.headers).get("Idempotency-Key"), body: String(init.body) });
    if (posted.length === 1) return Promise.reject(new Error("Lost refund response"));
    return jsonReply({ refund: { ...refund(), id: commercialIds.refund, state: "pending" } });
  });
  await userEvent.type(await screen.findByLabelText("Details"), "TEST unused purchase");
  await userEvent.click(screen.getByRole("button", { name: "Request full refund" }));
  const retry = await screen.findByRole("button", { name: "Retry existing refund request" });
  await waitFor(() => expect(retry).toBeEnabled());
  expect(screen.getByLabelText("Details")).toBeDisabled();
  await userEvent.click(retry);
  expect(await screen.findByText("Processing, not yet confirmed")).toBeVisible();
  expect(screen.queryByText("Refund confirmed")).not.toBeInTheDocument();
  expect(posted).toHaveLength(2); expect(posted[1]).toEqual(posted[0]);
  expect(refresh).toHaveBeenCalledTimes(1);
});

it("keeps manual review available when automatic eligibility is not confirmed", async () => {
  const posted: unknown[] = [];
  mount(<OrderRefund order={order()} refreshOrder={async () => {}} />, (url, init) => {
    if (!url.pathname.endsWith("/refund")) return;
    if (init.method === "POST") { posted.push(JSON.parse(String(init.body))); return jsonReply({ refund: { ...refund(), state: "review", eligible: false } }); }
    return jsonReply({ refund: { ...refund(), eligible: false, reason: "assessment_started" } });
  });
  await screen.findByLabelText("Details");
  expect(screen.getByRole("radio", { name: "Changed my mind" })).toBeDisabled();
  await userEvent.click(screen.getByRole("radio", { name: "Platform failure" }));
  await userEvent.type(screen.getByLabelText("Details"), "TEST interruption");
  await userEvent.click(screen.getByRole("button", { name: "Request full refund" }));
  expect(await screen.findByText("Awaiting review")).toBeVisible();
  expect(posted).toEqual([{ reason: "platform_failure", details: "TEST interruption" }]);
});

it("permits an explicit capture-time review without claiming automatic eligibility", async () => {
  const posted: unknown[] = [];
  mount(<OrderRefund order={order()} refreshOrder={async () => {}} />, (url, init) => {
    if (!url.pathname.endsWith("/refund")) return;
    if (init.method === "POST") { posted.push(JSON.parse(String(init.body))); return jsonReply({ refund: { ...refund(), state: "review", eligible: false, reason: "change_of_mind" } }); }
    return jsonReply({ refund: { ...refund(), eligible: false, reason: "capture_time_unavailable" } });
  });
  expect(await screen.findByRole("radio", { name: "Changed my mind" })).toBeEnabled();
  expect(screen.getByText(/payment capture time needs verification/)).toBeVisible();
  await userEvent.type(screen.getByLabelText("Details"), "TEST request payment time review");
  await userEvent.click(screen.getByRole("button", { name: "Request refund review" }));
  expect(await screen.findByText("Awaiting review")).toBeVisible();
  expect(screen.queryByText("Refund confirmed")).not.toBeInTheDocument();
  expect(posted).toEqual([{ reason: "change_of_mind", details: "TEST request payment time review" }]);
});

it.each(["not_paid", "assessment_started", "refund_window_closed", "unknown_reason"])("does not open change-of-mind review for denial %s", async reason => {
  mount(<OrderRefund order={order()} refreshOrder={async () => {}} />, url => {
    if (url.pathname.endsWith("/refund")) return jsonReply({ refund: { ...refund(), eligible: false, reason } });
  });
  expect(await screen.findByRole("radio", { name: "Changed my mind" })).toBeDisabled();
  expect(screen.getByRole("radio", { name: "Duplicate payment" })).toBeEnabled();
  expect(screen.queryByRole("button", { name: "Request refund review" })).not.toBeInTheDocument();
});

it("does not send a refund if its recovery key cannot be saved", async () => {
  const posted = vi.fn();
  mount(<OrderRefund order={order()} refreshOrder={async () => {}} />, (url, init) => {
    if (init.method === "POST") posted();
    if (url.pathname.endsWith("/refund")) return jsonReply({ refund: refund() });
  });
  await userEvent.type(await screen.findByLabelText("Details"), "TEST unused purchase");
  const storage = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => { throw new Error("Storage blocked"); });
  await userEvent.click(screen.getByRole("button", { name: "Request full refund" }));
  expect(await screen.findByRole("alert")).toHaveTextContent("recovery reference");
  expect(posted).not.toHaveBeenCalled(); storage.mockRestore();
});

it("retains a delivery key after transport failure and accepts only the server sent state", async () => {
  const posted: string[] = [];
  mount(<OrderInvoices order={order()} />, (url, init) => {
    if (url.pathname.endsWith("/invoices")) return jsonReply({ invoices: [invoice()] });
    if (url.pathname.endsWith("/delivery")) {
      posted.push(new Headers(init.headers).get("Idempotency-Key")!);
      if (posted.length === 1) return Promise.reject(new Error("Lost delivery response"));
      return jsonReply({ invoice: { ...invoice(), delivery_state: "sent" } });
    }
  });
  await userEvent.click(await screen.findByRole("button", { name: "Request delivery" }));
  await userEvent.click(await screen.findByRole("button", { name: "Retry delivery" }));
  expect(await screen.findByText("Sent")).toBeVisible();
  expect(screen.queryByRole("button", { name: /delivery/i })).not.toBeInTheDocument();
  expect(posted).toHaveLength(2); expect(posted[1]).toBe(posted[0]);
});

it("preserves an original invoice and separate credit note for a refunded order", async () => {
  mount(<OrderInvoices order={{ ...order(), status: "revoked", payment_state: "refunded" }} />, url => {
    if (url.pathname.endsWith("/invoices")) return jsonReply({ invoices: [invoice(), { ...invoice(), id: assessmentIds.second, number: "TEST-CREDIT-1", kind: "credit_note", download_path: `/v1/assessment-invoices/${assessmentIds.second}/download`, related_document_id: commercialIds.invoice }] });
  });
  expect(await screen.findByRole("button", { name: "Download invoice" })).toBeEnabled();
  expect(screen.getByRole("button", { name: "Download credit note" })).toBeEnabled();
  expect(screen.getAllByRole("article")).toHaveLength(2);
});

it("keeps email delivery separate from a failed invoice download", async () => {
  const sent = vi.fn();
  mount(<OrderInvoices order={order()} />, (url, init) => {
    if (init.method === "POST") sent();
    if (url.pathname.endsWith("/invoices")) return jsonReply({ invoices: [invoice()] });
    if (url.pathname.endsWith("/download")) return jsonReply({ code: "dependency_unavailable", message: "Unavailable" }, 503);
  });
  await userEvent.click(await screen.findByRole("button", { name: "Download invoice" }));
  await screen.findByRole("alert");
  expect(screen.getByRole("button", { name: "Request delivery" })).toBeEnabled();
  expect(screen.queryByRole("button", { name: "Retry delivery" })).not.toBeInTheDocument();
  expect(sent).not.toHaveBeenCalled();
});

it("suppresses a late download after the account session changes", async () => {
  let finish: ((response: Response) => void) | undefined;
  const resource = commercialChoiceFixture().commercial!.resources[0];
  const controller = mount(<OrderResources order={order()} />, (url) => {
    if (url.pathname.endsWith("/resources")) return jsonReply({ resources: [{ resource, state: "active" }] });
    if (url.pathname.endsWith("/download-grants")) return new Promise(resolve => { finish = resolve; });
  });
  await userEvent.click(await screen.findByRole("button", { name: "Download TEST Legal bundle" }));
  await act(async () => { controller.forget(); });
  await act(async () => { finish?.(jsonReply({ download: { id: commercialIds.grant, download_path: `/v1/assessment-resource-downloads/${commercialIds.grant}`, expires_at: "2027-01-01T12:00:00Z" } })); });
  expect(downloads).not.toHaveBeenCalled();
});
