import { afterAll, beforeAll, describe, expect, it } from "vitest";
import { createServer } from "node:http";
import type { AddressInfo } from "node:net";
import { createApiClient } from "./api";
import { sessionFixture } from "../../tests/session-fixture";

let origin: string;
let reply: unknown;
let status = 200;
let receivedUrl = "";
let receivedBody = "";
let receivedHeaders: import("node:http").IncomingHttpHeaders = {};
let receivedMethod = "";
let calls = 0;
const server = createServer(async (req, res) => {
  calls++;
  receivedHeaders = req.headers;
  receivedMethod = req.method ?? "";
  receivedUrl = req.url ?? "";
  receivedBody = "";
  for await (const chunk of req) receivedBody += chunk.toString();
  res.writeHead(status, { "Content-Type": "application/json" });
  res.end(JSON.stringify(reply));
});

describe("protected API boundary", () => {
  it("rejects a claimed final profile in a pending HTTP response", async () => {
    status = 202;
    reply = { request_id: "pending-profile", data: sessionFixture() };
    await expect(
      createApiClient(origin).updateProfile(
        "memory-csrf",
        { name: "Local Test", phone: "9876543210", expected_revision: 3 },
        "00000000-0000-4000-8000-000000000001",
      ),
    ).rejects.toMatchObject({ code: "invalid_response" });
  });
  it("rejects a claimed confirmed security mutation in a pending HTTP response", async () => {
    status = 202;
    reply = {
      request_id: "pending-security",
      data: {
        operation_id: "op",
        status: "confirmed",
        account_id: "target",
        revision: 4,
      },
    };
    await expect(
      createApiClient(origin).changeRole(
        "memory-csrf",
        "target",
        { role: "admin", expected_revision: 3, reason: "Local test change" },
        "00000000-0000-4000-8000-000000000001",
      ),
    ).rejects.toMatchObject({ code: "invalid_response" });
  });
  it("sends a revision and memory CSRF on revocation without retrying a conflict", async () => {
    status = 409;
    reply = {
      request_id: "conflict",
      error: { code: "revision_conflict", message: "Changed" },
    };
    const before = calls;
    await expect(
      createApiClient(origin).revokePermission(
        "memory-csrf",
        "target/unsafe",
        "grant/unsafe",
        { expected_revision: 3, reason: "Remove a local grant" },
        "00000000-0000-4000-8000-000000000001",
      ),
    ).rejects.toMatchObject({ code: "revision_conflict", status: 409 });
    expect(calls - before).toBe(1);
    expect(receivedMethod).toBe("DELETE");
    expect(receivedUrl).toBe(
      "/v1/staff/accounts/target%2Funsafe/permissions/grant%2Funsafe",
    );
    expect(receivedHeaders["x-csrf-token"]).toBe("memory-csrf");
    expect(receivedHeaders["idempotency-key"]).toBe(
      "00000000-0000-4000-8000-000000000001",
    );
    expect(JSON.parse(receivedBody)).toEqual({
      expected_revision: 3,
      reason: "Remove a local grant",
    });
  });
});
beforeAll(async () => {
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
  origin = `http://127.0.0.1:${(server.address() as AddressInfo).port}`;
});
afterAll(() => new Promise<void>((resolve) => server.close(() => resolve())));

describe("composed discussion and announcement transport", () => {
  const batch = "11111111-1111-4111-8111-111111111111";
  const item = "22222222-2222-4222-8222-222222222222";
  const key = "33333333-3333-4333-8333-333333333333";
  it("sends an instructor reply through the central mutation boundary", async () => {
    status = 201;
    reply = { request_id: "reply", data: { question_id: item, reply_id: key, revision: 2 } };
    await createApiClient(origin).discussions.reply(batch, item, { body: "Answer", expected_revision: 1 }, "local-csrf", key);
    expect(receivedUrl).toBe(`/v1/batches/${batch}/questions/${item}/replies`);
    expect(receivedMethod).toBe("POST");
    expect(receivedHeaders["x-csrf-token"]).toBe("local-csrf");
    expect(receivedHeaders["idempotency-key"]).toBe(key);
    expect(JSON.parse(receivedBody)).toEqual({ body: "Answer", expected_revision: 1 });
  });
  it("retains the publication category, scope and key across a transport retry", async () => {
    const client = createApiClient(origin);
    status = 503;
    reply = { request_id: "held", error: { code: "resource_unavailable", message: "Held" } };
    await expect(client.announcements.publish(item, { kind: "batch", id: batch }, 2, "operational", "local-csrf", key)).rejects.toMatchObject({ status: 503 });
    const original = receivedBody;
    status = 200;
    reply = { request_id: "confirmed", data: { id: item, revision: 2, publication: null } };
    await client.announcements.publish(item, { kind: "batch", id: batch }, 2, "operational", "local-csrf", key);
    expect(receivedUrl).toBe(`/v1/staff/announcements/${item}/publish`);
    expect(receivedBody).toBe(original);
    expect(JSON.parse(receivedBody)).toEqual({ scope_kind: "batch", scope_id: batch, expected_revision: 2, category: "operational" });
    expect(receivedHeaders["x-csrf-token"]).toBe("local-csrf");
    expect(receivedHeaders["idempotency-key"]).toBe(key);
  });
  it("loads publication audiences from the private authority endpoint through the central client", async () => {
    status = 200;
    const choices = { items: [{ scope: { kind: "batch", id: batch }, label: "Authorized batch" }], next_cursor: null };
    reply = { request_id: "scopes", data: choices };
    await expect(createApiClient(origin).announcements.scopes("batch", { cursor: item })).resolves.toEqual(choices);
    expect(receivedUrl).toBe(`/v1/staff/announcement-scopes?limit=20&cursor=${item}&kind=batch`);
    expect(receivedMethod).toBe("GET");
  });
});

describe("public API boundary", () => {
  it("encodes search and cursor without turning terms into extra parameters", async () => {
    status = 200;
    reply = { request_id: "r1", data: { courses: [], next_cursor: "next" } };
    await expect(
      createApiClient(origin).courses({ q: "law & practice", cursor: "a+b" }),
    ).resolves.toEqual({ courses: [], next_cursor: "next" });
    expect(receivedUrl).toBe(
      "/v1/courses?limit=20&q=law+%26+practice&cursor=a%2Bb",
    );
  });
  it("preserves unavailable status instead of returning invented catalogue results", async () => {
    status = 503;
    reply = {
      request_id: "r2",
      error: { code: "unavailable", message: "Try again later" },
    };
    await expect(createApiClient(origin).courses()).rejects.toMatchObject({
      status: 503,
      code: "unavailable",
      requestId: "r2",
    });
  });
  it("rejects malformed successful responses", async () => {
    status = 200;
    reply = { request_id: "r3", data: { courses: "not a course list" } };
    await expect(createApiClient(origin).courses()).rejects.toMatchObject({
      code: "invalid_response",
    });
  });
  it("accepts callback success only after a received server receipt", async () => {
    status = 201;
    reply = {
      request_id: "r4",
      data: { id: "callback-1", status: "received" },
    };
    await expect(
      createApiClient(origin).requestCallback({
        name: "Test Learner",
        phone: "9876543210",
      }),
    ).resolves.toEqual({ id: "callback-1", status: "received" });
    expect(JSON.parse(receivedBody)).toEqual({
      name: "Test Learner",
      phone: "9876543210",
    });
  });
  it("preserves field errors and rate limits without retrying submission", async () => {
    status = 422;
    reply = {
      request_id: "r5",
      error: {
        code: "validation",
        message: "Check the form",
        fields: { phone: "Invalid phone" },
      },
    };
    await expect(
      createApiClient(origin).requestCallback({
        name: "Test Learner",
        phone: "bad",
      }),
    ).rejects.toMatchObject({
      status: 422,
      fields: { phone: "Invalid phone" },
    });
  });
  it("keeps unavailable authentication and checkout capability flags false", async () => {
    status = 200;
    reply = {
      request_id: "r6",
      data: { authentication: false, checkout: false, callbacks: true },
    };
    await expect(createApiClient(origin).capabilities()).resolves.toEqual({
      authentication: false,
      managed_security: false,
      checkout: false,
      callbacks: true,
      refunds: false,
      finance_reports: false,
      documents: false,
      payment_exports: false,
      scheduling: false,
      schedule_changes: false,
      live_classes: false,
      discussions: false,
      announcements: false,
      followup: false,
      notifications: false,
      coursework: false,
      assignments: false,
      instructor_roster: false,
      attendance: false,
      operations: false,
    });
  });
});

describe("composed notification transport", () => {
  const key = "33333333-3333-4333-8333-333333333333";
  it("loads only the current inbox through the central paged transport", async () => {
    status = 200;
    reply = { request_id: "inbox", data: { items: [], next_cursor: null } };
    await expect(createApiClient(origin).notifications.list({ cursor: key })).resolves.toEqual({ items: [], next_cursor: null });
    expect(receivedUrl).toBe(`/v1/notifications?limit=20&cursor=${key}`);
    expect(receivedMethod).toBe("GET");
  });
  it("keeps the original preference revision and key across an explicit retry", async () => {
    const client = createApiClient(origin);
    status = 503;
    reply = { request_id: "held", error: { code: "resource_unavailable", message: "Held" } };
    const before = calls;
    await expect(client.notifications.changePreferences(false, 7, "first-csrf", key)).rejects.toMatchObject({ status: 503, requestId: "held" });
    expect(calls - before).toBe(1);
    const original = receivedBody;
    status = 200;
    reply = { request_id: "saved", data: { revision: 8, promotions_in_app: false, push_available: false } };
    await expect(client.notifications.changePreferences(false, 7, "fresh-csrf", key)).resolves.toEqual({ revision: 8, promotions_in_app: false, push_available: false });
    expect(receivedUrl).toBe("/v1/notifications/preferences");
    expect(receivedMethod).toBe("PUT");
    expect(JSON.parse(receivedBody)).toEqual({ promotions_in_app: false, expected_revision: 7 });
    expect(receivedBody).toBe(original);
    expect(receivedHeaders["x-csrf-token"]).toBe("fresh-csrf");
    expect(receivedHeaders["idempotency-key"]).toBe(key);
  });
  it("does not accept final preferences in an HTTP202 response", async () => {
    status = 202;
    reply = { request_id: "pending", data: { revision: 8, promotions_in_app: false, push_available: false } };
    await expect(createApiClient(origin).notifications.changePreferences(false, 7, "csrf", key)).rejects.toMatchObject({ code: "invalid_response" });
  });
});

describe("composed followup transport", () => {
  const key = "33333333-3333-4333-8333-333333333333";
  it("loads current staff scopes through the central private transport", async () => {
    status = 200;
    const scopes = { read: [], export: [{ kind: "platform" }], events: false, export_max_rows: 500 };
    reply = { request_id: "scopes", data: scopes };
    await expect(createApiClient(origin).followup.scopes()).resolves.toEqual(scopes);
    expect(receivedUrl).toBe("/v1/staff/followup/scopes");
    expect(receivedMethod).toBe("GET");
  });
  it("sends the exact export query and key without retrying an unavailable response", async () => {
    status = 503;
    reply = { request_id: "held", error: { code: "resource_unavailable", message: "Held" } };
    const before = calls;
    await expect(createApiClient(origin).followup.createExport({ scope: { kind: "platform" }, q: "law & practice", limit: 100 }, "local-csrf", key))
      .rejects.toMatchObject({ status: 503, requestId: "held" });
    expect(calls - before).toBe(1);
    expect(receivedUrl).toBe("/v1/staff/followup/contact-exports");
    expect(receivedMethod).toBe("POST");
    expect(receivedHeaders["x-csrf-token"]).toBe("local-csrf");
    expect(receivedHeaders["idempotency-key"]).toBe(key);
    expect(JSON.parse(receivedBody)).toEqual({ query: { scope: { kind: "platform" }, q: "law & practice", limit: 100 }, expected_revision: 0 });
  });
});


describe("composed coursework entry transport", () => {
  const batch = "11111111-1111-4111-8111-111111111111";
  const course = "22222222-2222-4222-8222-222222222222";
  const cursor = "33333333-3333-4333-8333-333333333333";
  it("loads current batch metadata through the central private paged client", async () => {
    status = 200;
    const data = { batches: [{ id: batch, course_id: course, title: "Purchased batch", course_title: "Civil procedure", access_state: "active", can_upload: false }], next_cursor: null };
    reply = { request_id: "coursework-page", data };
    await expect(createApiClient(origin).coursework.batches(cursor)).resolves.toEqual(data);
    expect(receivedUrl).toBe("/v1/coursework/batches?limit=20&cursor=33333333-3333-4333-8333-333333333333");
    expect(receivedMethod).toBe("GET");
    expect(receivedHeaders.accept).toBe("application/json");
  });
  it.each([403, 503])("preserves current batch scope status %s without inventing an empty list", async (failureStatus) => {
    status = failureStatus;
    reply = { request_id: "coursework-error", error: { code: "resource_unavailable", message: "Unavailable" } };
    await expect(createApiClient(origin).coursework.batches()).rejects.toMatchObject({ status: failureStatus, requestId: "coursework-error" });
  });
});

describe("composed teaching transport", () => {
  it("preserves exact batch and class ancestry through the private central request", async () => {
    status = 200;
    const batch = "11111111-1111-4111-8111-111111111111";
    const classId = "22222222-2222-4222-8222-222222222222";
    const data = { items: [], next_cursor: null, batch_id: batch, class_id: classId };
    reply = { request_id: "teaching-roster", data };
    await expect(createApiClient(origin).teaching.classRoster(batch, classId)).resolves.toEqual(data);
    expect(receivedUrl).toBe("/v1/teaching/batches/11111111-1111-4111-8111-111111111111/classes/22222222-2222-4222-8222-222222222222/roster?limit=20");
    reply = { request_id: "foreign-roster", data: { ...data, batch_id: classId } };
    await expect(createApiClient(origin).teaching.classRoster(batch, classId)).rejects.toMatchObject({ code: "invalid_response" });
  });

  it.each([403, 404, 503])("preserves the current teaching %s response", async (failureStatus) => {
    status = failureStatus;
    reply = { request_id: "teaching-error", error: { code: "resource_unavailable", message: "Unavailable" } };
    await expect(createApiClient(origin).teaching.batches()).rejects.toMatchObject({ status: failureStatus, requestId: "teaching-error" });
  });
});
