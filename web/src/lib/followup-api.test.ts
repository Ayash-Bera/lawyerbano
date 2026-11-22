import { expect, it } from "vitest";
import { z } from "zod";
import { createFollowupClient } from "./followup-api";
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
