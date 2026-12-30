import { afterEach, expect, it, vi } from "vitest";
import { createApiClient } from "./api";
import { assessmentAttemptFixture, assessmentIds, assessmentOfferFixture, assessmentOrderFixture, assessmentQuizCertificateFixture } from "../../tests/assessment-fixture";

afterEach(() => vi.unstubAllGlobals());
const envelope = (data: unknown, status = 200, type = "application/json") => new Response(JSON.stringify({ request_id: "assessment-unit", data }), { status, headers: { "Content-Type": type } });
it("reads an exact purchased offer through the private account route", async () => {
  const offer = assessmentOfferFixture();
  const fetch = vi.fn().mockResolvedValue(envelope({ offer }));
  vi.stubGlobal("fetch", fetch);
  const client = createApiClient("http://localhost:8080");
  await expect(client.assessments.purchasedOffer(offer.id)).resolves.toMatchObject({ offer: { id: offer.id } });
  expect(fetch.mock.calls[0][0].pathname).toBe(`/v1/me/assessment-offers/${offer.id}`);
  expect(fetch.mock.calls[0][1]).toMatchObject({ credentials: "include", cache: "no-store" });
  fetch.mockResolvedValue(envelope({ offer: { ...offer, id: assessmentIds.second } }));
  await expect(client.assessments.purchasedOffer(offer.id)).rejects.toMatchObject({ code: "invalid_response" });
});
it("saves complete answers with the exact revision, account credentials and CSRF token", async () => {
  const attempt = assessmentAttemptFixture();
  const fetch = vi.fn().mockResolvedValue(envelope({ attempt: { ...attempt, revision: 2, answers: [{ question_id: "q1", option_id: "a" }] } }));
  vi.stubGlobal("fetch", fetch);
  await createApiClient("http://localhost:8080").assessments.save(attempt.id, 1, [{ question_id: "q1", option_id: "a" }], "test-csrf");
  const [url, init] = fetch.mock.calls[0];
  expect(url.pathname).toBe(`/v1/assessment-attempts/${attempt.id}/answers`);
  expect(init.credentials).toBe("include");
  expect(new Headers(init.headers).get("X-CSRF-Token")).toBe("test-csrf");
  expect(JSON.parse(init.body)).toEqual({ revision: 1, answers: [{ question_id: "q1", option_id: "a" }] });
  expect(fetch).toHaveBeenCalledTimes(1);
});
it("accepts only a pending order handoff in202 and keeps the same request key", async () => {
  const order = assessmentOrderFixture();
  const fetch = vi.fn().mockResolvedValue(envelope({ order }, 202));
  vi.stubGlobal("fetch", fetch);
  const client = createApiClient("http://localhost:8080");
  const input = { choice_id: order.choice.id, accept_terms: true as const };
  await expect(client.assessments.createOrder(input, "test-csrf", order.id)).resolves.toMatchObject({ order: { status: "pending" } });
  expect(new Headers(fetch.mock.calls[0][1].headers).get("Idempotency-Key")).toBe(order.id);
  expect(new Headers(fetch.mock.calls[0][1].headers).get("X-CSRF-Token")).toBe("test-csrf");
  expect(JSON.parse(fetch.mock.calls[0][1].body)).toEqual({ choice_id: order.choice.id, accept_terms: true });
  fetch.mockResolvedValue(envelope({ order: { ...order, status: "paid", payment_state: "paid" } }, 202));
  await expect(client.assessments.createOrder(input, "test-csrf", order.id)).rejects.toMatchObject({ code: "operation_pending" });
  fetch.mockResolvedValue(envelope({ attempt: assessmentAttemptFixture() }, 202));
  await expect(client.assessments.attempt(assessmentIds.attempt)).rejects.toMatchObject({ code: "invalid_response" });
});
it.each([false, true])("replays an existing checkout without changing its saved payload (legacy=%s)", async legacy => {
  const order = assessmentOrderFixture();
  const fetch = vi.fn().mockResolvedValue(envelope({ order }, 202));
  vi.stubGlobal("fetch", fetch);
  const client = createApiClient("http://localhost:8080");
  const input = { choice_id: order.choice.id, accept_terms: true as const, ...(legacy ? { attempt_id: assessmentIds.attempt } : {}) };
  const key = legacy ? order.id : assessmentIds.second;
  await expect(client.assessments.recoverOrder(order.id, input, "test-csrf", key)).resolves.toMatchObject({ order: { id: order.id } });
  expect(fetch.mock.calls[0][0].pathname).toBe("/v1/assessment-orders");
  expect(JSON.parse(fetch.mock.calls[0][1].body)).toEqual(input);
  expect(new Headers(fetch.mock.calls[0][1].headers).get("Idempotency-Key")).toBe(key);
  expect(new Headers(fetch.mock.calls[0][1].headers).get("X-CSRF-Token")).toBe("test-csrf");
  expect(fetch.mock.calls[0][1].credentials).toBe("include");
  fetch.mockResolvedValue(envelope({ order: { ...order, id: assessmentIds.second } }));
  await expect(client.assessments.recoverOrder(order.id, input, "test-csrf", key)).rejects.toMatchObject({ code: "invalid_response" });
  fetch.mockResolvedValue(envelope({ order: { ...order, choice: { ...order.choice, id: assessmentIds.second } } }));
  await expect(client.assessments.recoverOrder(order.id, input, "test-csrf", key)).rejects.toMatchObject({ code: "invalid_response" });
});
it("rejects legacy bodies for new purchases and malformed or reassigned legacy recovery before sending", () => {
  const fetch = vi.fn();
  vi.stubGlobal("fetch", fetch);
  const client = createApiClient("http://localhost:8080");
  const order = assessmentOrderFixture();
  const input = { choice_id: order.choice.id, attempt_id: assessmentIds.attempt, accept_terms: true as const };
  expect(() => client.assessments.createOrder(input, "test-csrf", order.id)).toThrow();
  expect(() => client.assessments.recoverOrder(order.id, input, "test-csrf", assessmentIds.second)).toThrow();
  expect(() => client.assessments.recoverOrder("invalid", input, "test-csrf", order.id)).toThrow();
  for (const changed of [{ ...input, attempt_id: "invalid" }, { ...input, total_paise: 1 }]) {
    expect(() => client.assessments.recoverOrder(order.id, changed, "test-csrf", order.id)).toThrow();
  }
  expect(fetch).not.toHaveBeenCalled();
});
it("keeps202 payment checks unresolved even when their order snapshot reports paid", async () => {
  const order = assessmentOrderFixture();
  const fetch = vi.fn().mockResolvedValue(envelope({ order }, 202));
  vi.stubGlobal("fetch", fetch);
  const client = createApiClient("http://localhost:8080");
  const proof = { razorpay_order_id: "order_unit", razorpay_payment_id: "pay_unit", razorpay_signature: "a".repeat(64) };
  for (const status of ["pending", "paid", "held", "revoked"]) {
    fetch.mockImplementation(() => Promise.resolve(envelope({ order: { ...order, status, payment_state: status } }, 202)));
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

it("accepts public quiz metadata while rejecting private score disclosure", async () => {
  const certificate = { ...assessmentQuizCertificateFixture(), name: undefined, result: undefined };
  const fetch = vi.fn().mockResolvedValue(envelope({ certificate }));
  vi.stubGlobal("fetch", fetch);
  const client = createApiClient("http://localhost:8080");
  await expect(client.assessments.verification(certificate.id)).resolves.toEqual({ certificate });
  fetch.mockResolvedValue(envelope({ certificate: { ...certificate, result: assessmentQuizCertificateFixture().result } }));
  await expect(client.assessments.verification(certificate.id)).rejects.toMatchObject({ code: "invalid_response" });
});

it("requires the frozen result in private quiz certificate records", async () => {
  const certificate = assessmentQuizCertificateFixture();
  const fetch = vi.fn().mockResolvedValue(envelope({ certificates: [certificate] }));
  vi.stubGlobal("fetch", fetch);
  const client = createApiClient("http://localhost:8080");
  await expect(client.assessments.certificates()).resolves.toEqual({ certificates: [certificate] });
  fetch.mockResolvedValue(envelope({ certificates: [{ ...certificate, result: undefined }] }));
  await expect(client.assessments.certificates()).rejects.toMatchObject({ code: "invalid_response" });
});

it("accepts an existing matching order returned for a new request key", async () => {
  const order = assessmentOrderFixture();
  const fetch = vi.fn().mockResolvedValue(envelope({ order }));
  vi.stubGlobal("fetch", fetch);
  const client = createApiClient("http://localhost:8080");
  const input = { choice_id: order.choice.id, accept_terms: true as const };
  await expect(client.assessments.createOrder(input, "test-csrf", assessmentIds.second)).resolves.toMatchObject({ order: { id: order.id } });
  expect(new Headers(fetch.mock.calls[0][1].headers).get("Idempotency-Key")).toBe(assessmentIds.second);
  fetch.mockResolvedValue(envelope({ order: { ...order, choice: { ...order.choice, id: assessmentIds.second } } }));
  await expect(client.assessments.createOrder(input, "test-csrf", assessmentIds.second)).rejects.toMatchObject({ code: "invalid_response" });
});

it("replays an explicit customer phone with the same body and key", async () => {
  const order = assessmentOrderFixture();
  const fetch = vi.fn().mockImplementation(() => Promise.resolve(envelope({ order })));
  vi.stubGlobal("fetch", fetch);
  const client = createApiClient("http://localhost:8080");
  const input = { choice_id: order.choice.id, accept_terms: true as const, customer_phone: "9876543210" };
  await client.assessments.createOrder(input, "test-csrf", assessmentIds.second);
  await client.assessments.recoverOrder(order.id, input, "test-csrf", assessmentIds.second);
  for (const [, init] of fetch.mock.calls) {
    expect(JSON.parse(init.body)).toEqual(input);
    expect(new Headers(init.headers).get("Idempotency-Key")).toBe(assessmentIds.second);
  }
  expect(fetch).toHaveBeenCalledTimes(2);
});
