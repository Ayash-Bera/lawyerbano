// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { z } from "zod";
import { ApiError, createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import { createFollowupClient } from "@/lib/followup-api";
import { sessionFixture, jsonReply } from "../../tests/session-fixture";
import { SessionProvider } from "./session-provider";
import { FollowupWorkspace } from "./followup";
const id = "11111111-1111-4111-8111-111111111111",
  now = "2026-11-21T00:00:00Z";
async function setup(
  handle: (path: string, init?: RequestInit) => Promise<unknown>,
) {
  vi.stubGlobal("fetch", async () => jsonReply(sessionFixture("super_admin")));
  const controller = createSessionController({
    client: createApiClient("http://127.0.0.1:8080"),
  });
  await controller.bootstrap();
  const client = createFollowupClient({
    request: async <T,>(
      path: string,
      schema: z.ZodType<T>,
      init?: RequestInit,
    ) =>
      schema.parse(
        path.includes("scope-choices")
          ? {
              items: [{ scope: { kind: "platform" }, label: "Platform" }],
              next_cursor: null,
            }
          : await handle(path, init),
      ),
    mutation: (method, csrf, body, key) => ({
      method,
      headers: { "X-CSRF-Token": csrf, "Idempotency-Key": key! },
      body: JSON.stringify(body),
    }),
  });
  return { controller, client };
}
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});
const scopes = {
  read: [{ kind: "platform" }],
  export: [{ kind: "platform" }],
  events: true,
  export_max_rows: 500,
};
it("renders uncertain leads as text and distinguishes callback interest from payment facts", async () => {
  const h = await setup(async (path) =>
    path.endsWith("scopes")
      ? { ...scopes, export: [] }
      : {
          leads: [
            {
              source_id: `callback:${id}`,
              source: "callback",
              name: "<img src=x onerror=unexpected()>",
              phone: "+919999999999",
              email: "",
              contact_purpose: "callback_request; acknowledgment not recorded",
              state: "callback_interest",
              created_at: now,
              related_sources: [],
            },
          ],
          finance_proof: "unverified",
          as_of: now,
        },
  );
  render(
    <SessionProvider controller={h.controller}>
      <FollowupWorkspace client={h.client} view="leads" />
    </SessionProvider>,
  );
  expect(await screen.findByText("Callback interest")).toBeTruthy();
  expect(
    await screen.findByText(/Financial proof is unavailable/),
  ).toBeTruthy();
  expect(document.querySelector("img[src=x]")).toBeNull();
  expect(
    screen.queryByRole("button", { name: "Create contact export" }),
  ).toBeNull();
});
it("retries an uncertain export with the original scope and key", async () => {
  const posts: { key: string | null; body: unknown }[] = [];
  const accepted = new Set<string | null>();
  const h = await setup(async (path, init) => {
    if (path.endsWith("scopes")) return scopes;
    if (init?.method === "POST") {
      posts.push({
        key: new Headers(init.headers).get("Idempotency-Key"),
        body: JSON.parse(String(init.body)),
      });
      accepted.add(posts[posts.length - 1].key);
      if (posts.length === 1) throw new TypeError("Accepted response lost");
      return {
        id,
        query: { scope: { kind: "platform" }, limit: 100 },
        as_of: now,
        expires_at: "2026-11-22T00:00:00Z",
        row_count: 0,
        source_ids: [],
        sha256: "a".repeat(64),
        revision: 1,
      };
    }
    return { leads: [], purchases: [], finance_proof: "verified", as_of: now };
  });
  const ui = render(
    <SessionProvider controller={h.controller}>
      <FollowupWorkspace client={h.client} view="leads" />
    </SessionProvider>,
  );
  fireEvent.click(
    await screen.findByRole("button", { name: "Create contact export" }),
  );
  await screen.findByRole("button", {
    name: "Retry original request",
  });
  expect(
    (screen.getByRole("button", { name: "Apply filters" }) as HTMLButtonElement)
      .disabled,
  ).toBe(true);
  ui.rerender(
    <SessionProvider controller={h.controller}>
      <FollowupWorkspace client={h.client} view="purchases" />
    </SessionProvider>,
  );
  fireEvent.click(
    await screen.findByRole("button", { name: "Retry original request" }),
  );
  await waitFor(() => expect(posts).toHaveLength(2));
  expect(posts[0]).toEqual(posts[1]);
  expect(accepted.size).toBe(1);
  expect(await screen.findByText(/Contact export saved: 0 rows/)).toBeTruthy();
});
it("shows unresolved delivery and marks only the current event version read", async () => {
  const event = {
    id: `outbox:${id}`,
    type: "outbox_intent",
    severity: "info",
    state: "pending_delivery",
    summary: "Delivery has not been observed.",
    at: now,
    version: "a".repeat(64),
    read: false,
    revision: 0,
  };
  let marked = false;
  const posts: unknown[] = [];
  const h = await setup(async (path, init) => {
    if (path.endsWith("scopes")) return scopes;
    if (init?.method === "POST") {
      posts.push(JSON.parse(String(init.body)));
      marked = true;
      return { ...event, read: true, revision: 1 };
    }
    return {
      events: [{ ...event, read: marked, revision: marked ? 1 : 0 }],
      unread: marked ? 0 : 1,
      as_of: now,
    };
  });
  render(
    <SessionProvider controller={h.controller}>
      <FollowupWorkspace client={h.client} view="events" />
    </SessionProvider>,
  );
  expect(
    await screen.findByText("Delivery has not been observed."),
  ).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Mark read" }));
  await waitFor(() => expect(posts).toHaveLength(1));
  expect(posts[0]).toMatchObject({
    event_id: event.id,
    version: event.version,
    expected_revision: 0,
    read: true,
  });
  expect(await screen.findByText("Unread in this filter: 0")).toBeTruthy();
});

it("shows historical capture, refund and current access as separate purchase facts", async () => {
  const h = await setup(async (path) =>
    path.endsWith("scopes")
      ? scopes
      : {
          purchases: [
            {
              id,
              account_id: id,
              account_name: "Local learner",
              course_id: id,
              course_title: "Contract course",
              batch_id: id,
              batch_title: "Evening batch",
              state: "captured",
              order_state: "paid",
              payment_state: "captured",
              reconciliation_state: "verified",
              captured_at: now,
              captured_paise: 10000,
              refunded_paise: 5000,
              enrollment_state: "revoked",
              review_reasons: [],
              revision: 3,
              created_at: now,
            },
          ],
          finance_proof: "verified",
          as_of: now,
        },
  );
  render(
    <SessionProvider controller={h.controller}>
      <FollowupWorkspace client={h.client} view="purchases" />
    </SessionProvider>,
  );
  expect(
    await screen.findByRole("heading", { name: "Historical capture" }),
  ).toBeTruthy();
  expect(screen.getByText("Local learner")).toBeTruthy();
  expect(screen.getByText("Contract course: Evening batch")).toBeTruthy();
  expect(screen.getByText(/Captured:.*100.*Refunded:.*50/)).toBeTruthy();
  expect(screen.getByText(/Current access: revoked/)).toBeTruthy();
});

it("clears private contacts when a refresh loses current authority", async () => {
  let denied = false;
  const h = await setup(async (path) => {
    if (path.endsWith("scopes")) return { ...scopes, export: [] };
    if (denied) throw new ApiError("forbidden", 403);
    return {
      leads: [
        {
          source_id: `account:${id}`,
          source: "account",
          name: "Private contact",
          phone: "+919999999999",
          email: "",
          contact_purpose: "profile_contact",
          state: "pending",
          created_at: now,
          related_sources: [],
        },
      ],
      finance_proof: "verified",
      as_of: now,
    };
  });
  render(
    <SessionProvider controller={h.controller}>
      <FollowupWorkspace client={h.client} view="leads" />
    </SessionProvider>,
  );
  await screen.findByText("Private contact");
  denied = true;
  fireEvent.click(screen.getByRole("button", { name: "Refresh records" }));
  await screen.findByRole("alert");
  expect(screen.queryByText("Private contact")).toBeNull();
});

it("reauthorizes contact download and never exposes data after denial", async () => {
  let downloads = 0;
  const h = await setup(async (path, init) => {
    if (path.endsWith("scopes")) return scopes;
    if (path.endsWith("download")) {
      downloads++;
      throw new ApiError("forbidden", 403);
    }
    if (init?.method === "POST")
      return {
        id,
        query: { scope: { kind: "platform" }, limit: 100 },
        as_of: now,
        expires_at: "2026-11-22T00:00:00Z",
        row_count: 0,
        source_ids: [],
        sha256: "a".repeat(64),
        revision: 1,
      };
    return { leads: [], finance_proof: "verified", as_of: now };
  });
  render(
    <SessionProvider controller={h.controller}>
      <FollowupWorkspace client={h.client} view="leads" />
    </SessionProvider>,
  );
  fireEvent.click(
    await screen.findByRole("button", { name: "Create contact export" }),
  );
  fireEvent.click(
    await screen.findByRole("button", { name: "Download contact CSV" }),
  );
  await screen.findByRole("alert");
  expect(downloads).toBe(1);
  expect(document.querySelector("a[download]")).toBeNull();
});
