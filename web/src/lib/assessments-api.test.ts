import { afterEach, expect, it, vi } from "vitest";
import { createApiClient } from "./api";
import { assessmentAttemptFixture, assessmentIds, assessmentOrderFixture } from "../../tests/assessment-fixture";

afterEach(() => vi.unstubAllGlobals());
const envelope = (data: unknown, status = 200, type = "application/json") => new Response(JSON.stringify({ request_id: "assessment-unit", data }), { status, headers: { "Content-Type": type } });
it("saves complete answers with the exact revision and guest browser credentials", async () => {
  const attempt = assessmentAttemptFixture();
  const fetch = vi.fn().mockResolvedValue(envelope({ attempt: { ...attempt, revision: 2, answers: [{ question_id: "q1", option_id: "a" }] } }));
  vi.stubGlobal("fetch", fetch);
  await createApiClient("http://localhost:8080").assessments.save(attempt.id, 1, [{ question_id: "q1", option_id: "a" }]);
  const [url, init] = fetch.mock.calls[0];
  expect(url.pathname).toBe(`/v1/assessment-attempts/${attempt.id}/answers`);
  expect(init.credentials).toBe("include");
  expect(JSON.parse(init.body)).toEqual({ revision: 1, answers: [{ question_id: "q1", option_id: "a" }] });
  expect(fetch).toHaveBeenCalledTimes(1);
});
it("accepts only a pending order handoff in202 and keeps the same request key", async () => {
  const order = assessmentOrderFixture();
  const fetch = vi.fn().mockResolvedValue(envelope({ order }, 202));
  vi.stubGlobal("fetch", fetch);
  const client = createApiClient("http://localhost:8080");
  const input = { choice_id: order.choice.id, attempt_id: assessmentIds.attempt, accept_terms: true as const };
  await expect(client.assessments.createOrder(input, "test-csrf", order.id)).resolves.toMatchObject({ order: { status: "pending" } });
  expect(new Headers(fetch.mock.calls[0][1].headers).get("Idempotency-Key")).toBe(order.id);
  expect(new Headers(fetch.mock.calls[0][1].headers).get("X-CSRF-Token")).toBe("test-csrf");
  fetch.mockResolvedValue(envelope({ order: { ...order, status: "paid" } }, 202));
  await expect(client.assessments.createOrder(input, "test-csrf", order.id)).rejects.toMatchObject({ code: "operation_pending" });
  fetch.mockResolvedValue(envelope({ attempt: assessmentAttemptFixture() }, 202));
  await expect(client.assessments.attempt(assessmentIds.attempt)).rejects.toMatchObject({ code: "invalid_response" });
});
it("keeps202 payment checks unresolved even when their order snapshot reports paid", async () => {
  const order = assessmentOrderFixture();
  const fetch = vi.fn().mockResolvedValue(envelope({ order }, 202));
  vi.stubGlobal("fetch", fetch);
  const client = createApiClient("http://localhost:8080");
  const proof = { razorpay_order_id: "order_unit", razorpay_payment_id: "pay_unit", razorpay_signature: "a".repeat(64) };
  for (const status of ["pending", "paid", "held", "revoked"]) {
    fetch.mockImplementation(() => Promise.resolve(envelope({ order: { ...order, status } }, 202)));
    await expect(client.assessments.reconcile(order.id, "test-csrf")).rejects.toMatchObject({ code: "operation_pending", status: 202 });
    await expect(client.assessments.verify(order.id, "test-csrf", proof)).rejects.toMatchObject({ code: "operation_pending", status: 202 });
  }
  fetch.mockResolvedValue(envelope({ order: { ...order, id: assessmentIds.second } }, 202));
  await expect(client.assessments.reconcile(order.id, "test-csrf")).rejects.toMatchObject({ code: "invalid_response" });
});
it("rejects a response for a different attempt or order", async () => {
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(envelope({ attempt: assessmentAttemptFixture() })));
  await expect(createApiClient("http://localhost:8080").assessments.attempt(assessmentIds.second)).rejects.toMatchObject({ code: "invalid_response" });
});
it("downloads a bounded HTML attachment without following redirects or inserting markup", async () => {
  const fetch = vi.fn().mockResolvedValue(new Response("<!doctype html><p>Printable certificate</p>", { headers: { "Content-Type": "text/html; charset=utf-8" } }));
  vi.stubGlobal("fetch", fetch);
  const client = createApiClient("http://localhost:8080");
  expect((await client.assessments.download(assessmentIds.order)).type).toBe("text/html");
  expect(fetch.mock.calls[0][1]).toMatchObject({ redirect: "error", credentials: "include", cache: "no-store" });
  fetch.mockResolvedValue(new Response("x", { headers: { "Content-Type": "text/plain" } }));
  await expect(client.assessments.download(assessmentIds.order)).rejects.toMatchObject({ code: "invalid_response" });
  fetch.mockResolvedValue(new Response("x".repeat(1024 * 1024 + 1), { headers: { "Content-Type": "text/html" } }));
  await expect(client.assessments.download(assessmentIds.order)).rejects.toMatchObject({ code: "invalid_response" });
});
it("does not accept learner names in public verification", async () => {
  const certificate = { id: assessmentIds.order, offer_id: assessmentIds.offer, title: "Unit certificate", issued_at: "2026-12-01T12:00:00Z", status: "valid", verification_path: "/untrusted-path", name: "Private learner" };
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(envelope({ certificate })));
  await expect(createApiClient("http://localhost:8080").assessments.verification(certificate.id)).rejects.toMatchObject({ code: "invalid_response" });
});
