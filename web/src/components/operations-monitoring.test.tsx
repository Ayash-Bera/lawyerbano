// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import { z } from "zod";
import { createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import { createOperationsClient } from "@/lib/operations-client";
import { operationalSignals } from "@/lib/operations-contract";
import type { Role } from "@/lib/identity-contract";
import { sessionFixture, jsonReply } from "../../tests/session-fixture";
import { SessionProvider } from "./session-provider";
import { OperationsMonitoring } from "./operations-monitoring";

function snapshot() {
  const now = new Date().toISOString();
  return {
    checked_at: now, advisory_only: true, external_delivery: "not_configured",
    signals: operationalSignals.flatMap((signal) => (signal === "worker_heartbeat" ? ["main", "scanner", "transcode", "push"] : signal.startsWith("queue_") ? ["main"] : ["platform"]).map((component) => ({ signal, component, evidence: "missing", condition: "unknown", routing: "unconfigured" }))),
  };
}
async function setup(role: Role, read: () => Promise<unknown>) {
  vi.stubGlobal("fetch", async () => jsonReply(sessionFixture(role)));
  const controller = createSessionController({ client: createApiClient("http://127.0.0.1:8080") });
  await controller.bootstrap();
  const client = createOperationsClient({
    request: async <T,>(_path: string, schema: z.ZodType<T>) => schema.parse(await read()),
    mutation: () => { throw new Error("unexpected mutation"); },
  });
  render(<SessionProvider controller={controller}><OperationsMonitoring client={client} /></SessionProvider>);
  return controller;
}
afterEach(() => { cleanup(); vi.unstubAllGlobals(); vi.useRealTimers(); });

it("shows missing observations and delivery limits without a healthy claim", async () => {
  await setup("super_admin", async () => snapshot());
  expect(await screen.findByText("Main queue oldest age (seconds)")).toBeTruthy();
  expect(screen.getAllByText("missing")).toHaveLength(14);
  expect(screen.getAllByText("Unknown")).toHaveLength(14);
  expect(screen.queryByText(/below threshold/)).toBeNull();
  expect(screen.getByText(/Outbound alerts are not configured/)).toBeTruthy();
});

it("never reads monitoring for other roles", async () => {
  const read = vi.fn(async () => snapshot());
  await setup("admin", read);
  await waitFor(() => expect(screen.queryByText("Operational signals")).toBeNull());
  expect(read).not.toHaveBeenCalled();
});

it("discards a snapshot that already expired", async () => {
  const data = snapshot();
  data.checked_at = new Date(Date.now() - 31_000).toISOString();
  await setup("super_admin", async () => data);
  expect(await screen.findByText(/snapshot has expired/)).toBeTruthy();
  expect(screen.queryByRole("table")).toBeNull();
});

it("redacts transport errors", async () => {
  await setup("super_admin", async () => { throw new Error("raw-token contact@example.invalid provider-body"); });
  expect(await screen.findByRole("alert")).toBeTruthy();
  expect(document.body.textContent).not.toContain("raw-token");
  expect(document.body.textContent).not.toContain("contact@");
});

it("hides late operational responses after session removal", async () => {
  let release: (data: unknown) => void = () => {};
  const read = vi.fn(() => new Promise<unknown>((resolve) => { release = resolve; }));
  const controller = await setup("super_admin", read);
  await waitFor(() => expect(read).toHaveBeenCalledOnce());
  vi.stubGlobal("fetch", async () => new Response(JSON.stringify({ error: { code: "authentication_required", message: "Sign in." } }), { status: 401, headers: { "Content-Type": "application/json" } }));
  await act(async () => { await controller.bootstrap(); release(snapshot()); });
  expect(screen.queryByRole("table")).toBeNull();
  expect(screen.queryByText("Main queue oldest age (seconds)")).toBeNull();
});
