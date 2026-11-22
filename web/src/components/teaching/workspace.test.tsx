// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { z } from "zod";
import { ApiError, createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import { createTeachingClient } from "@/lib/teaching-client";
import type { Role } from "@/lib/identity-contract";
import { jsonReply, sessionFixture } from "../../../tests/session-fixture";
import { SessionProvider } from "../session-provider";
import { TeachingOverview } from "./overview";
import { TeachingRoster } from "./roster";

const batch = "11111111-1111-4111-8111-111111111111";
const classId = "22222222-2222-4222-8222-222222222222";
const learner = "33333333-3333-4333-8333-333333333333";
async function setup(role: Role, handle: (path: string) => Promise<unknown>) {
  vi.stubGlobal("fetch", async () => jsonReply(sessionFixture(role)));
  const controller = createSessionController({ client: createApiClient("http://127.0.0.1:8080") });
  await controller.bootstrap();
  const request = vi.fn(handle);
  const client = createTeachingClient({ request: async <T,>(path: string, schema: z.ZodType<T>) => schema.parse(await request(path)) });
  return { controller, client, request };
}
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

it("shows only the nested class roster link for a class-only substitute", async () => {
  const f = await setup("instructor", async (path) => ({ items: path.includes("/classes") ? [{
    id: classId, batch_id: batch, course_id: batch, title: "Substitute class",
    starts_at: "2026-11-23T12:00:00Z", ends_at: "2026-11-23T13:00:00Z",
  }] : [], next_cursor: null }));
  render(<SessionProvider controller={f.controller}><TeachingOverview client={f.client} links={{ assignments: true, materials: true, purchases: true }} /></SessionProvider>);
  const link = await screen.findByRole("link", { name: "View class roster" });
  expect(link.getAttribute("href")).toBe(`/teach/batches/${batch}/classes/${classId}/roster`);
  expect(screen.queryByRole("link", { name: "View batch roster" })).toBeNull();
  expect(screen.queryByRole("link", { name: "Assignments" })).toBeNull();
  expect(screen.queryByRole("link", { name: "Study materials" })).toBeNull();
  expect(screen.queryByRole("link", { name: "Staff purchases" })).toBeNull();
});

it("renders roster text safely and removes stale names during refresh and after scope loss", async () => {
  let refresh = false;
  let reject: ((error: unknown) => void) | undefined;
  const name = "<img src=x onerror=unexpected()>";
  const f = await setup("instructor", async () => {
    if (refresh) return new Promise((_, no) => { reject = no; });
    return { items: [{ account_id: learner, name }], next_cursor: null, batch_id: batch, class_id: null };
  });
  const { container } = render(<SessionProvider controller={f.controller}><TeachingRoster client={f.client} batchId={batch} /></SessionProvider>);
  expect(await screen.findByText(name)).toBeTruthy();
  expect(container.querySelector("img")).toBeNull();
  expect(screen.queryByRole("button", { name: /export/i })).toBeNull();
  refresh = true;
  fireEvent.click(screen.getByRole("button", { name: "Refresh roster" }));
  await waitFor(() => expect(screen.queryByText(name)).toBeNull());
  await waitFor(() => expect(reject).toBeDefined());
  reject!(new ApiError("not_found", 404, "local-request"));
  expect(await screen.findByText("This teaching scope is no longer available to your account.")).toBeTruthy();
  expect(screen.queryByText(name)).toBeNull();
});

it("fetches the next bounded page and preserves the exact roster scope", async () => {
  const next = "44444444-4444-4444-8444-444444444444";
  const f = await setup("instructor", async (path) => ({
    items: [{ account_id: path.includes("cursor=") ? next : learner, name: path.includes("cursor=") ? "Second learner" : "First learner" }],
    next_cursor: path.includes("cursor=") ? null : learner,
    batch_id: batch, class_id: classId,
  }));
  render(<SessionProvider controller={f.controller}><TeachingRoster client={f.client} batchId={batch} classId={classId} /></SessionProvider>);
  await screen.findByText("First learner");
  fireEvent.click(screen.getByRole("button", { name: "Next page" }));
  await screen.findByText("Second learner");
  expect(f.request.mock.calls.at(-1)?.[0]).toBe(`/v1/teaching/batches/${batch}/classes/${classId}/roster?limit=20&cursor=${learner}`);
  expect(screen.queryByText("First learner")).toBeNull();
});

it("does not request a roster for students or malformed routes", async () => {
  const f = await setup("student", async () => ({}));
  const view = render(<SessionProvider controller={f.controller}><TeachingRoster client={f.client} batchId={batch} /></SessionProvider>);
  expect(f.request).not.toHaveBeenCalled();
  view.unmount();
  const staff = await setup("instructor", async () => ({}));
  render(<SessionProvider controller={staff.controller}><TeachingRoster client={staff.client} batchId="bad" /></SessionProvider>);
  await screen.findByText("This roster address is invalid.");
  expect(staff.request).not.toHaveBeenCalled();
});
