import type { CallbackRequest, Capabilities } from "@/lib/api";
import type { Me, Role } from "@/lib/identity-contract";
import type { CourseworkBatch, Material } from "@/lib/coursework-contract";
import type { Notice } from "@/lib/announcements-contract";
import type { NotificationItem, NotificationPreferencesValue } from "@/lib/notifications-client";

export const ids = {
  account: "11111111-1111-4111-8111-111111111130",
  batch: "22222222-2222-4222-8222-222222222230",
  course: "33333333-3333-4333-8333-333333333330",
  material: "44444444-4444-4444-8444-444444444430",
  notification: "55555555-5555-4555-8555-555555555530",
  event: "66666666-6666-4666-8666-666666666630",
  request: "77777777-7777-4777-8777-777777777730",
} as const;

export function session(role: Role = "student", now = Date.now()): Me {
  const at = (minutes: number) => new Date(now + minutes * 60_000).toISOString();
  return {
    account: { id: ids.account, email: "journey30@example.invalid", email_verified: true, name: "Journey Thirty", phone: "+12025550130", phone_verified: false, role, profile_complete: true, revision: 3 },
    session: { expires_at: at(15), refresh_after: at(13), idle_expires_at: at(30), absolute_expires_at: at(480), csrf_token: "fixture-only-csrf-30" },
    permissions: [],
  };
}

export const capabilities = {
  authentication: false, managed_security: false, checkout: false, callbacks: true,
  instructor_roster: false, attendance: false, operations: false, refunds: false,
  finance_reports: false, documents: false, payment_exports: false, scheduling: false,
  schedule_changes: false, live_classes: false, discussions: false, announcements: false,
  followup: false, notifications: true, coursework: true, assignments: false,
} satisfies Capabilities;

export const batch = {
  id: ids.batch, course_id: ids.course, title: "Current journey batch", course_title: "Civil procedure",
  access_state: "active", can_upload: false,
} satisfies CourseworkBatch;
export const material = {
  id: ids.material, course_id: ids.course, batch_id: ids.batch, revision: 1,
  title: "Current journey material", description: "Material details for the selected batch.",
  published: true, created_at: "2026-11-01T00:00:00Z",
  files: [{ receipt_id: ids.material, filename: "case.pdf", bytes: 1024, sha256: "a".repeat(64), state: "released" }],
} satisfies Material;
export const notification = {
  id: ids.notification, category: "operational", title: "New announcement",
  resource: { kind: "announcement", id: ids.event }, created_at: "2026-11-01T00:00:00Z", read_at: null,
} satisfies NotificationItem;
export const notice = {
  event_id: ids.event, announcement_id: ids.event, category: "operational", revision: 1,
  scope: { kind: "batch", id: ids.batch }, title: "Current batch notice",
  body: "Read the case before the next class.", created_at: "2026-11-01T00:00:00Z",
} satisfies Notice;
export const preferences = { revision: 1, promotions_in_app: false, push_available: false } satisfies NotificationPreferencesValue;
export const callback = { name: "Journey Thirty", phone: "+12025550130", email: "journey30@example.invalid", message: "Question about the course schedule." } satisfies CallbackRequest;

type Reply = { status: number; body: { request_id: string; data?: unknown; error?: { code: string; message: string } } };
const success = (data: unknown): Reply => ({ status: 200, body: { request_id: ids.request, data } });
const denied = (status: number): Reply => ({ status, body: { request_id: ids.request, error: { code: status === 401 ? "unauthenticated" : status === 403 ? "forbidden" : "unavailable", message: "Controlled fixture response" } } });

export class JourneyFixtures {
  me: Me | null = session();
  capabilities: Capabilities = { ...capabilities };
  materialStatus = 200;
  notificationStatus = 200;
  callbackStatus = 200;
  readAt: string | null = null;
  callbackBodies: unknown[] = [];
  calls: { method: string; path: string }[] = [];

  reply(method: string, url: URL, headers: Record<string, string> = {}, body?: unknown): Reply | undefined {
    const path = url.pathname;
    this.calls.push({ method, path });
    if (method === "GET") {
      if (path === "/v1/me") return this.me ? success(this.me) : denied(401);
      if (path === "/v1/capabilities") return success(this.capabilities);
      if (path === "/v1/coursework/batches") return success({ batches: [{ ...batch, access_state: this.me?.account.role === "student" ? "active" : "assigned" }], next_cursor: null });
      if (path === `/v1/batches/${ids.batch}/materials`) return this.materialStatus === 200 ? success({ materials: [material], next_cursor: null }) : denied(this.materialStatus);
      if (path === "/v1/notifications") return success({ items: [{ ...notification, read_at: this.readAt }], next_cursor: null });
      if (path === `/v1/notifications/${ids.notification}`) return this.notificationStatus === 200 ? success({ ...notification, read_at: this.readAt }) : denied(this.notificationStatus);
      if (path === `/v1/announcements/${ids.event}`) return this.notificationStatus === 200 ? success(notice) : denied(this.notificationStatus);
      if (path === "/v1/notifications/preferences") return success(preferences);
    }
    if (method === "POST" && path === "/v1/callback-requests") {
      this.callbackBodies.push(body);
      return this.callbackStatus === 200 ? success({ id: ids.request, status: "received" }) : denied(this.callbackStatus);
    }
    if (method === "POST" && path === "/auth/activity") {
      return this.me && headers["x-csrf-token"] === this.me.session.csrf_token ? success({ idle_expires_at: this.me.session.idle_expires_at }) : denied(403);
    }
    if (method === "POST" && path === `/v1/notifications/${ids.notification}/read`) {
      if (!this.me || headers["x-csrf-token"] !== this.me.session.csrf_token || !/^[0-9a-f-]{36}$/.test(headers["idempotency-key"] ?? "")) return denied(403);
      this.readAt = new Date().toISOString();
      return success({ ...notification, read_at: this.readAt });
    }
    return undefined;
  }
}
