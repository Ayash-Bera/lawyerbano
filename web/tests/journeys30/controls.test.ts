import { describe, expect, it } from "vitest";
import { meSchema } from "@/lib/identity-contract";
import { courseworkBatchesSchema, materialsSchema } from "@/lib/coursework-contract";
import { noticeSchema } from "@/lib/announcements-contract";
import { createNotificationsClient } from "@/lib/notifications-client";
import { batch, ids, JourneyFixtures, material, notice, notification, preferences, session } from "./fixtures";
import { localOrigin, requestClass } from "./network-policy";

const frontend = "http://127.0.0.1:18330";
const api = "http://127.0.0.1:18331";
const endpoint = (path: string) => new URL(path, api);

describe("fixture contract controls, no browser or product acceptance", () => {
  it("validates identity, coursework and announcement fixtures with actual schemas", () => {
    for (const role of ["student", "instructor", "admin", "super_admin"] as const) expect(meSchema.parse(session(role)).account.role).toBe(role);
    expect(courseworkBatchesSchema.parse({ batches: [batch], next_cursor: null }).batches).toHaveLength(1);
    expect(materialsSchema.parse({ materials: [material], next_cursor: null }).materials[0].files[0].state).toBe("released");
    expect(noticeSchema.parse(notice).event_id).toBe(ids.event);
  });

  it("rejects malformed identities and file states using positive schema controls", () => {
    const valid = session();
    expect(meSchema.safeParse(valid).success).toBe(true);
    expect(meSchema.safeParse({ ...valid, account: { ...valid.account, role: "owner" } }).success).toBe(false);
    expect(materialsSchema.safeParse({ materials: [{ ...material, files: [{ ...material.files[0], state: "safe" }] }], next_cursor: null }).success).toBe(false);
  });

  it("uses the real notification client's response validators", async () => {
    const client = createNotificationsClient({
      request: async (path, schema) => schema.parse(path.includes("preferences") ? preferences : path.includes("announcements") ? notice : path.includes("?") ? { items: [notification], next_cursor: null } : notification),
      mutation: (method, csrf, body, key) => ({ method, headers: { "X-CSRF-Token": csrf, "Idempotency-Key": key ?? "" }, body: JSON.stringify(body) }),
    });
    expect((await client.list()).items).toHaveLength(1);
    expect((await client.get(ids.notification)).resource.id).toBe(ids.event);
    expect((await client.preferences()).push_available).toBe(false);
    expect((await client.announcement(ids.event)).title).toBe(notice.title);
  });

  it("models successful reads, then recognized denials without successful data", () => {
    const fixture = new JourneyFixtures();
    const path = endpoint(`/v1/batches/${ids.batch}/materials`);
    expect(fixture.reply("GET", path)?.status).toBe(200);
    fixture.materialStatus = 403;
    expect(fixture.reply("GET", path)).toMatchObject({ status: 403, body: { error: { code: "forbidden" } } });
    expect(fixture.reply("GET", path)?.body.data).toBeUndefined();
    fixture.me = null;
    expect(fixture.reply("GET", endpoint("/v1/me"))?.status).toBe(401);
  });

  it("guards the only private fixture mutation with current CSRF and an operation key", () => {
    const fixture = new JourneyFixtures();
    const path = endpoint(`/v1/notifications/${ids.notification}/read`);
    expect(fixture.reply("POST", path)?.status).toBe(403);
    expect(fixture.readAt).toBeNull();
    const headers = { "x-csrf-token": fixture.me!.session.csrf_token, "idempotency-key": ids.request };
    expect(fixture.reply("POST", path, headers)?.status).toBe(200);
    expect(fixture.readAt).not.toBeNull();
  });

  it.each(["/v1/orders", "/v1/uploads", "/v1/notifications/preferences", "/auth/login", "/v1/capabilities"])("refuses unspecified mutation %s", path => {
    expect(new JourneyFixtures().reply("POST", endpoint(path))).toBeUndefined();
  });

  it("preserves an unconfirmed callback as an error", () => {
    const fixture = new JourneyFixtures();
    fixture.callbackStatus = 503;
    const result = fixture.reply("POST", endpoint("/v1/callback-requests"), {}, { name: "Fixture" });
    expect(result?.status).toBe(503);
    expect(result?.body.data).toBeUndefined();
    expect(fixture.callbackBodies).toHaveLength(1);
  });
});

describe("network isolation controls", () => {
  it.each([frontend, api, "http://[::1]:18330", "http://localhost:18330"])("accepts explicit isolated origin %s", origin => {
    expect(localOrigin(origin)).toBe(new URL(origin).origin);
  });
  it.each([undefined, "https://example.com", "http://127.0.0.1:3104", "http://127.0.0.1", "http://user:pass@localhost:18330", `${frontend}/path`, `${frontend}?token=x`, `${frontend}#x`])("refuses unapproved target %s", origin => {
    expect(() => localOrigin(origin)).toThrow();
  });
  it("permits app documents/assets and routes explicit API reads only to fixtures", () => {
    expect(requestClass(`${frontend}/learn/materials`, "GET", frontend, api)).toBe("page");
    expect(requestClass(`${frontend}/_next/static/chunk.js`, "GET", frontend, api)).toBe("page");
    expect(requestClass(`${api}/v1/me`, "GET", frontend, api)).toBe("fixture");
    expect(requestClass(`${frontend}/v1/me`, "GET", frontend, frontend)).toBe("fixture");
  });
  it.each([
    ["https://example.com/pixel", "GET"], [`${frontend}/contact`, "POST"],
    [`${frontend}/api/checkout`, "GET"], [`${frontend}/auth/login`, "GET"],
    [`${api}/unknown`, "GET"], ["http://user:pass@127.0.0.1:18330/login", "GET"],
  ])("blocks unintended traffic %s %s", (url, method) => {
    expect(requestClass(url, method, frontend, api)).toBe("blocked");
  });
});
