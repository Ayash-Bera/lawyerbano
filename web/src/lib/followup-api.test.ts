import { expect, it } from "vitest";
import { z } from "zod";
import { createFollowupClient } from "./followup-api";
import type { FollowupQuery } from "./followup-contract";
const id = "11111111-1111-4111-8111-111111111111";
it("uses injected central transport and binds export keys and download filenames", async () => {
  const calls: { path: string; init?: RequestInit }[] = [];
  const client = createFollowupClient({
    request: async <T>(
      path: string,
      schema: z.ZodType<T>,
      init?: RequestInit,
    ) => {
      calls.push({ path, init });
      return schema.parse(
        path.endsWith("download")
          ? {
              filename: `contacts-${id}.csv`,
              content_type: "text/csv;charset=utf-8",
              content: "source_id,name,phone,email,contact_purpose\n",
            }
          : {
              id,
              query: { scope: { kind: "platform" }, limit: 25 },
              as_of: "2026-11-21T00:00:00Z",
              expires_at: "2026-11-22T00:00:00Z",
              row_count: 0,
              source_ids: [],
              sha256: "a".repeat(64),
              revision: 1,
            },
      );
    },
    mutation: (method, csrf, body, key) => ({
      method,
      headers: { "X-CSRF-Token": csrf, "Idempotency-Key": key! },
      body: JSON.stringify(body),
    }),
  });
  await client.createExport(
    { scope: { kind: "platform" }, limit: 25 },
    "csrf",
    id,
  );
  expect(calls[0].path).toBe("/v1/staff/followup/contact-exports");
  expect(new Headers(calls[0].init?.headers).get("Idempotency-Key")).toBe(id);
  expect(JSON.parse(String(calls[0].init?.body))).toEqual({
    query: { scope: { kind: "platform" }, limit: 25 },
    expected_revision: 0,
  });
  expect((await client.download(id)).filename).toBe(`contacts-${id}.csv`);
  await expect(client.download("../secrets")).rejects.toThrow();
  expect(calls).toHaveLength(2);
});
it("refuses an unbound download filename from transport", async () => {
  const client = createFollowupClient({
    request: async <T>(_path: string, schema: z.ZodType<T>) =>
      schema.parse({
        filename: "../../contacts.csv",
        content_type: "text/csv;charset=utf-8",
        content: "data",
      }),
    mutation: () => ({}),
  });
  await expect(client.download(id)).rejects.toThrow();
});

it.each(["id", "scope", "q", "source", "state", "type", "severity", "unread", "limit", "after"])(
  "refuses a created export whose %s differs from the original command",
  async (field) => {
    const original: FollowupQuery = {
      scope: { kind: "platform" }, q: "Original search", source: "callback",
      state: "pending", unread: false, limit: 25,
    };
    const changed: FollowupQuery = { ...original };
    if (field === "scope") changed.scope = { kind: "batch", id };
    if (field === "q") changed.q = "Another search";
    if (field === "source") changed.source = "account";
    if (field === "state") changed.state = "unknown";
    if (field === "type") changed.type = "processing_failure";
    if (field === "severity") changed.severity = "error";
    if (field === "unread") changed.unread = true;
    if (field === "limit") changed.limit = 26;
    if (field === "after") changed.after = `account:${id}`;
    const client = createFollowupClient({
      request: async <T>(_path: string, schema: z.ZodType<T>) => schema.parse({
        id: field === "id" ? "22222222-2222-4222-8222-222222222222" : id,
        query: changed,
        as_of: "2026-11-21T00:00:00Z",
        expires_at: "2026-11-22T00:00:00Z",
        row_count: 0, source_ids: [], sha256: "a".repeat(64), revision: 1,
      }),
      mutation: () => ({}),
    });
    await expect(client.createExport(original, "csrf", id)).rejects.toMatchObject({
      code: "invalid_response",
    });
  },
);

it("accepts the original export query when the server omits empty optional values", async () => {
  const client = createFollowupClient({
    request: async <T>(_path: string, schema: z.ZodType<T>) => schema.parse({
      id,
      query: { limit: 25, scope: { kind: "platform" } },
      as_of: "2026-11-21T00:00:00Z",
      expires_at: "2026-11-22T00:00:00Z",
      row_count: 0, source_ids: [], sha256: "a".repeat(64), revision: 1,
    }),
    mutation: () => ({}),
  });
  expect((await client.createExport({
    scope: { kind: "platform" }, q: "", unread: false, limit: 25,
  }, "csrf", id)).id).toBe(id);
});
