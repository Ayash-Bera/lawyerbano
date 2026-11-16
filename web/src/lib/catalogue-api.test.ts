import { afterEach, expect, it, vi } from "vitest";
import { createApiClient } from "./api";
import { catalogueFixture } from "../../tests/catalogue-fixture";
import { jsonReply } from "../../tests/session-fixture";

afterEach(() => vi.unstubAllGlobals());
it("keeps instructor reads on their scoped endpoint with encoded filters", async () => {
  let path = "";
  vi.stubGlobal("fetch", async (url: URL) => {
    path = url.pathname + url.search;
    return jsonReply({ courses: [catalogueFixture()], next_cursor: null });
  });
  const result = await createApiClient(
    "http://localhost:8080",
  ).instructorCourses({
    q: "law & study",
    status: "unpublished",
    cursor: "a+b",
  });
  expect(path).toBe(
    "/v1/instructor/courses?limit=20&q=law+%26+study&cursor=a%2Bb&status=unpublished",
  );
  expect(result.courses[0].batches[0].sales_state).toBe("unavailable");
});
it("sends a reason, revision, CSRF and idempotency key without retrying blocked publication", async () => {
  const received: { url: string; init: RequestInit }[] = [];
  vi.stubGlobal("fetch", async (url: URL, init: RequestInit) => {
    received.push({ url: url.pathname, init });
    return jsonReply(
      {
        code: "publication_blocked",
        message: "Blocked",
        fields: { content_approval_ref: "Approval required" },
      },
      409,
    );
  });
  await expect(
    createApiClient("http://localhost:8080").publishCourse(
      "csrf",
      "course/local",
      {
        published: true,
        expected_revision: 3,
        reason: "Publish approved content",
      },
      "request-key",
    ),
  ).rejects.toMatchObject({
    code: "publication_blocked",
    fields: { content_approval_ref: "Approval required" },
  });
  expect(received).toHaveLength(1);
  expect(received[0].url).toBe("/v1/staff/courses/course%2Flocal/publication");
  expect(received[0].init).toMatchObject({
    method: "POST",
    cache: "no-store",
    credentials: "include",
  });
  expect(new Headers(received[0].init.headers).get("X-CSRF-Token")).toBe(
    "csrf",
  );
  expect(new Headers(received[0].init.headers).get("Idempotency-Key")).toBe(
    "request-key",
  );
  expect(JSON.parse(String(received[0].init.body))).toEqual({
    published: true,
    expected_revision: 3,
    reason: "Publish approved content",
  });
});
it("accepts pending catalogue receipts without inventing a created resource", async () => {
  vi.stubGlobal("fetch", async () =>
    jsonReply({ operation_id: "pending", status: "pending" }, 202),
  );
  await expect(
    createApiClient("http://localhost:8080").createPolicy(
      "csrf",
      "course",
      {
        terms: "Approved terms",
        approval_ref: "ref",
        expected_revision: 3,
        reason: "Add policy version",
      },
      "key",
    ),
  ).resolves.toEqual({ operation_id: "pending", status: "pending" });
});
it("requires a resource identity in a confirmed catalogue receipt", async () => {
  vi.stubGlobal("fetch", async () =>
    jsonReply({
      operation_id: "confirmed",
      status: "confirmed",
      account_id: "wrong-kind",
      revision: 4,
    }),
  );
  await expect(
    createApiClient("http://localhost:8080").catalogueOperation("confirmed"),
  ).rejects.toMatchObject({ code: "invalid_response" });
});
it("does not reconcile a receipt belonging to another operation key", async () => {
  vi.stubGlobal("fetch", async () =>
    jsonReply({
      operation_id: "another-operation",
      status: "confirmed",
      resource_type: "price",
      resource_id: "price",
      revision: 5,
    }),
  );
  await expect(
    createApiClient("http://localhost:8080").catalogueOperation(
      "original-operation",
    ),
  ).rejects.toMatchObject({ code: "invalid_response" });
});
it("rejects malformed draft data instead of displaying a manufactured empty list", async () => {
  vi.stubGlobal("fetch", async () =>
    jsonReply({
      courses: [{ ...catalogueFixture(), revision: 0 }],
      next_cursor: null,
    }),
  );
  await expect(
    createApiClient("http://localhost:8080").staffCourses(),
  ).rejects.toMatchObject({ code: "invalid_response" });
});
