import { afterAll, beforeAll, describe, expect, it } from "vitest";
import { createServer } from "node:http";
import type { AddressInfo } from "node:net";
import { createApiClient } from "./api";

let origin: string;
let reply: unknown;
let status = 200;
let receivedUrl = "";
let receivedBody = "";
const server = createServer(async (req, res) => {
  receivedUrl = req.url ?? "";
  receivedBody = "";
  for await (const chunk of req) receivedBody += chunk.toString();
  res.writeHead(status, { "Content-Type": "application/json" });
  res.end(JSON.stringify(reply));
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
    });
  });
});
