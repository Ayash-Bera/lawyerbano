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
      checkout: false,
      callbacks: true,
      refunds: false,
      finance_reports: false,
      documents: false,
      payment_exports: false,
      scheduling: false,
      schedule_changes: false,
      live_classes: false,
    });
  });
});
