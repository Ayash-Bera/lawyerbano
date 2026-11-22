// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { z } from "zod";
import { createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import { createFollowupClient, type FollowupClient } from "@/lib/followup-api";
import type { FollowupQuery, StaffEvent } from "@/lib/followup-contract";
import { jsonReply, sessionFixture } from "../../tests/session-fixture";
import { SessionProvider } from "./session-provider";
import { FollowupCommandFeedback, useFollowupCommands } from "./followup-commands";

const now = "2026-11-21T00:00:00Z";
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

it.each(["export", "read"] as const)(
  "refuses occupied %s replacement and preserves its original sender after unmount",
  async (mode) => {
    vi.stubGlobal("fetch", async () => jsonReply(sessionFixture("super_admin")));
    const controller = createSessionController({ client: createApiClient("http://127.0.0.1:8080") });
    await controller.bootstrap();
    const query: FollowupQuery = { scope: { kind: "platform" }, q: "Original filter", limit: 25 };
    const event: StaffEvent = {
      id: "outbox:11111111-1111-4111-8111-111111111111", type: "outbox_intent",
      severity: "info", state: "pending_delivery", summary: "Original private summary",
      at: now, version: "a".repeat(64), revision: 3, read: false,
    };
    const posts: { key: string; body: unknown }[] = [];
    const accepted = new Set<string>();
    const mutation = (method: string, csrf: string, body: unknown, key?: string): RequestInit => ({
      method, headers: { "X-CSRF-Token": csrf, "Idempotency-Key": key! }, body: JSON.stringify(body),
    });
    const originalClient = createFollowupClient({
      mutation,
      request: async <T,>(_path: string, schema: z.ZodType<T>, init?: RequestInit) => {
        const key = new Headers(init?.headers).get("Idempotency-Key")!;
        const body = JSON.parse(String(init?.body));
        posts.push({ key, body });
        accepted.add(key);
        if (posts.length === 1) throw new TypeError("Accepted response lost");
        return schema.parse(mode === "export" ? {
          id: key, query: body.query, as_of: now, expires_at: "2026-11-22T00:00:00Z",
          row_count: 0, source_ids: [], sha256: "a".repeat(64), revision: 1,
        } : { ...event, version: "a".repeat(64), revision: 4, read: true });
      },
    });
    let replacementCalls = 0;
    const replacementClient = createFollowupClient({
      mutation,
      request: async () => { replacementCalls++; throw new Error("Replacement sender must not run"); },
    });
    function Probe({ name, client }: { name: string; client: FollowupClient }) {
      const commands = useFollowupCommands(client);
      const command = mode === "export" ? commands.exportCommand : commands.readCommand;
      return <section aria-label={name}>
        <button onClick={() => mode === "export"
          ? commands.createExport(query, name)
          : commands.markRead(query, event, name)}>Start {name}</button>
        <FollowupCommandFeedback command={command} message={command.receipt ? "Original command confirmed" : undefined} />
        {commands.admissionError && <p role="alert">{commands.admissionError}</p>}
      </section>;
    }
    const frame = (first: boolean) => <SessionProvider controller={controller}>
      {first && <Probe key="original" name="Original scope" client={originalClient} />}
      <Probe key="replacement" name="Another scope" client={replacementClient} />
    </SessionProvider>;
    const ui = render(frame(true));
    fireEvent.click(screen.getByRole("button", { name: "Start Original scope" }));
    query.q = "Changed filter";
    event.version = "b".repeat(64);
    event.revision = 99;
    event.read = true;
    const second = within(screen.getByRole("region", { name: "Another scope" }));
    await second.findByRole("button", { name: "Retry original request" });
    fireEvent.click(second.getByRole("button", { name: "Start Another scope" }));
    expect(await second.findByText(/An earlier command is still unconfirmed/)).toBeTruthy();
    expect(posts).toHaveLength(1);
    expect(replacementCalls).toBe(0);
    ui.rerender(frame(false));
    expect(screen.getByText(mode === "export" ? "Contact export for Original scope" : "Staff event read marker for Original scope: outbox:11111111-1111-4111-8111-111111111111")).toBeTruthy();
    expect(screen.queryByText("Original private summary")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Retry original request" }));
    await screen.findByText("Original command confirmed");
    await waitFor(() => expect(posts).toHaveLength(2));
    expect(posts[1]).toEqual(posts[0]);
    expect(posts[0].body).toEqual(mode === "export" ? {
      query: { scope: { kind: "platform" }, q: "Original filter", limit: 25 }, expected_revision: 0,
    } : {
      query: { scope: { kind: "platform" }, q: "Original filter", limit: 25 },
      event_id: "outbox:11111111-1111-4111-8111-111111111111",
      version: "a".repeat(64), expected_revision: 3, read: true,
    });
    expect(replacementCalls).toBe(0);
    expect(accepted.size).toBe(1);
  },
);
