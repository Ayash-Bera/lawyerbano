// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { useContext } from "react";
import { createApiClient } from "@/lib/api";
import { defineCommandChannel, type AccountCommandRegistry, type CommandBinding } from "@/lib/account-commands";
import type { AnnouncementReceipt, AnnouncementScope, AnnouncementText } from "@/lib/announcements-contract";
import { createSessionController } from "@/lib/session";
import { sessionFixture } from "../../tests/session-fixture";
import { SessionProvider } from "./session-provider";
import { WorkspaceShell } from "./workspace-shell";
import { AccountCommandsContext } from "./account-commands";

const batch = "11111111-1111-4111-8111-111111111111";
const announcement = "22222222-2222-4222-8222-222222222222";
const event = "33333333-3333-4333-8333-333333333333";
const scope = { kind: "batch" as const, id: batch };
const now = "2026-11-22T12:00:00Z";
const draft = { id: announcement, scope, title: "Original batch draft", body: "Original draft body", revision: 3, created_at: now, publication: null };
type ResponseValue = { status?: number; data: unknown };
type Kind = "create" | "edit" | "publish";
type Sent = { path: string; method: string; body: unknown; key: string | null; csrf: string | null };
const lost: ResponseValue = { status: 503, data: { code: "unavailable", message: "Response lost after commit" } };
type CreateBinding = CommandBinding & { scope: AnnouncementScope; scopeLabel: string; change: { kind: "create"; body: AnnouncementText } };
const observedChannel = defineCommandChannel<CreateBinding, AnnouncementReceipt>("announcements", "announcements");
function CaptureCommands({ capture }: { capture: (registry: AccountCommandRegistry) => void }) {
  const registry = useContext(AccountCommandsContext);
  if (registry) capture(registry);
  return null;
}
function confirmed(kind: Kind): ResponseValue {
  return { data: {
    id: announcement, revision: kind === "create" ? 1 : kind === "edit" ? 4 : 3,
    publication: kind === "publish" ? { category: "promotional", event_id: event, revision: 3, recipient_count: 1, created_at: now, delivery_status: "pending_delivery" } : null,
  } };
}
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

async function setup(kind: Kind, malformed = false) {
  let me = sessionFixture("super_admin");
  me.account.id = "44444444-4444-4444-8444-444444444444";
  let denied = false;
  let scopeFailure: ResponseValue | undefined;
  let draftFailure: ResponseValue | undefined;
  let omitOriginal = false;
  let scopeRefresh: Promise<void> | undefined;
  let resumeScopeRefresh!: () => void;
  let draftRevision = draft.revision;
  let refresh: Promise<void> | undefined;
  let resumeRefresh!: () => void;
  let release!: (value: ResponseValue) => void;
  let nextMutation: Promise<ResponseValue> | undefined;
  let releaseNext!: (value: ResponseValue) => void;
  let registry!: AccountCommandRegistry;
  const capture = (value: AccountCommandRegistry) => { registry = value; };
  const response = new Promise<ResponseValue>((resolve) => { release = resolve; });
  const sent: Sent[] = [];
  const draftReads: string[] = [];
  const audienceReads: string[] = [];
  const effects = new Set<string>();
  vi.stubGlobal("fetch", async (input: URL, init?: RequestInit) => {
    const url = new URL(input);
    let reply: ResponseValue;
    if (url.pathname === "/v1/me") reply = { data: me };
    else if (url.pathname === "/v1/capabilities") reply = { data: { authentication: true, callbacks: true, checkout: false, live_classes: false, announcements: true, discussions: true } };
    else if (url.pathname === "/v1/announcements") reply = { data: { items: [], next_cursor: null } };
    else if (url.pathname === "/v1/staff/announcement-scopes") {
      audienceReads.push(url.search);
      await scopeRefresh;
      reply = scopeFailure ?? (denied
        ? { status: 403, data: { code: "forbidden", message: "Authority removed" } }
        : { data: { items: url.searchParams.get("kind") === "batch"
          ? omitOriginal ? [{ scope: { kind: "batch", id: event }, label: "Another current audience" }] : [{ scope, label: "Original batch audience" }]
          : [{ scope: { kind: "platform", id: "" }, label: "Platform audience" }], next_cursor: omitOriginal ? event : null } });
    }
    else if (init?.method === "POST" || init?.method === "PATCH") {
      const headers = new Headers(init.headers);
      sent.push({ path: url.pathname, method: init.method, body: JSON.parse(String(init.body)), key: headers.get("Idempotency-Key"), csrf: headers.get("X-CSRF-Token") });
      effects.add(sent.at(-1)!.key!);
      const pending = nextMutation;
      nextMutation = undefined;
      reply = sent.length === 1 ? (malformed ? { data: { accepted: true } } : await response) : pending ? await pending : confirmed(kind);
    } else if (url.pathname === "/v1/staff/announcements") {
      draftReads.push(url.search);
      await refresh;
      reply = draftFailure ?? (denied
        ? { status: 404, data: { code: "not_found", message: "Not found" } }
        : { data: { items: url.searchParams.get("scope_kind") === "batch" ? [{ ...draft, revision: draftRevision }] : [], next_cursor: null } });
    }
    else reply = { status: 404, data: { code: "not_found", message: "Not found" } };
    return new Response(JSON.stringify({ request_id: event, ...(reply.status && reply.status >= 400 ? { error: reply.data } : { data: reply.data }) }), { status: reply.status ?? 200 });
  });
  const controller = createSessionController({ client: createApiClient("http://127.0.0.1:18115") });
  await controller.bootstrap();
  let page = 0;
  const view = (section: string[]) => <SessionProvider controller={controller}><CaptureCommands capture={capture} /><WorkspaceShell key={page} role="staff" section={section} /></SessionProvider>;
  const mounted = render(view(["announcements"]));
  await screen.findByLabelText("Audience type");
  fireEvent.change(screen.getByLabelText("Audience type"), { target: { value: "batch" } });
  await screen.findByRole("heading", { name: draft.title });
  return {
    controller, sent, effects, release, draftReads, audienceReads,
    command: () => registry.getSnapshot(observedChannel),
    replace(scope: AnnouncementScope) {
      const original = registry.getSnapshot(observedChannel).binding;
      if (!original) throw new Error("Original command required");
      nextMutation = new Promise<ResponseValue>((resolve) => { releaseNext = resolve; });
      return registry.run(observedChannel, registry.getOwner(), {
        ...original, scope, resourceIdentity: `${scope.kind}:${scope.id}:new`,
        change: { kind: "create", body: { title: "New command title", body: "New command body" } },
      }, (csrf, key, binding) => controller.client.announcements.create(binding.scope, binding.change.body, csrf, key));
    },
    finishReplacement(value: ResponseValue) { releaseNext(value); },
    navigate(section: string[]) { page++; mounted.rerender(view(section)); },
    deny() { denied = true; },
    unavailable() { scopeFailure = lost; },
    restoreAudiences() { scopeFailure = undefined; },
    omitOriginalAudience() { omitOriginal = true; },
    holdAudienceRefresh() { scopeRefresh = new Promise<void>((resolve) => { resumeScopeRefresh = resolve; }); },
    finishAudienceRefresh(value?: ResponseValue) { scopeFailure = value; resumeScopeRefresh(); },
    holdDraftRefresh() { refresh = new Promise<void>((resolve) => { resumeRefresh = resolve; }); },
    finishDraftRefresh(value?: ResponseValue) { draftFailure = value; draftRevision++; resumeRefresh(); },
    async identity(change: "account" | "role" | "logout") {
      if (change === "logout") { act(() => controller.forget()); return; }
      me = { ...me, account: { ...me.account, ...(change === "account" ? { id: event } : { role: "admin" as const }), revision: me.account.revision + 1 } };
      await act(() => controller.bootstrap());
    },
    async rotateCsrf() {
      me = { ...me, session: { ...me.session, csrf_token: "fresh-csrf" } };
      await act(() => controller.bootstrap());
    },
  };
}

function submit(kind: Kind) {
  if (kind === "publish") {
    fireEvent.change(screen.getByLabelText("Publication category"), { target: { value: "promotional" } });
    fireEvent.click(screen.getByRole("button", { name: "Publish revision 3" }));
  } else {
    const label = kind === "create" ? "Save draft" : "Save new revision";
    if (kind === "edit") fireEvent.click(screen.getByText("Create a new revision"));
    const form = within(screen.getByRole("form", { name: label }));
    fireEvent.change(form.getByLabelText("Title"), { target: { value: "Original command title" } });
    fireEvent.change(form.getByLabelText("Message"), { target: { value: "Original command body" } });
    fireEvent.click(form.getByRole("button", { name: label }));
  }
}

for (const kind of ["create", "edit", "publish"] as const) {
  it.each(["in flight", "held"])(`retains the original ${kind} command across full page replacement while %s`, async (phase) => {
    const h = await setup(kind);
    submit(kind);
    await waitFor(() => expect(h.sent).toHaveLength(1));
    if (phase === "held") {
      await act(async () => { h.release(lost); });
      await screen.findByRole("button", { name: "Retry original request" });
    }
    h.navigate([]);
    expect(screen.queryByRole("heading", { name: "Publish announcements" })).toBeNull();
    h.navigate(["announcements"]);
    try {
      await screen.findByRole("heading", { name: "Publish announcements" });
      expect((screen.getByLabelText("Audience type") as HTMLSelectElement).disabled).toBe(true);
      expect((screen.getByLabelText("Audience type") as HTMLSelectElement).value).toBe("batch");
      await screen.findByText("Selected audience: Original batch audience");
      if (kind === "publish") expect((screen.getByLabelText("Publication category") as HTMLSelectElement).value).toBe("promotional");
    } finally {
      if (phase === "in flight") await act(async () => { h.release(lost); });
    }
    await screen.findByRole("button", { name: "Retry original request" });
    await h.rotateCsrf();
    fireEvent.click(screen.getByRole("button", { name: "Retry original request" }));
    await screen.findByText(kind === "publish" ? "Publication saved as promotional for 1 recipients. Delivery is pending." : `Draft revision ${kind === "create" ? 1 : 4} saved.`);
    expect(h.sent).toHaveLength(2);
    expect(h.sent[1]).toEqual({ ...h.sent[0], csrf: "fresh-csrf" });
    expect(h.sent[0].key).toMatch(/^[0-9a-f-]{36}$/);
    expect(h.sent[0].body).toEqual({ scope_kind: "batch", scope_id: batch,
      ...(kind === "publish" ? { expected_revision: 3, category: "promotional" } : { title: "Original command title", body: "Original command body", ...(kind === "edit" ? { expected_revision: 3 } : {}) }),
    });
    expect(h.sent[0].path).toBe(`/v1/staff/announcements${kind === "create" ? "" : `/${announcement}${kind === "publish" ? "/publish" : ""}`}`);
    expect(h.effects.size).toBe(1);
  });
}

it("retains a malformed accepted publication response through page replacement", async () => {
  const h = await setup("publish", true);
  submit("publish");
  await screen.findByRole("button", { name: "Retry original request" });
  h.navigate([]);
  h.navigate(["announcements"]);
  fireEvent.click(await screen.findByRole("button", { name: "Retry original request" }));
  await screen.findByText("Publication saved as promotional for 1 recipients. Delivery is pending.");
  expect(h.sent[1]).toEqual(h.sent[0]);
  h.navigate([]);
  h.navigate(["announcements"]);
  await screen.findByText("Publication saved as promotional for 1 recipients. Delivery is pending.");
  expect(screen.getByText("Original audience: Original batch audience")).toBeTruthy();
  expect(screen.getByText("Original revision: 3, category: promotional")).toBeTruthy();
});

it.each(["account", "role", "logout"] as const)("clears private announcement recovery and fences a late response after %s change", async (change) => {
  const h = await setup("create");
  submit("create");
  await waitFor(() => expect(h.sent).toHaveLength(1));
  h.navigate([]);
  await h.identity(change);
  h.navigate(["announcements"]);
  await act(async () => { h.release(lost); });
  expect(screen.queryByRole("button", { name: "Retry original request" })).toBeNull();
  expect(screen.queryByDisplayValue("Original command body")).toBeNull();
  expect(h.sent).toHaveLength(1);
});

it("clears original recovery when current publication authority is denied on reentry", async () => {
  const h = await setup("publish");
  submit("publish");
  await act(async () => { h.release(lost); });
  await screen.findByRole("button", { name: "Retry original request" });
  h.navigate([]);
  h.deny();
  h.navigate(["announcements"]);
  await screen.findByRole("alert");
  await waitFor(() => expect(screen.queryByRole("button", { name: "Retry original request" })).toBeNull());
  expect(screen.queryByText(/Original audience:/)).toBeNull();
  expect(h.sent).toHaveLength(1);
});

it("rejects invalid draft input before occupying the announcement channel", async () => {
  const h = await setup("create");
  const form = within(screen.getByRole("form", { name: "Save draft" }));
  fireEvent.change(form.getByLabelText("Title"), { target: { value: "   " } });
  fireEvent.change(form.getByLabelText("Message"), { target: { value: "Draft body" } });
  fireEvent.click(form.getByRole("button", { name: "Save draft" }));
  await screen.findByText("Check the text lengths and required fields.");
  expect(h.sent).toHaveLength(0);
  expect(screen.queryByRole("button", { name: "Retry original request" })).toBeNull();
  expect((screen.getByLabelText("Audience type") as HTMLSelectElement).disabled).toBe(false);
});

it("keeps a held publication recoverable when audience revalidation is unavailable", async () => {
  const h = await setup("publish");
  submit("publish");
  await act(async () => { h.release(lost); });
  await screen.findByRole("button", { name: "Retry original request" });
  h.navigate([]);
  h.unavailable();
  h.navigate(["announcements"]);
  await screen.findByRole("button", { name: "Retry original request" });
  expect(screen.queryByText("Original audience: Original batch audience")).toBeNull();
  fireEvent.click(await screen.findByRole("button", { name: "Retry original request" }));
  await waitFor(() => expect(h.sent).toHaveLength(2));
  expect(h.sent[1]).toEqual(h.sent[0]);
  h.navigate([]);
  h.restoreAudiences();
  h.navigate(["announcements"]);
  await screen.findByText("Publication saved as promotional for 1 recipients. Delivery is pending.");
});

function expectOriginalHidden() {
  expect(screen.queryByRole("region", { name: "Original announcement request" })).toBeNull();
  expect(screen.queryByText("Original audience: Original batch audience")).toBeNull();
  expect(screen.queryByText("Original command title")).toBeNull();
  expect(screen.queryByText("Original command body")).toBeNull();
  expect(screen.queryByText("Selected audience: Original batch audience")).toBeNull();
}

async function detachAuthorRead(h: Awaited<ReturnType<typeof setup>>, source: "drafts" | "audiences" = "drafts") {
  h.navigate([]);
  const reads = source === "drafts" ? h.draftReads : h.audienceReads;
  const before = reads.length;
  if (source === "drafts") h.holdDraftRefresh();
  else h.holdAudienceRefresh();
  h.navigate(["announcements"]);
  await waitFor(() => expect(reads.length).toBeGreaterThan(before));
  await screen.findByText(source === "drafts" ? "Loading drafts..." : "Loading authorized audiences...");
  h.navigate([]);
  expect(screen.queryByRole("heading", { name: "Publish announcements" })).toBeNull();
}

it.each([403, 404])("clears the original command on exact-scope %s after unmount and fences its late success", async (status) => {
  const h = await setup("create");
  submit("create");
  await waitFor(() => expect(h.sent).toHaveLength(1));
  await detachAuthorRead(h);
  await act(async () => h.finishDraftRefresh({ status, data: { code: status === 403 ? "forbidden" : "not_found", message: "Original scope denied" } }));
  await act(async () => h.release(confirmed("create")));
  await waitFor(() => expect(h.command().binding).toBeUndefined());
  expect(h.command().receipt).toBeUndefined();
  expect(h.command().key).toBeUndefined();
  expect(h.command().status).toBe("idle");
  expect(h.sent).toHaveLength(1);
});

it("clears a retained command when a reached authoring denial arrives after page unmount", async () => {
  const h = await setup("create");
  submit("create");
  await waitFor(() => expect(h.sent).toHaveLength(1));
  await detachAuthorRead(h, "audiences");
  await act(async () => h.finishAudienceRefresh({ status: 403, data: { code: "forbidden", message: "Authoring denied" } }));
  await act(async () => h.release(lost));
  await waitFor(() => expect(h.command().binding).toBeUndefined());
  expect(h.command().status).toBe("idle");
});

it.each([lost, { data: { unexpected: true } }] as ResponseValue[])("preserves original recovery after an unknown detached scope response %#", async (reply) => {
  const h = await setup("create");
  submit("create");
  await waitFor(() => expect(h.sent).toHaveLength(1));
  const original = h.command();
  await detachAuthorRead(h);
  await act(async () => h.finishDraftRefresh(reply));
  expect(h.command().key).toBe(original.key);
  expect(h.command().binding).toEqual(original.binding);
  await act(async () => h.release(lost));
  await waitFor(() => expect(h.command().status).toBe("held"));
  h.navigate(["announcements"]);
  fireEvent.click(await screen.findByRole("button", { name: "Retry original request" }));
  await waitFor(() => expect(h.command().status).toBe("succeeded"));
  expect(h.sent[1]).toEqual(h.sent[0]);
  expect(h.effects.size).toBe(1);
});

it.each(["same", "unrelated"] as const)("does not let a detached denial clear a newer command for the %s scope", async (target) => {
  const h = await setup("create");
  submit("create");
  await waitFor(() => expect(h.sent).toHaveLength(1));
  const originalKey = h.command().key;
  await detachAuthorRead(h);
  await act(async () => h.release(confirmed("create")));
  await waitFor(() => expect(h.command().status).toBe("succeeded"));
  act(() => { expect(h.replace(target === "same" ? scope : { kind: "batch", id: event }).accepted).toBe(true); });
  await waitFor(() => expect(h.sent).toHaveLength(2));
  const replacement = h.command();
  expect(replacement.key).not.toBe(originalKey);
  await act(async () => h.finishDraftRefresh({ status: 403, data: { code: "forbidden", message: "Old scope read denied" } }));
  expect(h.command()).toEqual(replacement);
  await act(async () => h.finishReplacement(lost));
  await waitFor(() => expect(h.command().status).toBe("held"));
  expect(h.command().key).toBe(replacement.key);
  expect(h.command().binding?.change.body.title).toBe("New command title");
});

it.each(["held", "inflight"] as const)("hides original private content while a delayed audience denial resolves for a %s command", async (phase) => {
  const h = await setup("create");
  submit("create");
  await waitFor(() => expect(h.sent).toHaveLength(1));
  if (phase === "held") { await act(async () => h.release(lost)); await screen.findByRole("button", { name: "Retry original request" }); }
  h.navigate([]);
  h.holdAudienceRefresh();
  h.navigate(["announcements"]);
  await screen.findByText("Loading authorized audiences...");
  expectOriginalHidden();
  await act(async () => h.finishAudienceRefresh({ status: 403, data: { code: "forbidden", message: "Authority removed" } }));
  await screen.findByRole("alert");
  if (phase === "inflight") await act(async () => h.release(lost));
  await waitFor(() => expect(screen.queryByRole("button", { name: "Retry original request" })).toBeNull());
  expectOriginalHidden();
  expect(h.sent).toHaveLength(1);
});

it.each(["listed", "another-page"] as const)("withholds retained draft content until exact scope reauthorization when its audience is %s", async (choice) => {
  const h = await setup("create");
  submit("create");
  await act(async () => h.release(lost));
  await screen.findByRole("button", { name: "Retry original request" });
  h.navigate([]);
  if (choice === "another-page") h.omitOriginalAudience();
  h.holdDraftRefresh();
  const readsBefore = h.draftReads.length;
  h.navigate(["announcements"]);
  await screen.findByText("Loading drafts...");
  expectOriginalHidden();
  expect(screen.getByRole("button", { name: "Retry original request" })).toBeTruthy();
  expect((screen.getByLabelText("Audience type") as HTMLSelectElement).disabled).toBe(true);
  await act(async () => h.finishDraftRefresh());
  await screen.findByText("Original command body");
  expect(h.draftReads.length - readsBefore).toBe(1);
  expect(screen.getByText("Original audience: Original batch audience")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Retry original request" }));
  await screen.findByText("Draft revision 1 saved.");
  expect(h.sent[1]).toEqual(h.sent[0]);
  expect(h.effects.size).toBe(1);
});

it("clears private recovery on an exact-scope denial after the chooser omitted that audience", async () => {
  const h = await setup("create");
  submit("create");
  await act(async () => h.release(lost));
  await screen.findByRole("button", { name: "Retry original request" });
  h.navigate([]);
  h.omitOriginalAudience();
  h.holdDraftRefresh();
  h.navigate(["announcements"]);
  await screen.findByText("Loading drafts...");
  expectOriginalHidden();
  await act(async () => h.finishDraftRefresh({ status: 404, data: { code: "not_found", message: "Current scope unavailable" } }));
  await waitFor(() => expect(screen.queryByRole("button", { name: "Retry original request" })).toBeNull());
  expectOriginalHidden();
  expect(h.sent).toHaveLength(1);
});

it("retains only generic recovery when the omitted original audience cannot be reauthorized", async () => {
  const h = await setup("create");
  submit("create");
  await act(async () => h.release(lost));
  await screen.findByRole("button", { name: "Retry original request" });
  h.navigate([]);
  h.omitOriginalAudience();
  h.holdDraftRefresh();
  h.navigate(["announcements"]);
  await screen.findByText("Loading drafts...");
  await act(async () => h.finishDraftRefresh(lost));
  expectOriginalHidden();
  fireEvent.click(screen.getByRole("button", { name: "Retry original request" }));
  await waitFor(() => expect(h.sent).toHaveLength(2));
  expect(h.sent[1]).toEqual(h.sent[0]);
  expect(h.effects.size).toBe(1);
  expectOriginalHidden();
  expect(screen.queryByText("Draft revision 1 saved.")).toBeNull();
});

it("waits for current drafts after a conflict before admitting an explicit new revision command", async () => {
  const h = await setup("publish");
  submit("publish");
  await waitFor(() => expect(h.sent).toHaveLength(1));
  h.holdDraftRefresh();
  await act(async () => { h.release({ status: 409, data: { code: "revision_conflict", message: "Revision changed" } }); });
  await screen.findByText("Loading drafts...");
  expect(screen.queryByRole("button", { name: "Retry original request" })).toBeNull();
  expect((screen.getByLabelText("Audience type") as HTMLSelectElement).disabled).toBe(true);
  expect(h.sent).toHaveLength(1);
  await act(async () => { h.finishDraftRefresh(); });
  await screen.findByRole("button", { name: "Publish revision 4" });
  fireEvent.change(screen.getByLabelText("Publication category"), { target: { value: "operational" } });
  fireEvent.click(screen.getByRole("button", { name: "Publish revision 4" }));
  await waitFor(() => expect(h.sent).toHaveLength(2));
  expect(h.sent[1].key).not.toBe(h.sent[0].key);
  expect(h.sent[1].body).toEqual({ scope_kind: "batch", scope_id: batch, expected_revision: 4, category: "operational" });
});
