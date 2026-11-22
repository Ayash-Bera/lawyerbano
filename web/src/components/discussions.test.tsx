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
import { createDiscussionClient } from "@/lib/discussions-api";
import { createAnnouncementClient } from "@/lib/announcements-api";
import type { Role } from "@/lib/identity-contract";
import { sessionFixture, jsonReply } from "../../tests/session-fixture";
import { SessionProvider } from "./session-provider";
import { DiscussionWorkspace } from "./discussions";
import { AnnouncementWorkspace } from "./announcements";
const id = "11111111-1111-4111-8111-111111111111",
  batch = "22222222-2222-4222-8222-222222222222";
const now = new Date().toISOString();
const text = "<img src=x onerror=unexpected()>";
const question = {
  id,
  batch_id: batch,
  owner_id: id,
  title: text,
  body: "Question evidence",
  revision: 1,
  hidden: false,
  created_at: now,
  updated_at: now,
  allowed_actions: { edit: false, reply: true, moderate: true },
};
async function setup(
  role: Role,
  handle: (path: string, init?: RequestInit) => Promise<unknown>,
  customScopes = false,
) {
  vi.stubGlobal("fetch", async () => jsonReply(sessionFixture(role)));
  const controller = createSessionController({
    client: createApiClient("http://127.0.0.1:8080"),
  });
  await controller.bootstrap();
  const request = async <T,>(
    path: string,
    schema: z.ZodType<T>,
    init?: RequestInit,
  ) => {
    if (!customScopes && path.startsWith("/v1/staff/announcement-scopes")) {
      const kind = new URL(path, "http://local.test").searchParams.get("kind")!;
      return schema.parse({
        items: [
          {
            scope: { kind, id: kind === "platform" ? "" : batch },
            label:
              kind === "platform"
                ? "Platform"
                : kind === "course"
                  ? "Course audience"
                  : "Batch audience",
          },
        ],
        next_cursor: null,
      });
    }
    return schema.parse(await handle(path, init));
  };
  const mutation = (
    method: string,
    csrf: string,
    body?: unknown,
    key?: string,
  ) => ({
    method,
    body: JSON.stringify(body),
    headers: { "X-CSRF-Token": csrf, "Idempotency-Key": key ?? "" },
  });
  return {
    controller,
    discussions: createDiscussionClient({ request, mutation }),
    announcements: createAnnouncementClient({ request, mutation }),
  };
}
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});
it("loads announcement audiences from authorized choices without reference entry", async () => {
  const requests: string[] = [];
  const h = await setup(
    "super_admin",
    async (path) => {
      requests.push(path);
      if (path.startsWith("/v1/staff/announcement-scopes"))
        return {
          items: path.includes("kind=batch")
            ? [
                {
                  scope: { kind: "batch", id: batch },
                  label: "Current publication audience",
                },
              ]
            : [],
          next_cursor: null,
        };
      return { items: [], next_cursor: null };
    },
    true,
  );
  render(
    <SessionProvider controller={h.controller}>
      <AnnouncementWorkspace space="staff" client={h.announcements} />
    </SessionProvider>,
  );
  fireEvent.change(await screen.findByLabelText("Audience type"), {
    target: { value: "batch" },
  });
  await waitFor(() =>
    expect(
      requests.some((p) => p.startsWith("/v1/staff/announcement-scopes")),
    ).toBe(true),
  );
  expect(screen.queryByLabelText("Batch reference")).toBeNull();
  expect(
    await screen.findByRole("option", { name: "Current publication audience" }),
  ).toBeTruthy();
});
it("retains explicit publication category while a publish response is uncertain", async () => {
  const posts: { key: string | null; body: unknown }[] = [];
  const accepted = new Set<string>();
  let release: () => void = () => {};
  const publication = {
    event_id: batch,
    revision: 1,
    category: "promotional",
    recipient_count: 1,
    created_at: now,
    delivery_status: "pending_delivery",
  };
  let resolved = false;
  const h = await setup("super_admin", async (_path, init) => {
    if (init?.method === "POST") {
      const key = new Headers(init.headers).get("Idempotency-Key");
      posts.push({ key, body: JSON.parse(String(init.body)) });
      accepted.add(key!);
      if (posts.length === 1) {
        await new Promise<void>((r) => {
          release = r;
        });
        throw new TypeError("Accepted response lost");
      }
      resolved = true;
      return { id, revision: 1, publication };
    }
    return {
      items: [
        {
          id,
          scope: { kind: "platform", id: "" },
          title: "Published content",
          body: "Original content",
          revision: 1,
          created_at: now,
          publication: resolved ? publication : null,
        },
      ],
      next_cursor: null,
    };
  });
  render(
    <SessionProvider controller={h.controller}>
      <AnnouncementWorkspace space="staff" client={h.announcements} />
    </SessionProvider>,
  );
  const category = await screen.findByLabelText("Publication category");
  const publish = screen.getByRole("button", { name: "Publish revision 1" });
  expect((publish as HTMLButtonElement).disabled).toBe(true);
  fireEvent.change(category, { target: { value: "promotional" } });
  fireEvent.click(publish);
  await waitFor(() => expect(posts).toHaveLength(1));
  expect((category as HTMLSelectElement).disabled).toBe(true);
  expect(
    (screen.getByLabelText("Audience") as HTMLSelectElement).disabled,
  ).toBe(true);
  fireEvent.change(category, { target: { value: "operational" } });
  release();
  const retry = await screen.findByRole("button", {
    name: "Retry original request",
  });
  expect((category as HTMLSelectElement).disabled).toBe(true);
  fireEvent.change(category, { target: { value: "operational" } });
  fireEvent.click(retry);
  await waitFor(() => expect(posts).toHaveLength(2));
  expect(posts[1]).toEqual(posts[0]);
  expect(posts[0].body).toEqual({
    scope_kind: "platform",
    scope_id: "",
    expected_revision: 1,
    category: "promotional",
  });
  expect(accepted.size).toBe(1);
  await waitFor(() =>
    expect(
      (screen.getByLabelText("Audience") as HTMLSelectElement).disabled,
    ).toBe(false),
  );
});
it("edits only title and body from an existing question at its current revision", async () => {
  const posted: unknown[] = [];
  const h = await setup("student", async (path, init) => {
    if (init?.method === "PATCH") {
      posted.push(JSON.parse(String(init.body)));
      return { question_id: id, reply_id: null, revision: 2 };
    }
    return path.endsWith(id)
      ? {
          ...question,
          allowed_actions: { edit: true, reply: false, moderate: false },
        }
      : { items: [], next_cursor: null };
  });
  render(
    <SessionProvider controller={h.controller}>
      <DiscussionWorkspace
        space="student"
        client={h.discussions}
        batchId={batch}
        questionId={id}
      />
    </SessionProvider>,
  );
  fireEvent.click(await screen.findByText("Edit your question"));
  fireEvent.change(screen.getByLabelText("Message"), {
    target: { value: "Edited question" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Save question" }));
  await waitFor(() =>
    expect(posted).toEqual([
      { title: text, body: "Edited question", expected_revision: 1 },
    ]),
  );
});
it("renders learner questions as text and never offers peer replies or moderation", async () => {
  const h = await setup("student", async (path) =>
    path.endsWith(id) ? question : { items: [], next_cursor: null },
  );
  render(
    <SessionProvider controller={h.controller}>
      <DiscussionWorkspace
        space="student"
        client={h.discussions}
        batchId={batch}
        questionId={id}
      />
    </SessionProvider>,
  );
  expect(await screen.findByRole("heading", { name: text })).toBeTruthy();
  expect(document.querySelector("img[src=x]")).toBeNull();
  expect(screen.queryByRole("button", { name: "Post reply" })).toBeNull();
  expect(screen.queryByLabelText("Moderation reason")).toBeNull();
});
it("keeps an uncertain instructor reply payload and key for retry, then clears content on access loss", async () => {
  const posted: { key: string | null; body: unknown }[] = [];
  let denied = false;
  const h = await setup("instructor", async (path, init) => {
    if (init?.method === "POST") {
      posted.push({
        key: new Headers(init.headers).get("Idempotency-Key"),
        body: JSON.parse(String(init.body)),
      });
      if (posted.length === 1) throw new TypeError("Response lost");
      return { question_id: id, reply_id: id, revision: 2 };
    }
    if (denied) throw new ApiError("forbidden", 403);
    return path.endsWith(id) ? question : { items: [], next_cursor: null };
  });
  render(
    <SessionProvider controller={h.controller}>
      <DiscussionWorkspace
        space="instructor"
        client={h.discussions}
        batchId={batch}
        questionId={id}
      />
    </SessionProvider>,
  );
  fireEvent.change(await screen.findByLabelText("Reply"), {
    target: { value: "Assigned instructor answer" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Post reply" }));
  const retry = await screen.findByRole("button", {
    name: "Retry original request",
  });
  fireEvent.click(retry);
  await waitFor(() => expect(posted).toHaveLength(2));
  expect(posted[0]).toEqual(posted[1]);
  await waitFor(() =>
    expect(
      screen
        .getByRole("button", { name: "Refresh questions" })
        .hasAttribute("disabled"),
    ).toBe(false),
  );
  denied = true;
  fireEvent.click(screen.getByRole("button", { name: "Refresh questions" }));
  await screen.findByRole("alert");
  expect(screen.queryByText("Question evidence")).toBeNull();
});
it("shows publication as pending delivery and retains immutable history access", async () => {
  const item = {
    id,
    scope: { kind: "platform", id: "" },
    title: "Course update",
    body: text,
    revision: 1,
    created_at: now,
    publication: null,
  };
  const h = await setup("super_admin", async (path, init) =>
    init?.method === "POST"
      ? {
          id,
          revision: 1,
          publication: {
            category: "operational",
            event_id: batch,
            revision: 1,
            recipient_count: 2,
            created_at: now,
            delivery_status: "pending_delivery",
          },
        }
      : { items: path.includes("staff") ? [item] : [], next_cursor: null },
  );
  render(
    <SessionProvider controller={h.controller}>
      <AnnouncementWorkspace space="staff" client={h.announcements} />
    </SessionProvider>,
  );
  fireEvent.change(await screen.findByLabelText("Publication category"), {
    target: { value: "operational" },
  });
  fireEvent.click(
    await screen.findByRole("button", { name: "Publish revision 1" }),
  );
  expect(
    await screen.findByText(
      /Publication saved as operational for 2 recipients. Delivery is pending/,
    ),
  ).toBeTruthy();
  expect(
    screen.getByRole("button", { name: "View revision history" }),
  ).toBeTruthy();
  expect(document.querySelector("img[src=x]")).toBeNull();
});

it("retains an accepted announcement command through attempted audience changes", async () => {
  const posts: { key: string | null; body: unknown }[] = [];
  const accepted = new Set<string>();
  let release: (() => void) | undefined;
  const h = await setup("super_admin", async (_path, init) => {
    if (init?.method === "POST") {
      const key = new Headers(init.headers).get("Idempotency-Key");
      posts.push({ key, body: JSON.parse(String(init.body)) });
      accepted.add(key!);
      if (posts.length === 1) {
        await new Promise<void>((resolve) => {
          release = resolve;
        });
        throw new TypeError("Accepted response lost");
      }
      return { id, revision: 1, publication: null };
    }
    return { items: [], next_cursor: null };
  });
  render(
    <SessionProvider controller={h.controller}>
      <AnnouncementWorkspace space="staff" client={h.announcements} />
    </SessionProvider>,
  );
  fireEvent.change(await screen.findByLabelText("Title"), {
    target: { value: "Original draft" },
  });
  fireEvent.change(screen.getByLabelText("Message"), {
    target: { value: "Original body" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Save draft" }));
  await waitFor(() => expect(posts).toHaveLength(1));
  expect(
    (screen.getByLabelText("Audience") as HTMLSelectElement).disabled,
  ).toBe(true);
  fireEvent.change(screen.getByLabelText("Audience type"), {
    target: { value: "course" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Refresh audiences" }));
  release!();
  const retry = await screen.findByRole("button", {
    name: "Retry original request",
  });
  expect(
    (
      screen.getByRole("button", {
        name: "Refresh audiences",
      }) as HTMLButtonElement
    ).disabled,
  ).toBe(true);
  fireEvent.click(retry);
  await waitFor(() => expect(posts).toHaveLength(2));
  expect(posts[1]).toEqual(posts[0]);
  expect(accepted.size).toBe(1);
  await waitFor(() =>
    expect(
      (screen.getByLabelText("Audience") as HTMLSelectElement).disabled,
    ).toBe(false),
  );
  fireEvent.change(screen.getByLabelText("Audience type"), {
    target: { value: "batch" },
  });
  expect(
    await screen.findByText("Selected audience: Batch audience"),
  ).toBeTruthy();
});

it("hides stale authoring choices after a scope refresh denies access", async () => {
  let denied = false;
  const h = await setup(
    "super_admin",
    async (path) => {
      if (path.startsWith("/v1/staff/announcement-scopes")) {
        if (denied)
          throw new ApiError("forbidden", 403);
        return {
          items: [
            { scope: { kind: "platform", id: "" }, label: "Current audience" },
          ],
          next_cursor: null,
        };
      }
      return { items: [], next_cursor: null };
    },
    true,
  );
  render(
    <SessionProvider controller={h.controller}>
      <AnnouncementWorkspace space="staff" client={h.announcements} />
    </SessionProvider>,
  );
  await screen.findByRole("button", { name: "Save draft" });
  denied = true;
  fireEvent.click(screen.getByRole("button", { name: "Refresh audiences" }));
  await screen.findByRole("alert");
  expect(screen.queryByRole("option", { name: "Current audience" })).toBeNull();
  expect(screen.queryByRole("button", { name: "Save draft" })).toBeNull();
});

it("shows an empty current audience list without a manual-reference fallback", async () => {
  const h = await setup(
    "admin",
    async () => ({ items: [], next_cursor: null }),
    true,
  );
  render(
    <SessionProvider controller={h.controller}>
      <AnnouncementWorkspace space="staff" client={h.announcements} />
    </SessionProvider>,
  );
  expect(
    await screen.findByText("No authorized audiences on this page."),
  ).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Save draft" })).toBeNull();
  expect(screen.queryByLabelText("Batch reference")).toBeNull();
});

it("pages current audiences and distinguishes unavailable choices from empty", async () => {
  let unavailable = false;
  const h = await setup(
    "admin",
    async (path) => {
      if (path.startsWith("/v1/staff/announcement-scopes")) {
        if (unavailable)
        throw new ApiError("unavailable", 503);
        const params = new URL(path, "http://local.test").searchParams;
        if (params.get("kind") !== "batch")
          return { items: [], next_cursor: null };
        const second = params.get("cursor") === batch;
        return {
          items: [
            {
              scope: { kind: "batch", id: second ? id : batch },
              label: second ? "Second audience" : "First audience",
            },
          ],
          next_cursor: second ? null : batch,
        };
      }
      return { items: [], next_cursor: null };
    },
    true,
  );
  render(
    <SessionProvider controller={h.controller}>
      <AnnouncementWorkspace space="staff" client={h.announcements} />
    </SessionProvider>,
  );
  fireEvent.change(await screen.findByLabelText("Audience type"), {
    target: { value: "batch" },
  });
  await screen.findByText("Selected audience: First audience");
  fireEvent.click(screen.getByRole("button", { name: "Next audiences" }));
  await screen.findByText("Selected audience: Second audience");
  expect(screen.queryByRole("option", { name: "First audience" })).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "First audiences" }));
  await screen.findByText("Selected audience: First audience");
  unavailable = true;
  fireEvent.click(screen.getByRole("button", { name: "Refresh audiences" }));
  await screen.findByRole("alert");
  expect(
    screen.queryByText("No authorized audiences on this page."),
  ).toBeNull();
  expect(screen.queryByRole("button", { name: "Save draft" })).toBeNull();
});
