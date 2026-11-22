import { expect, it, vi } from "vitest";
import {
  createDiscussionClient,
  type ProductTransport,
} from "./discussions-api";
import { createAnnouncementClient } from "./announcements-api";
const id = "11111111-1111-4111-8111-111111111111",
  key = "22222222-2222-4222-8222-222222222222";
it("binds discussion mutations to the central transport and current revision", async () => {
  const calls = vi.fn();
  const request: ProductTransport["request"] = async (path, schema, init) => {
    calls(path, schema, init);
    return schema.parse({ question_id: id, reply_id: null, revision: 2 });
  };
  const mutation = vi.fn(
    (method: string, csrf: string, body?: unknown, k?: string) => ({
      method,
      headers: { "X-CSRF-Token": csrf, "Idempotency-Key": k ?? "" },
      body: JSON.stringify(body),
    }),
  );
  const client = createDiscussionClient({ request, mutation });
  await client.reply(
    id,
    id,
    { body: "<script>plain text</script>", expected_revision: 1 },
    "csrf",
    key,
  );
  expect(calls).toHaveBeenCalledTimes(1);
  expect(calls.mock.calls[0][0]).toBe(
    `/v1/batches/${id}/questions/${id}/replies`,
  );
  expect(mutation).toHaveBeenCalledWith(
    "POST",
    "csrf",
    { body: "<script>plain text</script>", expected_revision: 1 },
    key,
  );
  await expect(
    client.reply(id, id, { body: "", expected_revision: 1 }, "csrf", key),
  ).rejects.toThrow();
  expect(calls).toHaveBeenCalledTimes(1);
});
it("rejects missing and unknown publication categories before transport", async () => {
  const request = vi.fn();
  const mutation = vi.fn();
  const client = createAnnouncementClient({ request, mutation });
  for (const category of [
    undefined,
    "",
    "transactional",
    "held_unclassified",
  ]) {
    await expect(
      client.publish(
        id,
        { kind: "platform", id: "" },
        1,
        // @ts-expect-error Exercise untrusted runtime category input.
        category,
        "csrf",
        key,
      ),
    ).rejects.toThrow();
  }
  expect(request).not.toHaveBeenCalled();
  expect(mutation).not.toHaveBeenCalled();
});
it("publishes only explicit scope and revision without recipient input", async () => {
  const calls = vi.fn();
  const request: ProductTransport["request"] = async (path, schema, init) => {
    calls(path, schema, init);
    return schema.parse({ id, revision: 2, publication: null });
  };
  const mutation = vi.fn((method: string) => ({ method }));
  const client = createAnnouncementClient({ request, mutation });
  await client.publish(
    id,
    { kind: "course", id },
    2,
    "operational",
    "csrf",
    key,
  );
  expect(mutation).toHaveBeenCalledWith(
    "POST",
    "csrf",
    {
      scope_kind: "course",
      scope_id: id,
      expected_revision: 2,
      category: "operational",
    },
    key,
  );
  await expect(
    // @ts-expect-error Exercise invalid scope received at runtime.
    client.publish(id, { kind: "platform", id }, 2, "operational", "csrf", key),
  ).rejects.toThrow();
  expect(calls).toHaveBeenCalledTimes(1);
});

it("loads scoped announcement audiences through the central paginated transport", async () => {
  const calls = vi.fn();
  const request: ProductTransport["request"] = async (path, schema) => {
    calls(path);
    return schema.parse({
      items: [{ scope: { kind: "batch", id }, label: "Current batch" }],
      next_cursor: null,
    });
  };
  const client = createAnnouncementClient({ request, mutation: vi.fn() });
  const page = await client.scopes("batch", { cursor: key });
  expect(page.items[0].label).toBe("Current batch");
  const url = new URL(calls.mock.calls[0][0], "http://local.test");
  expect(url.pathname).toBe("/v1/staff/announcement-scopes");
  expect(Object.fromEntries(url.searchParams)).toEqual({
    limit: "20",
    cursor: key,
    kind: "batch",
  });
  await expect(client.scopes("course")).rejects.toThrow();
});
