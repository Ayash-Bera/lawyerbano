// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { z } from "zod";
import { ApiError, createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import { createFollowupClient } from "@/lib/followup-api";
import { sessionFixture, jsonReply } from "../../tests/session-fixture";
import { SessionProvider } from "./session-provider";
import { FollowupWorkspace } from "./followup";

const now = "2026-11-21T00:00:00Z";
const eventID = "outbox:11111111-1111-4111-8111-111111111111";
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

it.each(["export", "read"] as const)(
  "requires explicit new %s intent after a conflict and current-state refresh",
  async (mode) => {
    vi.stubGlobal("fetch", async () => jsonReply(sessionFixture("super_admin")));
    const controller = createSessionController({
      client: createApiClient("http://127.0.0.1:8080"),
    });
    await controller.bootstrap();
    const posts: { key: string; body: unknown }[] = [];
    let readsAfterConflict = 0;
    let resolveRefresh!: () => void;
    const refresh = new Promise<void>((resolve) => { resolveRefresh = resolve; });
    const currentEvent = (revision: number) => ({
      id: eventID, type: "outbox_intent", severity: "info",
      state: "pending_delivery", summary: "Delivery has not been observed.",
      at: now, version: (revision === 7 ? "a" : "b").repeat(64),
          read: revision === 8, revision,
    });
    const client = createFollowupClient({
      request: async <T,>(path: string, schema: z.ZodType<T>, init?: RequestInit) => {
        if (init?.method === "POST") {
          const key = new Headers(init.headers).get("Idempotency-Key")!;
          const body = JSON.parse(String(init.body));
          posts.push({ key, body });
          if (posts.length === 1) throw new ApiError("revision_conflict", 409);
          return schema.parse(mode === "export" ? {
            id: key, query: body.query, as_of: now,
            expires_at: "2026-11-22T00:00:00Z", row_count: 0,
            source_ids: [], sha256: "a".repeat(64), revision: 1,
          } : { ...currentEvent(9), read: false });
        }
        if (path.endsWith("/scopes")) return schema.parse({
          read: [{ kind: "platform" }], export: [{ kind: "platform" }],
          events: true, export_max_rows: 500,
        });
        if (path.includes("/scope-choices?")) return schema.parse({
          items: [{ scope: { kind: "platform" }, label: "Platform" }],
          next_cursor: null,
        });
        if (posts.length === 1) {
          readsAfterConflict++;
          await refresh;
        }
        return schema.parse({
          leads: [], finance_proof: "verified", as_of: now,
          events: [currentEvent(posts.length === 0 ? 7 : posts.length === 1 ? 8 : 9)],
          unread: posts.length === 1 ? 0 : 1,
        });
      },
      mutation: (method, csrf, body, key) => ({
        method, headers: { "X-CSRF-Token": csrf, "Idempotency-Key": key! },
        body: JSON.stringify(body),
      }),
    });
    render(
      <SessionProvider controller={controller}>
        <FollowupWorkspace client={client} view={mode === "export" ? "leads" : "events"} />
      </SessionProvider>,
    );
    fireEvent.click(await screen.findByRole("button", {
      name: mode === "export" ? "Create contact export" : "Mark read",
    }));
    await screen.findByText("This record changed. Reload it before making another change.");
    await waitFor(() => expect(readsAfterConflict).toBeGreaterThan(0));
    expect(screen.queryByRole("button", { name: "Retry original request" })).toBeNull();
    expect(screen.queryByText(/Contact export saved/)).toBeNull();
    expect(posts).toHaveLength(1);
    const pendingAction = screen.queryByRole("button", {
      name: mode === "export" ? "Create contact export" : "Mark unread",
    }) as HTMLButtonElement | null;
    expect(pendingAction === null || pendingAction.disabled).toBe(true);
    resolveRefresh();
    const next = await screen.findByRole("button", {
      name: mode === "export" ? "Create contact export" : "Mark unread",
    });
    await waitFor(() => expect((next as HTMLButtonElement).disabled).toBe(false));
    expect(posts).toHaveLength(1);
    fireEvent.click(next);
    await waitFor(() => expect(posts).toHaveLength(2));
    expect(posts[1].key).not.toBe(posts[0].key);
    if (mode === "export") {
      expect(posts[1].body).toEqual({ query: { scope: { kind: "platform" }, limit: 100 }, expected_revision: 0 });
      await screen.findByText("Contact export saved: 0 rows.");
    } else {
      expect(posts[0].body).toEqual({
        query: { scope: { kind: "platform" }, limit: 25 }, event_id: eventID,
        version: "a".repeat(64), expected_revision: 7, read: true,
      });
      expect(posts[1].body).toEqual({
        query: { scope: { kind: "platform" }, limit: 25 }, event_id: eventID,
        version: "b".repeat(64), expected_revision: 8, read: false,
      });
      await screen.findByText("Unread in this filter: 1");
    }
  },
);
