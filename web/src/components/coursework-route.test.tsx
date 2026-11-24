// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { useQueryClient } from "@tanstack/react-query";
import { createApiClient, type Capabilities } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import type { CourseworkBatch, Material } from "@/lib/coursework-contract";
import type { Assignment } from "@/lib/coursework-assignments-contract";
import type { Role } from "@/lib/identity-contract";
import LearnPage from "@/app/learn/[[...section]]/page";
import TeachPage from "@/app/teach/[[...section]]/page";
import StaffPage from "@/app/staff/[[...section]]/page";
import { jsonReply, sessionFixture } from "../../tests/session-fixture";
import { SessionProvider } from "./session-provider";

const batchId = "11111111-1111-4111-8111-111111111111";
const courseId = "22222222-2222-4222-8222-222222222222";
const materialId = "33333333-3333-4333-8333-333333333333";
const otherBatchId = "44444444-4444-4444-8444-444444444444";
const batch: CourseworkBatch = { id: batchId, course_id: courseId, title: "Current batch", course_title: "Civil procedure", access_state: "active", can_upload: false };
const material: Material = { id: materialId, course_id: courseId, batch_id: batchId, revision: 1, title: "Verified material details", description: "Current material description", published: true, created_at: "2026-11-01T00:00:00Z", files: [] };
const assignment: Assignment = { id: materialId, course_id: courseId, batch_id: batchId, revision: 1, title: "Case analysis", instructions: "Read the case and explain the ruling.", maximum_marks: "20", published: true, reopen_required: false, created_at: "2026-11-01T00:00:00Z", opens_at: "2026-11-01T00:00:00Z", due_at: "2026-12-01T00:00:00Z", evaluated_at: "2026-11-24T00:00:00Z", window_state: "open" };
let me: ReturnType<typeof sessionFixture>;
let capabilities: Partial<Capabilities>;
let capabilityStatus: number;
let resourceStatus: number;
let requested: string[];
let materialRows: Material[];

vi.mock("next/navigation", () => ({ usePathname: () => "/learn/materials" }));
beforeEach(() => {
  me = sessionFixture();
  capabilities = { authentication: true, checkout: false, callbacks: false, coursework: true, assignments: true };
  capabilityStatus = 200;
  resourceStatus = 200;
  requested = [];
  materialRows = [material];
  vi.stubGlobal("fetch", async (input: URL, init?: RequestInit) => {
    const path = new URL(input).pathname;
    requested.push(path);
    if (init?.method && init.method !== "GET") throw new Error("This fixture permits reads only");
    if (path === "/v1/me") return jsonReply(me);
    if (path === "/v1/capabilities") return jsonReply(capabilityStatus === 200 ? capabilities : { code: "unavailable", message: "Held" }, capabilityStatus);
    if (resourceStatus !== 200) return jsonReply({ code: "unavailable", message: "Held" }, resourceStatus);
    if (path === "/v1/coursework/batches") return jsonReply({ batches: [{ ...batch, access_state: me.account.role === "student" ? "active" : "assigned" }], next_cursor: null });
    if (path === `/v1/batches/${batchId}/materials`) return jsonReply({ materials: materialRows, next_cursor: null });
    if (path === `/v1/batches/${otherBatchId}/materials`) return jsonReply({ materials: [], next_cursor: null });
    if (path === `/v1/batches/${batchId}/assignments`) return jsonReply({ assignments: [assignment], next_cursor: null });
    return jsonReply({ code: "not_found", message: "Not found" }, 404);
  });
});
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

function RefreshCapabilities() {
  const cache = useQueryClient();
  return <button onClick={() => void cache.invalidateQueries({ queryKey: ["workspace-capabilities"] })}>Refresh fixture capabilities</button>;
}
const pages = { student: LearnPage, instructor: TeachPage, staff: StaffPage };
async function mount(section: string[], space: keyof typeof pages = "student", role: Role = space === "staff" ? "admin" : space) {
  me.account.role = role;
  const controller = createSessionController({ client: createApiClient("http://127.0.0.1:18129") });
  await controller.bootstrap();
  const view = async (next: string[]) => <SessionProvider controller={controller}>{await pages[space]({ params: Promise.resolve({ section: next }) })}<RefreshCapabilities /></SessionProvider>;
  const mounted = render(await view(section));
  return { controller, navigate: async (next: string[]) => mounted.rerender(await view(next)) };
}

it.each(["student", "instructor", "staff"] as const)("mounts %s app chooser and current material details through the existing client", async space => {
  const { navigate } = await mount(["materials"], space);
  const card = within((await screen.findByRole("heading", { name: batch.title })).closest("article")!);
  const base = space === "student" ? "/learn" : space === "instructor" ? "/teach" : "/staff";
  expect(card.getByRole("link", { name: "Materials" })).toHaveAttribute("href", `${base}/materials/${batchId}`);
  await navigate(["materials", batchId]);
  expect(await screen.findByRole("heading", { name: material.title })).toBeVisible();
  expect(screen.getByText(/File uploads, downloads and material publishing are currently unavailable/)).toBeVisible();
  expect(requested).toContain(`/v1/batches/${batchId}/materials`);
  expect(requested.some(path => /uploads|download|publish/.test(path))).toBe(false);
});

it("mounts the assignment chooser and published assignment detail", async () => {
  const { navigate } = await mount(["assignments"]);
  const card = within((await screen.findByRole("heading", { name: batch.title })).closest("article")!);
  expect(card.getByRole("link", { name: "Assignments" })).toHaveAttribute("href", `/learn/assignments/${batchId}`);
  await navigate(["assignments", batchId]);
  expect(await screen.findByRole("heading", { name: assignment.title })).toBeVisible();
  expect(screen.getByText("Window: Open")).toBeVisible();
});

it.each([false, undefined])("holds assignments when the frozen assignments capability is %s", async available => {
  capabilities.assignments = available;
  await mount(["assignments", batchId]);
  expect(await screen.findByText("Assignments are not available yet.")).toBeVisible();
  expect(requested.some(path => path.includes("/batches/"))).toBe(false);
});

it("does not infer coursework availability from assignments alone", async () => {
  capabilities.coursework = false;
  await mount(["assignments"]);
  expect(await screen.findByText("Assignments are not available yet.")).toBeVisible();
  expect(requested).not.toContain("/v1/coursework/batches");
});

it.each([["materials", "bad-id"], ["materials", batchId, "extra"], ["assignments", "00000000-0000-0000-0000-000000000000"]].map(section => ({ section })))("rejects malformed app route $section before a private resource read", async ({ section }) => {
  await mount(section);
  expect(await screen.findByText("This coursework page is unavailable.")).toBeVisible();
  expect(requested.some(path => path.includes("/batches/"))).toBe(false);
});

it("keeps platform authority separate from the instructor coursework route", async () => {
  await mount(["materials", batchId], "instructor", "super_admin");
  expect(await screen.findByRole("heading", { name: "You do not have access to this workspace." })).toBeVisible();
  expect(requested.some(path => path.includes("/batches/"))).toBe(false);
});

it("does not fetch resources before an incomplete profile is resolved", async () => {
  me.account.profile_complete = false;
  await mount(["materials", batchId]);
  expect(requested.some(path => path.includes("/batches/"))).toBe(false);
  expect(screen.queryByRole("heading", { name: material.title })).toBeNull();
});

it.each([false, "error"] as const)("removes loaded private content after capability refresh becomes %s", async available => {
  await mount(["materials", batchId]);
  await screen.findByRole("heading", { name: material.title });
  if (available === "error") capabilityStatus = 503;
  else capabilities.coursework = false;
  fireEvent.click(screen.getByRole("button", { name: "Refresh fixture capabilities" }));
  if (available === false) await screen.findByText("Materials are not available yet.");
  else await screen.findByRole("button", { name: "Reload" });
  expect(screen.queryByRole("heading", { name: material.title })).toBeNull();
});

it("clears private content when the batch changes or the session ends", async () => {
  const { controller, navigate } = await mount(["materials", batchId]);
  await screen.findByRole("heading", { name: material.title });
  await navigate(["materials", otherBatchId]);
  expect(await screen.findByText("No materials are available for this batch.")).toBeVisible();
  expect(screen.queryByRole("heading", { name: material.title })).toBeNull();
  await navigate(["materials", batchId]);
  await screen.findByRole("heading", { name: material.title });
  act(() => controller.forget());
  expect(screen.queryByRole("heading", { name: material.title })).toBeNull();
});

it("renders an unavailable response without converting it to an empty batch", async () => {
  resourceStatus = 503;
  await mount(["materials", batchId]);
  expect(await screen.findByText("Current access to these materials could not be verified. Refresh to check access again.")).toBeVisible();
  expect(screen.queryByText("No materials are available for this batch.")).toBeNull();
});

it("keeps released material files held without requesting a download grant", async () => {
  materialRows = [{ ...material, files: [{ receipt_id: courseId, filename: "case.pdf", bytes: 1024, sha256: "a".repeat(64), state: "released" }] }];
  await mount(["materials", batchId]);
  await screen.findByRole("heading", { name: material.title });
  expect(screen.queryByRole("button", { name: /download/i })).toBeNull();
  expect(requested.some(path => path.includes("download"))).toBe(false);
});
