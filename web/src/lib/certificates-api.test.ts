import { afterEach, expect, it, vi } from "vitest";
import { ApiError, createApiClient } from "./api";

const batch = "11111111-1111-4111-8111-111111111111";
const family = "22222222-2222-4222-8222-222222222222";
const resource = "33333333-3333-4333-8333-333333333333";
const change = { kind: "revoke" as const, batch_id: batch, family_id: family, expected_revision: 3,
  reason: "Correct original eligibility", source_ref: "review-123" };
const reply = (data: unknown, status = 200) => new Response(JSON.stringify({ request_id: resource, ...(status < 400 ? { data } : { error: data }) }),
  { status, headers: { "Content-Type": "application/json" } });
afterEach(() => { vi.unstubAllGlobals(); vi.unstubAllEnvs(); });

it("retains exact original bytes, key and generation after acceptance followed by timeout", async () => {
  const posts: { body: unknown; key: string | null; generation: string | null; csrf: string | null }[] = [];
  let heads = 0;
  vi.stubGlobal("fetch", async (_url: URL, init: RequestInit) => {
    if (init.method !== "POST") { heads++; return reply({ channel: "certificate-family", generation: 1, state: "initial" }); }
    const h = new Headers(init.headers);
    posts.push({ body: init.body, key: h.get("Idempotency-Key"), generation: h.get("X-Command-Generation"), csrf: h.get("X-CSRF-Token") });
    if (posts.length === 1) throw new DOMException("response lost after acceptance", "TimeoutError");
    return reply({ operation_id: h.get("Idempotency-Key"), resource_id: family, revision: 4, state: "confirmed" });
  });
  const client = createApiClient("http://127.0.0.1:18129").certificates;
  const command = await client.prepare(change);
  await expect(command.send("first-csrf")).rejects.toMatchObject({ code: "unreachable" });
  expect(command.status).toBe("unknown");
  expect(client.pending("certificate-family")).toBe(command);
  await expect(client.prepare({ ...change, reason: "New action" })).rejects.toMatchObject({ code: "command_unresolved" });
  await expect(command.send("current-csrf")).resolves.toMatchObject({ operation_id: command.operationId, state: "confirmed" });
  expect(command.status).toBe("confirmed");
  expect(heads).toBe(1);
  expect(posts).toHaveLength(2);
  expect(posts[0].body).toBe(posts[1].body);
  expect(posts[0].key).toBe(posts[1].key);
  expect(posts[0].generation).toBe("1");
  expect(posts[1].generation).toBe("1");
  expect(posts[1].csrf).toBe("current-csrf");
});

it.each([401, 403, 503])("denied channel head %s sends no mutation", async status => {
  let requests = 0;
  vi.stubGlobal("fetch", async (_url: URL, init: RequestInit) => {
    requests++;
    expect(init.method).not.toBe("POST");
    return reply({ code: "forbidden", message: "Denied" }, status);
  });
  const client = createApiClient("http://127.0.0.1:18129").certificates;
  await expect(client.prepare(change)).rejects.toMatchObject({ status });
  expect(requests).toBe(1);
});

it.each(["open", "closed"])("occupied %s head refuses a new command", async state => {
  vi.stubGlobal("fetch", async () => reply({ channel: "certificate-family", generation: 7, state, operation_id: resource }));
  await expect(createApiClient("http://127.0.0.1:18129").certificates.prepare(change)).rejects.toMatchObject({ code: "command_occupied" });
});

it.each(["revision_conflict", "resource_unavailable", "reconciliation_required"])("retains original after %s and never renews its generation", async code => {
  const calls: RequestInit[] = [];
  vi.stubGlobal("fetch", async (_url: URL, init: RequestInit) => {
    calls.push(init);
    return init.method === "POST" ? reply({ code, message: "Held" }, code === "revision_conflict" ? 409 : 503)
      : reply({ channel: "certificate-family", generation: 9, state: "fenced", operation_id: resource });
  });
  const client = createApiClient("http://127.0.0.1:18129").certificates;
  const command = await client.prepare(change);
  await expect(command.send("csrf")).rejects.toBeInstanceOf(ApiError);
  await expect(client.prepare(change)).rejects.toMatchObject({ code: "command_unresolved" });
  await expect(command.send("csrf")).rejects.toMatchObject({ code });
  expect(calls).toHaveLength(3);
  expect(calls[1].body).toBe(calls[2].body);
  expect(new Headers(calls[2].headers).get("X-Command-Generation")).toBe("9");
  expect(command.status).toBe(code === "revision_conflict" ? "conflict" : "unknown");
});

it("serializes a finalization once and rejects a foreign receipt", async () => {
  vi.stubGlobal("fetch", async (url: URL, init: RequestInit) => {
    if (init.method !== "POST") return reply({ channel: "certificate-finalize", generation: 1, state: "initial" });
    expect(String(url)).toContain(`/v1/batches/${batch}/certificates/finalizations`);
    expect(init.body).toBe(JSON.stringify({ expected_revision: 0, curriculum_sha256: "a".repeat(64), completion_date: "2026-12-01" }));
    return reply({ operation_id: resource, resource_id: batch, revision: 1, state: "confirmed" });
  });
  const command = await createApiClient("http://127.0.0.1:18129").certificates.prepare({ kind: "finalize", batch_id: batch,
    expected_revision: 0, curriculum_sha256: "a".repeat(64), completion_date: "2026-12-01" });
  await expect(command.send("csrf")).rejects.toMatchObject({ code: "invalid_response" });
  expect(command.status).toBe("unknown");
});

it.each(["resource", "revision"])("rejects a confirmed receipt with the wrong %s", async field => {
  vi.stubGlobal("fetch", async (_url: URL, init: RequestInit) => init.method !== "POST"
    ? reply({ channel: "certificate-family", generation: 1, state: "initial" })
    : reply({ operation_id: new Headers(init.headers).get("Idempotency-Key"), resource_id: field === "resource" ? resource : family,
      revision: field === "revision" ? 5 : 4, state: "confirmed" }));
  const command = await createApiClient("http://127.0.0.1:18129").certificates.prepare(change);
  await expect(command.send("csrf")).rejects.toMatchObject({ code: "invalid_response" });
  expect(command.status).toBe("unknown");
});

it("fetches an authorized PDF from the isolated host without browser credentials", async () => {
  vi.stubEnv("NEXT_PUBLIC_CERTIFICATE_FILES_ORIGIN", "https://files.example.test");
  const calls: RequestInit[] = [];
  vi.stubGlobal("fetch", async (url: URL, init: RequestInit) => {
    calls.push(init);
    if (init.method === "POST") return reply({ url: `https://files.example.test/v1/certificate-files/${"a".repeat(43)}`, expires_at: new Date(Date.now() + 30000).toISOString() });
    expect(new URL(url).origin).toBe("https://files.example.test");
    expect(init).toMatchObject({ credentials: "omit", redirect: "error", cache: "no-store", referrerPolicy: "no-referrer" });
    expect(new Headers(init.headers).has("Authorization")).toBe(false);
    expect(new Headers(init.headers).has("Cookie")).toBe(false);
    return new Response("%PDF-1.7\nfixture", { headers: { "Content-Type": "application/pdf" } });
  });
  const client = createApiClient("http://127.0.0.1:18129").certificates;
  expect(client.downloadsAvailable).toBe(true);
  const blob = await client.download(resource, "csrf");
  expect(blob.type).toBe("application/pdf");
  expect(blob.size).toBeGreaterThan(0);
  expect(calls).toHaveLength(2);
});

it.each(["foreign", "expired", "query", "unbounded"])("rejects a %s grant before any file request", async reason => {
  vi.stubEnv("NEXT_PUBLIC_CERTIFICATE_FILES_ORIGIN", "https://files.example.test");
  const fetcher = vi.fn(async () => reply({
    url: `https://${reason === "foreign" ? "foreign.example.test" : "files.example.test"}/v1/certificate-files/${"a".repeat(43)}${reason === "query" ? "?token=x" : ""}`,
    expires_at: new Date(Date.now() + (reason === "expired" ? -1000 : reason === "unbounded" ? 120000 : 30000)).toISOString(),
  }));
  vi.stubGlobal("fetch", fetcher);
  await expect(createApiClient("http://127.0.0.1:18129").certificates.download(resource, "csrf")).rejects.toMatchObject({ code: "invalid_response" });
  expect(fetcher).toHaveBeenCalledTimes(1);
});

it.each(["oversize", "empty", "html"])("rejects a %s file response", async reason => {
  vi.stubEnv("NEXT_PUBLIC_CERTIFICATE_FILES_ORIGIN", "https://files.example.test");
  vi.stubGlobal("fetch", async (_url: URL, init: RequestInit) => init.method === "POST"
    ? reply({ url: `https://files.example.test/v1/certificate-files/${"a".repeat(43)}`, expires_at: new Date(Date.now() + 30000).toISOString() })
    : new Response(reason === "oversize" ? new Uint8Array(10 * 1024 * 1024 + 1) : reason === "empty" ? "" : "<html>",
      { headers: { "Content-Type": reason === "html" ? "text/html" : "application/pdf" } }));
  await expect(createApiClient("http://127.0.0.1:18129").certificates.download(resource, "csrf")).rejects.toMatchObject({ code: "invalid_response" });
});
