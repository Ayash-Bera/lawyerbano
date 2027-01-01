// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { ApiError, createApiClient } from "@/lib/api";
import { createCourseworkClient, type CourseworkClient, type CourseworkTransport } from "@/lib/coursework-api";
import type { z } from "zod";
import type { Material, Upload } from "@/lib/coursework-contract";
import type { Role } from "@/lib/identity-contract";
import { createSessionController } from "@/lib/session";
import { SessionProvider } from "./session-provider";
import { CourseworkMaterialsWorkspace } from "./coursework-materials";
import { jsonReply, sessionFixture } from "../../tests/session-fixture";

vi.mock("next/navigation", () => ({ usePathname: () => "/teach/materials" }));
beforeEach(() => { vi.spyOn(Date, "now").mockReturnValue(Date.parse("2026-06-01T00:00:00Z")); });
afterEach(() => { cleanup(); vi.restoreAllMocks(); vi.unstubAllGlobals(); });
const batch = "10000000-0000-4000-8000-000000000001";
const material = "10000000-0000-4000-8000-000000000002";
const uploadId = "10000000-0000-4000-8000-000000000003";
const receiptId = "10000000-0000-4000-8000-000000000004";
const draft: Material = { id: material, course_id: receiptId, batch_id: batch, revision: 1, title: "Property notes", description: "Read before class.", published: false, created_at: "2026-01-01T00:00:00Z", files: [] };
const pending: Upload = { id: uploadId, operation_id: uploadId, binding: { purpose: "material", owner_id: "test-account", batch_id: batch, material_id: material }, filename: "notes.txt", expected_bytes: 3, state: "uploading", revision: 2, expires_at: "2027-01-01T00:00:00Z", receipt: null, reason: "" };
function clientFixture() {
  return {
    assignments: vi.fn<CourseworkClient["assignments"]>(),
    assignment: vi.fn<CourseworkClient["assignment"]>(),
    createAssignment: vi.fn<CourseworkClient["createAssignment"]>(),
    editAssignment: vi.fn<CourseworkClient["editAssignment"]>(),
    publishAssignment: vi.fn<CourseworkClient["publishAssignment"]>(),
    reopenAssignment: vi.fn<CourseworkClient["reopenAssignment"]>(),
    assignmentOperation: vi.fn<CourseworkClient["assignmentOperation"]>(),
    batches: vi.fn<CourseworkClient["batches"]>(),
    materials: vi.fn<CourseworkClient["materials"]>(async () => ({ materials: [draft], next_cursor: null })),
    material: vi.fn<CourseworkClient["material"]>(async () => draft),
    createMaterial: vi.fn<CourseworkClient["createMaterial"]>(async (_batch, _input, key) => ({ operation_id: key, status: "confirmed", batch_id: batch, material_id: material, revision: 1 })),
    editMaterial: vi.fn<CourseworkClient["editMaterial"]>(),
    publishMaterial: vi.fn<CourseworkClient["publishMaterial"]>(),
    removeMaterial: vi.fn<CourseworkClient["removeMaterial"]>(async (_id, revision, key) => ({ operation_id: key, status: "confirmed", batch_id: batch, material_id: material, revision: revision + 1 })),
    operation: vi.fn<CourseworkClient["operation"]>(),
    createUpload: vi.fn<CourseworkClient["createUpload"]>(async () => pending),
    upload: vi.fn<CourseworkClient["upload"]>(async () => pending),
    uploads: vi.fn<CourseworkClient["uploads"]>(async () => ({ uploads: [], next_cursor: null })),
    part: vi.fn<CourseworkClient["part"]>(async (_id, _revision, number) => ({ number, bytes: 3, url: "https://staging.test/part", headers: {}, expires_at: "2027-01-01T00:00:00Z" })),
    uploadPart: vi.fn<CourseworkClient["uploadPart"]>(async (part, bytes) => ({ number: part.number, bytes: bytes.size, etag: `part-${part.number}` })),
    completeUpload: vi.fn<CourseworkClient["completeUpload"]>(async () => ({ ...pending, state: "finalizing", revision: 3 })),
    downloadGrant: vi.fn<CourseworkClient["downloadGrant"]>(async () => ({ receipt_id: receiptId, expires_at: new Date(Date.now() + 60000).toISOString(), url: `https://files.test/v1/downloads/${"a".repeat(43)}` })),
  };
}
async function setup(role: Role, client: CourseworkClient = clientFixture(), enabled = true) {
  vi.stubGlobal("fetch", vi.fn(async (url: URL) => {
    if (url.pathname !== "/v1/me") throw new Error("unexpected shared API request");
    return jsonReply(sessionFixture(role));
  }));
  const controller = createSessionController({ client: createApiClient("http://127.0.0.1:8080") });
  await controller.bootstrap();
  const space = role === "student" ? "student" : role === "instructor" ? "instructor" : "staff";
  render(<SessionProvider controller={controller}><CourseworkMaterialsWorkspace space={space} client={client} batchId={batch} availability={enabled ? { upload: true, download: true, publish: true } : undefined} /></SessionProvider>);
  await screen.findByRole("heading", { name: "Materials" });
  return { client, controller };
}
it("creates a batch draft before exposing upload and retries an uncertain create with the original intent", async () => {
  const client = clientFixture();
  client.materials.mockResolvedValue({ materials: [], next_cursor: null });
  client.createMaterial.mockRejectedValueOnce(new ApiError("unreachable", 0));
  await setup("instructor", client);
  expect(screen.queryByLabelText("Add file")).toBeNull();
  await userEvent.type(await screen.findByLabelText("Material title"), "Property notes");
  await userEvent.type(screen.getByLabelText("Description"), "Read before class.");
  await userEvent.click(screen.getByRole("button", { name: "Create draft" }));
  await screen.findByRole("alert");
  expect(screen.queryByLabelText("Add file")).toBeNull();
  expect(screen.getByLabelText("Material title")).toBeDisabled();
  await userEvent.click(screen.getByRole("button", { name: "Retry draft creation" }));
  await screen.findByLabelText("Add file");
  expect(client.createMaterial).toHaveBeenCalledTimes(2);
  expect(client.createMaterial.mock.calls[1]).toEqual(client.createMaterial.mock.calls[0]);
  expect(client.createMaterial.mock.calls[0]).toEqual([batch, { title: "Property notes", description: "Read before class.", expected_revision: 0 }, expect.any(String), "test-csrf"]);
  expect(client.createUpload).not.toHaveBeenCalled();
});
it("transfers bounded parts and keeps a held inspection unavailable for publication", async () => {
  const client = clientFixture();
  const size = 8 * 1024 * 1024 + 3;
  const current = { ...pending, expected_bytes: size };
  client.uploads.mockResolvedValue({ uploads: [current], next_cursor: null });
  client.part.mockImplementation(async (_id, _revision, number) => ({ number, bytes: number === 1 ? 8 * 1024 * 1024 : 3, url: "https://staging.test/part", headers: {}, expires_at: "2027-01-01T00:00:00Z" }));
  client.upload.mockResolvedValue(current);
  const held: Upload = { ...current, revision: 4, state: "inspection_required", reason: "format_unsupported", receipt: { id: receiptId, upload_id: uploadId, binding: current.binding, object: { sha256: "a".repeat(64), bytes: size }, received_at: "2026-01-01T00:00:00Z" } };
  client.completeUpload.mockImplementation(async () => {
    client.uploads.mockResolvedValue({ uploads: [held], next_cursor: null });
    client.upload.mockResolvedValue(held);
    return { ...current, state: "finalizing", revision: 3 };
  });
  await setup("instructor", client);
  await userEvent.click(await screen.findByRole("button", { name: "Open Property notes" }));
  await userEvent.upload(await screen.findByLabelText("Choose file for notes.txt"), new File([new Uint8Array(size)], "notes.txt"));
  await userEvent.click(screen.getByRole("button", { name: "Upload notes.txt" }));
  await screen.findByText("Inspection required");
  expect(client.uploadPart.mock.calls.map(([, bytes]) => bytes.size)).toEqual([8 * 1024 * 1024, 3]);
  expect(client.completeUpload.mock.calls[0]).toEqual([uploadId, 2, [{ number: 1, bytes: 8 * 1024 * 1024, etag: "part-1" }, { number: 2, bytes: 3, etag: "part-2" }], expect.any(String), "test-csrf"]);
  expect(screen.getByRole("button", { name: "Publish selected files" })).toBeDisabled();
  expect(client.publishMaterial).not.toHaveBeenCalled();
});
it("offers released learner downloads without staff controls and clears content on access loss", async () => {
  const client = clientFixture();
  const published = { ...draft, published: true, revision: 2, description: "<script>untrusted</script>", files: [{ receipt_id: receiptId, filename: "page.html", bytes: 3, sha256: "a".repeat(64), state: "released" as const }] };
  client.materials.mockResolvedValue({ materials: [published], next_cursor: null });
  const { controller } = await setup("student", client);
  await screen.findByText("<script>untrusted</script>");
  expect(document.querySelector("script")).toBeNull();
  expect(screen.queryByRole("button", { name: "Create draft" })).toBeNull();
  expect(screen.queryByRole("button", { name: "Remove material" })).toBeNull();
  await userEvent.click(screen.getByRole("button", { name: "Prepare download for page.html" }));
  const link = await screen.findByRole("link", { name: "Download page.html" });
  expect(link).toHaveAttribute("href", `https://files.test/v1/downloads/${"a".repeat(43)}`);
  expect(link).toHaveAttribute("rel", "noopener noreferrer");
  expect(client.downloadGrant.mock.calls[0]).toEqual([receiptId, 2, expect.any(String), "test-csrf"]);
  client.materials.mockRejectedValueOnce(new ApiError("forbidden", 403));
  await userEvent.click(screen.getByRole("button", { name: "Refresh materials" }));
  await screen.findByRole("alert");
  expect(screen.queryByText("Property notes")).toBeNull();
  expect(screen.queryByRole("link", { name: "Download page.html" })).toBeNull();
  act(() => controller.forget());
  expect(screen.queryByRole("button", { name: "Create draft" })).toBeNull();
});
it("keeps transfers unavailable until integration supplies actual workflow readiness", async () => {
  const { client } = await setup("instructor", clientFixture(), false);
  await userEvent.click(await screen.findByRole("button", { name: "Open Property notes" }));
  await screen.findByText("File uploads are currently unavailable.");
  expect(screen.queryByLabelText("Add file")).toBeNull();
  await waitFor(() => expect(client.uploads).not.toHaveBeenCalled());
});
it("allows correcting a definitively rejected draft without replaying its invalid intent", async () => {
  const client = clientFixture();
  client.createMaterial.mockRejectedValueOnce(new ApiError("validation", 422));
  await setup("instructor", client);
  await userEvent.type(await screen.findByLabelText("Material title"), "Bad title");
  await userEvent.click(screen.getByRole("button", { name: "Create draft" }));
  await screen.findByRole("alert");
  expect(screen.getByLabelText("Material title")).toBeEnabled();
  await userEvent.clear(screen.getByLabelText("Material title"));
  await userEvent.type(screen.getByLabelText("Material title"), "Property notes");
  await userEvent.click(screen.getByRole("button", { name: "Create draft" }));
  await screen.findByLabelText("Add file");
  expect(client.createMaterial.mock.calls[1][1].title).toBe("Property notes");
  expect(client.createMaterial.mock.calls[1][2]).not.toBe(client.createMaterial.mock.calls[0][2]);
});
it("retries uncertain completion with the original manifest without retransferring acknowledged parts", async () => {
  const client = clientFixture();
  client.uploads.mockResolvedValue({ uploads: [pending], next_cursor: null });
  client.completeUpload.mockRejectedValueOnce(new ApiError("unreachable", 0));
  client.completeUpload.mockImplementationOnce(async () => {
    const finalizing = { ...pending, state: "finalizing" as const, revision: 3 };
    client.uploads.mockResolvedValue({ uploads: [finalizing], next_cursor: null });
    return finalizing;
  });
  await setup("instructor", client);
  await userEvent.click(await screen.findByRole("button", { name: "Open Property notes" }));
  await userEvent.upload(await screen.findByLabelText("Choose file for notes.txt"), new File(["abc"], "notes.txt"));
  await userEvent.click(screen.getByRole("button", { name: "Upload notes.txt" }));
  await screen.findByRole("alert");
  await userEvent.click(screen.getByRole("button", { name: "Retry notes.txt" }));
  await screen.findByText("Verifying received bytes");
  expect(client.uploadPart).toHaveBeenCalledTimes(1);
  expect(client.completeUpload.mock.calls[1]).toEqual(client.completeUpload.mock.calls[0]);
});
it("refuses a signed part with a length that differs from the selected upload", async () => {
  const client = clientFixture();
  client.uploads.mockResolvedValue({ uploads: [pending], next_cursor: null });
  client.part.mockResolvedValue({ number: 1, bytes: 2, url: "https://staging.test/part", headers: {}, expires_at: "2027-01-01T00:00:00Z" });
  await setup("instructor", client);
  await userEvent.click(await screen.findByRole("button", { name: "Open Property notes" }));
  await userEvent.upload(await screen.findByLabelText("Choose file for notes.txt"), new File(["abc"], "notes.txt"));
  await userEvent.click(screen.getByRole("button", { name: "Upload notes.txt" }));
  await screen.findByRole("alert");
  expect(client.uploadPart).not.toHaveBeenCalled();
  expect(client.completeUpload).not.toHaveBeenCalled();
});
it("publishes only the explicit inspected receipt selection at the current draft revision", async () => {
  const client = clientFixture();
  const released: Upload = { ...pending, state: "released", revision: 4, receipt: { id: receiptId, upload_id: uploadId, binding: pending.binding, object: { sha256: "a".repeat(64), bytes: 3 }, received_at: "2026-01-01T00:00:00Z" } };
  client.uploads.mockResolvedValue({ uploads: [released], next_cursor: null });
  client.publishMaterial.mockImplementation(async (_id, _revision, _receipts, key) => {
    client.material.mockResolvedValue({ ...draft, published: true, revision: 2 });
    return { operation_id: key, status: "confirmed", batch_id: batch, material_id: material, revision: 2 };
  });
  await setup("instructor", client);
  await userEvent.click(await screen.findByRole("button", { name: "Open Property notes" }));
  await userEvent.click(await screen.findByRole("checkbox", { name: "notes.txt" }));
  await userEvent.click(screen.getByRole("button", { name: "Publish selected files" }));
  await screen.findByText("Published · Revision 2");
  expect(client.publishMaterial.mock.calls[0]).toEqual([material, 1, [receiptId], expect.any(String), "test-csrf"]);
});
it("aborts an active binary transfer on sign out without completing its manifest", async () => {
  const client = clientFixture();
  client.uploads.mockResolvedValue({ uploads: [pending], next_cursor: null });
  let transferSignal: AbortSignal | undefined;
  client.uploadPart.mockImplementation((_part, _bytes, signal) => new Promise((_resolve, reject) => {
    transferSignal = signal;
    signal?.addEventListener("abort", () => reject(new Error("aborted")), { once: true });
  }));
  const { controller } = await setup("instructor", client);
  await userEvent.click(await screen.findByRole("button", { name: "Open Property notes" }));
  await userEvent.upload(await screen.findByLabelText("Choose file for notes.txt"), new File(["abc"], "notes.txt"));
  await userEvent.click(screen.getByRole("button", { name: "Upload notes.txt" }));
  await waitFor(() => expect(transferSignal).toBeDefined());
  act(() => controller.forget());
  await waitFor(() => expect(transferSignal?.aborted).toBe(true));
  expect(client.completeUpload).not.toHaveBeenCalled();
  expect(screen.queryByText("Property notes")).toBeNull();
});
it("allows a corrected file choice after upload preparation is definitively rejected", async () => {
  const client = clientFixture();
  client.createUpload.mockRejectedValueOnce(new ApiError("validation", 422));
  await setup("instructor", client);
  await userEvent.click(await screen.findByRole("button", { name: "Open Property notes" }));
  await userEvent.upload(await screen.findByLabelText("Add file"), new File(["abc"], "notes.txt"));
  await userEvent.click(screen.getByRole("button", { name: "Prepare upload" }));
  await screen.findByRole("alert");
  expect(screen.getByLabelText("Add file")).toBeEnabled();
});
it("starts a fresh grant authorization after the previous grant is definitively expired or consumed", async () => {
  const client = clientFixture();
  client.materials.mockResolvedValue({ materials: [{ ...draft, published: true, revision: 2, files: [{ receipt_id: receiptId, filename: "notes.txt", bytes: 3, sha256: "a".repeat(64), state: "released" }] }], next_cursor: null });
  client.downloadGrant.mockRejectedValueOnce(new ApiError("operation_conflict", 409));
  await setup("student", client);
  await userEvent.click(await screen.findByRole("button", { name: "Prepare download for notes.txt" }));
  await screen.findByRole("alert");
  await userEvent.click(screen.getByRole("button", { name: "Prepare download for notes.txt" }));
  await screen.findByRole("link", { name: "Download notes.txt" });
  expect(client.downloadGrant.mock.calls[1][2]).not.toBe(client.downloadGrant.mock.calls[0][2]);
});

it("retries uncertain removal with the original revision and clears the removed editor", async () => {
  const client = clientFixture();
  client.removeMaterial.mockRejectedValueOnce(new ApiError("unreachable", 0));
  client.removeMaterial.mockImplementationOnce(async (_id, revision, key) => {
    client.materials.mockResolvedValue({ materials: [], next_cursor: null });
    return { operation_id: key, status: "confirmed", batch_id: batch, material_id: material, revision: revision + 1 };
  });
  await setup("instructor", client);
  await userEvent.click(await screen.findByRole("button", { name: "Open Property notes" }));
  await userEvent.click(await screen.findByRole("button", { name: "Remove material" }));
  expect(screen.queryByLabelText("Add file")).toBeNull();
  await userEvent.click(screen.getByRole("button", { name: "Confirm removal" }));
  await screen.findByRole("alert");
  expect(screen.queryByRole("button", { name: "Keep material" })).toBeNull();
  await userEvent.click(screen.getByRole("button", { name: "Retry removal" }));
  await screen.findByText("No materials are available for this batch.");
  expect(screen.queryByRole("heading", { name: "Remove material" })).toBeNull();
  expect(client.removeMaterial.mock.calls[1]).toEqual(client.removeMaterial.mock.calls[0]);
  expect(client.removeMaterial.mock.calls[0]).toEqual([material, 1, expect.any(String), "test-csrf"]);
});
it("reloads a changed material before accepting a new removal intent", async () => {
  const client = clientFixture();
  client.removeMaterial.mockRejectedValueOnce(new ApiError("operation_conflict", 409));
  await setup("instructor", client);
  await userEvent.click(await screen.findByRole("button", { name: "Open Property notes" }));
  await userEvent.click(await screen.findByRole("button", { name: "Remove material" }));
  await userEvent.click(screen.getByRole("button", { name: "Confirm removal" }));
  await screen.findByRole("alert");
  expect(screen.queryByRole("button", { name: "Retry removal" })).toBeNull();
  client.material.mockResolvedValue({ ...draft, revision: 2 });
  await userEvent.click(screen.getByRole("button", { name: "Reload material" }));
  await screen.findByText("Draft · Revision 2");
  await userEvent.click(screen.getByRole("button", { name: "Remove material" }));
  await userEvent.click(screen.getByRole("button", { name: "Confirm removal" }));
  await waitFor(() => expect(client.removeMaterial).toHaveBeenCalledTimes(2));
  expect(client.removeMaterial.mock.calls[1][1]).toBe(2);
  expect(client.removeMaterial.mock.calls[1][2]).not.toBe(client.removeMaterial.mock.calls[0][2]);
});
it("clears material content when removal loses current authority", async () => {
  const client = clientFixture();
  client.removeMaterial.mockRejectedValueOnce(new ApiError("forbidden", 403));
  await setup("instructor", client);
  await userEvent.click(await screen.findByRole("button", { name: "Open Property notes" }));
  await userEvent.click(await screen.findByRole("button", { name: "Remove material" }));
  await userEvent.click(screen.getByRole("button", { name: "Confirm removal" }));
  await screen.findByText("Current access to these materials could not be verified. Refresh to check access again.");
  expect(screen.queryByText("Property notes")).toBeNull();
  expect(screen.queryByRole("button", { name: "Retry removal" })).toBeNull();
});

function realUploadClient(firstFailure?: "network" | "response") {
  const calls: { key: string; input: { filename: string; bytes: number; expected_revision: number } }[] = [];
  let uploads: Upload[] = [];
  const transport: CourseworkTransport = {
    async request<T>(path: string, schema: z.ZodType<T>) {
      if (path.includes("/uploads?")) return schema.parse({ uploads, next_cursor: null });
      if (path.startsWith("/v1/batches/")) return schema.parse({ materials: [draft], next_cursor: null });
      if (path === `/v1/materials/${material}`) return schema.parse(draft);
      throw new Error("unexpected read");
    },
    async requestWithStatus<T>(_path: string, schema: z.ZodType<T>, init?: RequestInit) {
      const input = JSON.parse(String(init?.body));
      const key = new Headers(init?.headers).get("Idempotency-Key")!;
      calls.push({ key, input });
      if (calls.length === 1 && firstFailure === "network") throw new ApiError("unreachable", 0);
      if (calls.length === 1 && firstFailure === "response") return { data: schema.parse({ accepted: true }), status: 202 };
      const upload = { ...pending, id: key, operation_id: key, filename: input.filename, expected_bytes: input.bytes, binding: { ...pending.binding, owner_id: receiptId } };
      uploads = [upload];
      return { data: schema.parse(upload), status: 202 };
    },
    mutation: (method, csrf, body, key) => ({ method, headers: { "X-CSRF-Token": csrf, "Idempotency-Key": key ?? "" }, body: JSON.stringify(body) }),
    error: (code, status) => new ApiError(code, status ?? 0),
  };
  return { client: createCourseworkClient(transport, { uploadOrigins: [], transferTimeoutMs: 3000 }), calls };
}

it.each(["bad\\name.txt", "bad\nname.txt"])("corrects local filename %j without sending or freezing an upload intent", async filename => {
  const { client, calls } = realUploadClient();
  await setup("instructor", client);
  await userEvent.click(await screen.findByRole("button", { name: "Open Property notes" }));
  await userEvent.upload(await screen.findByLabelText("Add file"), new File(["abc"], filename));
  await userEvent.click(screen.getByRole("button", { name: "Prepare upload" }));
  await screen.findByRole("alert");
  expect(calls).toHaveLength(0);
  expect(screen.getByLabelText("Add file")).toBeEnabled();
  await userEvent.upload(screen.getByLabelText("Add file"), new File(["abc"], "notes.txt"));
  await userEvent.click(screen.getByRole("button", { name: "Prepare upload" }));
  await screen.findByText("Ready to transfer");
  expect(calls).toHaveLength(1);
  expect(calls[0].input).toEqual({ expected_revision: 1, filename: "notes.txt", bytes: 3 });
});

it.each(["network", "response"] as const)("retains the original upload intent after an uncertain %s outcome", async failure => {
  const { client, calls } = realUploadClient(failure);
  await setup("instructor", client);
  await userEvent.click(await screen.findByRole("button", { name: "Open Property notes" }));
  await userEvent.upload(await screen.findByLabelText("Add file"), new File(["abc"], "notes.txt"));
  await userEvent.click(screen.getByRole("button", { name: "Prepare upload" }));
  await screen.findByRole("alert");
  expect(screen.getByLabelText("Add file")).toBeDisabled();
  await userEvent.click(screen.getByRole("button", { name: "Retry upload preparation" }));
  await screen.findByText("Ready to transfer");
  expect(calls).toHaveLength(2);
  expect(calls[1]).toEqual(calls[0]);
});

it("retries the exact failed material detail read without replaying a mutation", async () => {
  const client = clientFixture();
  client.material.mockRejectedValueOnce(new ApiError("unavailable", 503));
  await setup("instructor", client);
  await userEvent.click(await screen.findByRole("button", { name: "Open Property notes" }));
  await screen.findByRole("alert");
  expect(client.material).toHaveBeenCalledTimes(1);
  await userEvent.click(screen.getByRole("button", { name: "Retry material details" }));
  await screen.findByLabelText("Add file");
  expect(client.material).toHaveBeenCalledTimes(2);
  expect(client.material.mock.calls[1]).toEqual([material]);
  expect(client.createMaterial).not.toHaveBeenCalled();
  expect(client.editMaterial).not.toHaveBeenCalled();
  expect(client.createUpload).not.toHaveBeenCalled();
});

it("hides the editor when a retried detail read loses access", async () => {
  const client = clientFixture();
  client.material.mockRejectedValueOnce(new ApiError("unavailable", 503)).mockRejectedValueOnce(new ApiError("forbidden", 403));
  await setup("instructor", client);
  await userEvent.click(await screen.findByRole("button", { name: "Open Property notes" }));
  await userEvent.click(await screen.findByRole("button", { name: "Retry material details" }));
  await screen.findByText("Current access to these materials could not be verified. Refresh to check access again.");
  expect(screen.queryByLabelText("Add file")).toBeNull();
  expect(screen.queryByText("Property notes")).toBeNull();
  expect(client.material).toHaveBeenCalledTimes(2);
  expect(client.createUpload).not.toHaveBeenCalled();
});

it.each(["quarantined", "scanning", "blocked", "inspection_required", "scan_error"] as const)("does not reuse a cached released receipt when its current scan is %s", async state => {
  const client = clientFixture();
  client.material.mockResolvedValue({ ...draft, files: [{ receipt_id: receiptId, filename: "notes.txt", bytes: 3, sha256: "a".repeat(64), state: "released" }] });
  client.uploads.mockResolvedValue({ uploads: [{ ...pending, state, receipt: { id: receiptId, upload_id: uploadId, binding: pending.binding, object: { sha256: "a".repeat(64), bytes: 3 }, received_at: "2026-01-01T00:00:00Z" } }], next_cursor: null });
  await setup("instructor", client);
  await userEvent.click(await screen.findByRole("button", { name: "Open Property notes" }));
  await screen.findByText("No inspected files are ready for publication.");
  expect(screen.queryByRole("checkbox", { name: "notes.txt" })).toBeNull();
  expect(screen.getByRole("button", { name: "Publish selected files" })).toBeDisabled();
  expect(client.publishMaterial).not.toHaveBeenCalled();
});

it("does not offer publication for a released upload without a receipt", async () => {
  const client = clientFixture();
  client.uploads.mockResolvedValue({ uploads: [{ ...pending, state: "released", receipt: null }], next_cursor: null });
  await setup("instructor", client);
  await userEvent.click(await screen.findByRole("button", { name: "Open Property notes" }));
  await screen.findByText("No inspected files are ready for publication.");
  expect(screen.getByRole("button", { name: "Publish selected files" })).toBeDisabled();
  expect(client.publishMaterial).not.toHaveBeenCalled();
});
