import { afterEach, expect, it, vi } from "vitest";
import { createApiClient } from "./api";
import { assessmentChoiceSchema } from "./assessments-contract";
import { assessmentChoiceFixture, assessmentIds } from "../../tests/assessment-fixture";
import { commercialChoiceFixture, commercialIds } from "../../tests/assessment-commercial-fixture";

afterEach(() => vi.unstubAllGlobals());
const reply = (data: unknown) => new Response(JSON.stringify({ request_id: "commercial-unit", data }), { headers: { "Content-Type": "application/json" } });
const grant = { id: commercialIds.grant, download_path: `/v1/assessment-resource-downloads/${commercialIds.grant}`, expires_at: "2027-01-01T12:00:00Z" };

it("retains old itemized purchases and validates explicit 299/399 resource allocations", () => {
  for (const choice of [assessmentChoiceFixture(), commercialChoiceFixture("certificate"), commercialChoiceFixture()]) expect(assessmentChoiceSchema.parse(choice)).toEqual(choice);
  const choice = commercialChoiceFixture();
  for (const changed of [
    { ...choice, total_paise: 29900 },
    { ...choice, kind: "bundle" },
    { ...choice, commercial: undefined },
    { ...choice, commercial: { ...choice.commercial, resources: choice.commercial!.resources.slice(0, 2) } },
    { ...choice, commercial: { ...choice.commercial, resources: choice.commercial!.resources.map(resource => ({ ...resource, kind: "legal_bundle" })) } },
    { ...choice, commercial: { ...choice.commercial, resources: choice.commercial!.resources.map(resource => ({ ...resource, nonproduction: false })) } },
  ]) expect(assessmentChoiceSchema.safeParse(changed).success).toBe(false);
});

it("requests a grant with the original mutation key and rejects off-route download paths", async () => {
  const fetch = vi.fn().mockImplementation(() => Promise.resolve(reply({ download: grant })));
  vi.stubGlobal("fetch", fetch);
  const client = createApiClient("http://localhost:8080");
  for (let retry = 0; retry < 2; retry++) await client.assessments.resourceGrant(assessmentIds.order, commercialIds.resources[0], "unit-csrf", assessmentIds.second);
  for (const [url, init] of fetch.mock.calls) {
    expect(url.pathname).toBe(`/v1/assessment-orders/${assessmentIds.order}/resources/${commercialIds.resources[0]}/download-grants`);
    expect(init.credentials).toBe("include");
    expect(new Headers(init.headers).get("Idempotency-Key")).toBe(assessmentIds.second);
    expect(new Headers(init.headers).get("X-CSRF-Token")).toBe("unit-csrf");
    expect(JSON.parse(init.body)).toEqual({});
  }
  for (const download_path of ["https://example.invalid/file", "/v1/assessment-resource-downloads/../me", `${grant.download_path}?token=test`, `/v1/assessment-resource-downloads/${assessmentIds.order}`]) {
    fetch.mockResolvedValue(reply({ download: { ...grant, download_path } }));
    await expect(client.assessments.resourceGrant(assessmentIds.order, commercialIds.resources[0], "unit-csrf", assessmentIds.second)).rejects.toMatchObject({ code: "invalid_response" });
  }
});

it("checks exact resource type, length and digest without following redirects", async () => {
  const resource = commercialChoiceFixture().commercial!.resources[0];
  const fetch = vi.fn().mockImplementation(() => Promise.resolve(new Response("test", { headers: { "Content-Type": "text/plain; charset=utf-8" } })));
  vi.stubGlobal("fetch", fetch);
  const client = createApiClient("http://localhost:8080");
  expect(await (await client.assessments.resourceDownload(grant, resource)).text()).toBe("test");
  expect(fetch.mock.calls[0][1]).toMatchObject({ credentials: "include", redirect: "error", cache: "no-store" });
  for (const [body, type] of [["oops", "text/plain"], ["test!", "text/plain"], ["tes", "text/plain"], ["test", "text/html"]]) {
    fetch.mockImplementation(() => Promise.resolve(new Response(body, { headers: { "Content-Type": type } })));
    await expect(client.assessments.resourceDownload(grant, resource)).rejects.toMatchObject({ code: "invalid_response" });
  }
});

it("preserves access and expired-grant errors without producing a file", async () => {
  const fetch = vi.fn().mockImplementation(() => Promise.resolve(new Response(JSON.stringify({ request_id: "unit", error: { code: "not_found", message: "Unavailable" } }), { status: 404 })));
  vi.stubGlobal("fetch", fetch);
  await expect(createApiClient("http://localhost:8080").assessments.resourceDownload(grant, commercialChoiceFixture().commercial!.resources[0])).rejects.toMatchObject({ code: "not_found", status: 404 });
});

it("rejects refunds and invoices belonging to a different requested record", async () => {
  const fetch = vi.fn().mockResolvedValue(reply({ refund: { order_id: assessmentIds.second, state: "none", eligible: true, reason: "eligible" } }));
  vi.stubGlobal("fetch", fetch);
  const client = createApiClient("http://localhost:8080");
  await expect(client.assessments.refund(assessmentIds.order)).rejects.toMatchObject({ code: "invalid_response" });
  fetch.mockResolvedValue(reply({ invoice: { id: assessmentIds.second, kind: "invoice", number: "TEST-1", status: "ready", delivery_state: "sent" } }));
  await expect(client.assessments.deliverInvoice(commercialIds.invoice, "unit-csrf", assessmentIds.second)).rejects.toMatchObject({ code: "invalid_response" });
});

it("downloads only a bounded PDF invoice using the authenticated local route", async () => {
  const fetch = vi.fn().mockImplementation(() => Promise.resolve(new Response("%PDF-1.7\nTEST fixture", { headers: { "Content-Type": "application/pdf" } })));
  vi.stubGlobal("fetch", fetch);
  const client = createApiClient("http://localhost:8080");
  expect((await client.assessments.invoiceDownload(commercialIds.invoice)).type).toBe("application/pdf");
  expect(fetch.mock.calls[0][0].pathname).toBe(`/v1/assessment-invoices/${commercialIds.invoice}/download`);
  expect(fetch.mock.calls[0][1]).toMatchObject({ credentials: "include", cache: "no-store", redirect: "error" });
  for (const [body, type] of [["<html>Sign in</html>", "text/html"], ["Error", "application/pdf"], ["%PDF-" + "x".repeat(10 * 1024 * 1024), "application/pdf"]]) {
    fetch.mockImplementation(() => Promise.resolve(new Response(body, { headers: { "Content-Type": type } })));
    await expect(client.assessments.invoiceDownload(commercialIds.invoice)).rejects.toMatchObject({ code: "invalid_response" });
  }
});

it("never treats an unsupported202 commercial response as confirmation", async () => {
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify({ request_id: "unit", data: { refund: { order_id: assessmentIds.order, state: "processed", eligible: false, reason: "refunded" } } }), { status: 202 })));
  await expect(createApiClient("http://localhost:8080").assessments.requestRefund(assessmentIds.order, { reason: "change_of_mind", details: "TEST unused" }, "unit-csrf", assessmentIds.second)).rejects.toMatchObject({ code: "invalid_response" });
});
