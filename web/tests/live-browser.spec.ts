import { expect, test, type Page } from "@playwright/test";
import { sessionFixture } from "./session-fixture";
import type { Role } from "../src/lib/identity-contract";
const id = "11111111-1111-4111-8111-111111111111";
const hostId = "22222222-2222-4222-8222-222222222222";
const operation = "33333333-3333-4333-8333-333333333333";
const at = () => new Date().toISOString();
function classRow(host = false) {
  return {
    id,
    course_id: id,
    batch_id: id,
    title: "Controlled local live class",
    revision: 2,
    state: "scheduled",
    starts_at: at(),
    ends_at: new Date(Date.now() + 3600000).toISOString(),
    timezone: "Asia/Kolkata",
    server_now: at(),
    join_window_starts_at: at(),
    actual_started_at: null,
    actual_ended_at: null,
    host_account_id: hostId,
    instructor_id: id,
    substitute_id: null,
    replaces_id: null,
    replacement_id: null,
    teaching_state: "not_started",
    recording_status: "unknown",
    recording_evidence_at: null,
    blockers: [],
    capacity: {
      purchased: null,
      entitled_students: null,
      staff_connections: 2,
      status: "unknown",
    },
    last_operation_id: null,
    operation_status: "confirmed",
    allowed_actions: {
      reschedule: false,
      cancel: false,
      replace: false,
      substitute: false,
      reconcile: false,
      join: !host,
      start: host,
      teach: host,
    },
  };
}
type Reply = {
  data?: unknown;
  status?: number;
  error?: { code: string; message: string };
};
async function controlled(
  page: Page,
  role: Role,
  extra?: (
    path: string,
    method: string,
    key: string | undefined,
  ) => Reply | undefined,
) {
  const requests: { path: string; method: string; key?: string }[] = [],
    external: string[] = [];
  const me = sessionFixture(role);
  me.account.id = id;
  await page.route("**/*", async (route) => {
    const url = new URL(route.request().url());
    if (
      !["http://127.0.0.1:3104", "http://127.0.0.1:8080"].includes(url.origin)
    ) {
      external.push(url.origin);
      await route.abort();
      return;
    }
    if (url.port !== "8080") {
      await route.continue();
      return;
    }
    const req = route.request(),
      method = req.method(),
      key = req.headers()["idempotency-key"];
    const headers = {
      "Access-Control-Allow-Origin": "http://127.0.0.1:3104",
      "Access-Control-Allow-Credentials": "true",
      "Access-Control-Allow-Headers":
        "Content-Type,X-CSRF-Token,Idempotency-Key",
      "Access-Control-Allow-Methods": "GET,POST,PATCH,OPTIONS",
    };
    if (method === "OPTIONS") {
      await route.fulfill({ status: 204, headers });
      return;
    }
    requests.push({ path: url.pathname, method, key });
    let reply = extra?.(url.pathname, method, key);
    if (!reply) {
      const row = classRow(role === "instructor" || role === "super_admin");
      const data =
        url.pathname === "/v1/me"
          ? me
          : url.pathname === "/v1/capabilities"
            ? {
                authentication: true,
                callbacks: true,
                checkout: false,
                scheduling: true,
                schedule_changes: true,
                live_classes: true,
              }
            : url.pathname === "/auth/activity"
              ? { idle_expires_at: me.session.idle_expires_at }
              : url.pathname.endsWith("/activity")
                ? {
                    class_id: id,
                    class_revision: 2,
                    teaching_state: "not_started",
                    recording_status: "unknown",
                    boundaries: [],
                    participants: [],
                    incidents: [],
                  }
                : url.pathname.endsWith("/classes")
                  ? { classes: [row], next_cursor: null }
                  : url.pathname.endsWith("/permits")
                    ? {
                        id: key,
                        class_id: id,
                        class_revision: 2,
                        purpose: role === "student" ? "join" : "start",
                        status: "issued",
                        expires_at: new Date(Date.now() + 60000).toISOString(),
                      }
                    : url.pathname.endsWith("/redeem")
                      ? {
                          class_id: id,
                          class_revision: 2,
                          role: role === "student" ? "student" : "host",
                          meeting_number: "123456789",
                          sdk_key: "controlled-key",
                          signature: "controlled-signature",
                          password: "",
                          user_name: "Local participant",
                          user_email: "local@example.test",
                          registrant_token:
                            role === "student" ? "controlled-token" : null,
                          zak:
                            role === "student" ? null : "controlled-host-token",
                          expires_at: new Date(
                            Date.now() + 1800000,
                          ).toISOString(),
                          registration_status:
                            role === "student" ? "approved" : "not_required",
                        }
                      : row;
      reply = { data, status: url.pathname.endsWith("/permits") ? 201 : 200 };
    }
    await route.fulfill({
      status: reply.status ?? 200,
      headers,
      contentType: "application/json",
      json: {
        request_id: operation,
        ...(reply.error ? { error: reply.error } : { data: reply.data }),
      },
    });
  });
  return { requests, external };
}
async function controlledFrame(page: Page) {
  await page.route("**/live-sdk/frame.html?view=*", (route) =>
    route.fulfill({
      contentType: "text/html",
      body: `<!doctype html><html lang="en"><body><p>Controlled protocol fixture. No SDK or provider meeting.</p><script>
  let port, nonce, seq=0;
  addEventListener('message',event=>{ if(event.source!==parent||event.origin!==location.origin||event.data.type!=='connect'||port)return; port=event.ports[0];nonce=event.data.nonce;port.onmessage=e=>{const m=e.data;if(m.nonce!==nonce)return;const emit=(type,extra={})=>port.postMessage({version:1,nonce,seq:++seq,type,...extra});if(m.type==='initialize')emit('initialized',{view:m.view});if(m.type==='join'){emit('joined');emit('recording',{state:'unknown'});}if(m.type==='dispose'){emit('left');port.close();}};port.start();});parent.postMessage({version:1,type:'ready'},location.origin);
  </script></body></html>`,
    }),
  );
}
test("live routes remain unavailable against the current real protected service", async ({
  page,
}) => {
  const posts: string[] = [];
  page.on("request", (req) => {
    if (req.method() === "POST" && /classes|live/.test(req.url()))
      posts.push(req.url());
  });
  await page.goto("/learn/schedule");
  await expect(
    page.getByRole("heading", { name: "Your account comes first." }),
  ).toBeVisible();
  expect(posts).toEqual([]);
});
test("controlled admin sees schedule and unknown host facts without mutation controls", async ({
  page,
}) => {
  const context = await controlled(page, "admin", (path) =>
    path.endsWith(`/live-hosts/${hostId}`)
      ? {
          data: {
            id: hostId,
            account_id: id,
            label: "Controlled owner",
            revision: 1,
            enabled: true,
            status: "unchecked",
            capacity: null,
            cloud_recording: null,
            recording_consent: null,
            storage_available: null,
            verified_at: null,
            last_operation_id: null,
            operation_status: "confirmed",
          },
        }
      : undefined,
  );
  await page.goto("/staff/schedule");
  await expect(
    page.getByRole("link", { name: "Controlled local live class" }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Schedule class", exact: true }),
  ).toHaveCount(0);
  await page.goto(`/staff/live-hosts/${hostId}`);
  await expect(
    page.getByText("Capacity not verified", { exact: true }),
  ).toBeVisible();
  await expect(page.getByRole("button", { name: "Save host" })).toHaveCount(0);
  expect(
    context.requests.filter(
      (r) => r.method === "POST" && r.path !== "/auth/activity",
    ),
  ).toEqual([]);
  expect(context.external).toEqual([]);
});
test("controlled student joins only after frame initialization and explicit redemption", async ({
  page,
}) => {
  const context = await controlled(page, "student");
  await controlledFrame(page);
  await page.goto(`/learn/schedule/${id}`);
  await expect(
    page.getByText("Recording is not confirmed active.", { exact: false }),
  ).toBeVisible();
  await page.getByRole("button", { name: "Prepare student entry" }).click();
  await expect(
    page.getByRole("button", { name: "Enter this class" }),
  ).toBeVisible();
  expect(
    context.requests.filter((r) => r.path.endsWith("/permits")),
  ).toHaveLength(1);
  expect(context.requests.some((r) => r.path.endsWith("/redeem"))).toBe(false);
  await page.getByRole("button", { name: "Enter this class" }).click();
  await expect(
    page.getByText("Connected in this browser", { exact: true }),
  ).toBeVisible();
  await expect(
    page.getByText("Local browser recording callback: unknown.", {
      exact: false,
    }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Record teaching boundary" }),
  ).toHaveCount(0);
  expect(await page.locator("body").innerText()).not.toContain(
    "controlled-token",
  );
  await page
    .getByRole("button", { name: "Close local classroom view" })
    .click();
  await expect(page.locator("iframe[title='Embedded classroom']")).toHaveCount(
    0,
  );
  expect(
    context.requests.filter((r) => r.path.endsWith("/redeem")),
  ).toHaveLength(1);
  expect(context.external).toEqual([]);
});
test("controlled unknown registration stays on original permit across disposal and inconclusive lookup", async ({
  page,
}) => {
  const context = await controlled(page, "student", (path) =>
    path.endsWith("/permits")
      ? {
          status: 503,
          error: {
            code: "registration_pending",
            message: "Registration pending",
          },
        }
      : path.startsWith("/v1/live/permits/")
        ? { status: 404, error: { code: "not_found", message: "Unavailable" } }
        : undefined,
  );
  await controlledFrame(page);
  await page.goto(`/learn/schedule/${id}`);
  await page.getByRole("button", { name: "Prepare student entry" }).click();
  await expect(
    page.getByRole("button", { name: "Check original permit" }),
  ).toBeVisible();
  const key = context.requests.find((r) => r.path.endsWith("/permits"))!.key;
  await page
    .getByRole("button", { name: "Close local classroom view" })
    .click();
  await page.getByRole("button", { name: "Check original permit" }).click();
  await expect
    .poll(() =>
      context.requests.some((r) => r.path === `/v1/live/permits/${key}`),
    )
    .toBe(true);
  await expect(
    page.getByRole("button", { name: "Request a new permit explicitly" }),
  ).toHaveCount(0);
  await expect(
    page.getByText(`Permit reference: ${key}`, { exact: true }),
  ).toBeVisible();
  expect(
    context.requests.filter((r) => r.path.endsWith("/permits")),
  ).toHaveLength(1);
  expect(context.external).toEqual([]);
});
test("controlled mobile instructor uses client view and explicit host preparation", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.addInitScript(() =>
    Object.defineProperty(navigator, "maxTouchPoints", {
      configurable: true,
      value: 5,
    }),
  );
  const context = await controlled(page, "instructor");
  await controlledFrame(page);
  await page.goto(`/teach/schedule/${id}`);
  await page.getByRole("button", { name: "Prepare host entry" }).click();
  await expect(
    page.locator("iframe[title='Embedded classroom']"),
  ).toHaveAttribute("src", "/live-sdk/frame.html?view=client");
  await page.getByRole("button", { name: "Enter this class" }).click();
  await expect(
    page.getByText("Connected in this browser", { exact: true }),
  ).toBeVisible();
  expect(context.requests.some((r) => r.path.startsWith("/v1/staff/"))).toBe(
    false,
  );
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= innerWidth,
    ),
  ).toBe(true);
  expect(context.external).toEqual([]);
});
