// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { LiveHosts } from "./live-hosts";
import { SessionProvider } from "./session-provider";
import { createSessionController } from "@/lib/session";
import { createApiClient } from "@/lib/api";
import { sessionFixture } from "../../tests/session-fixture";
const id = "11111111-1111-4111-8111-111111111111";
const operation = "22222222-2222-4222-8222-222222222222";
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});
async function setup(role: "admin" | "super_admin", pending = false) {
  const host = {
    id,
    account_id: id,
    label: "Licensed classroom owner",
    revision: 2,
    enabled: true,
    status: "unchecked",
    capacity: null,
    cloud_recording: null,
    recording_consent: null,
    storage_available: null,
    verified_at: null,
    last_operation_id: pending ? operation : null,
    operation_status: pending ? "pending" : "confirmed",
  };
  vi.stubGlobal(
    "fetch",
    async (url: URL) =>
      new Response(
        JSON.stringify({
          request_id: id,
          data:
            url.pathname === "/v1/me"
              ? sessionFixture(role)
              : url.pathname === "/v1/capabilities"
                ? {
                    authentication: true,
                    callbacks: true,
                    checkout: false,
                    scheduling: true,
                    schedule_changes: true,
                  }
                : host,
        }),
      ),
  );
  const controller = createSessionController({
    client: createApiClient("http://127.0.0.1:8080"),
  });
  await controller.bootstrap();
  render(
    <SessionProvider controller={controller}>
      <LiveHosts id={id} />
    </SessionProvider>,
  );
}
it("shows unknown capacity without substituting zero and keeps admin view-only", async () => {
  await setup("admin");
  await screen.findByRole("heading", { name: "Licensed classroom owner" });
  expect(screen.getByText("Capacity not verified")).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Save host" })).toBeNull();
  expect(screen.queryByRole("button", { name: "Record readiness" })).toBeNull();
});
it("holds every host write behind the restored pending operation", async () => {
  await setup("super_admin", true);
  await screen.findByText(`Request reference: ${operation}`);
  expect(
    screen.getByRole("button", { name: "Check original request" }),
  ).toBeTruthy();
  expect(
    screen.getByRole("button", { name: "Save host" }).closest("fieldset")
      ?.disabled,
  ).toBe(true);
  expect(
    screen.getByRole("button", { name: "Record readiness" }).closest("fieldset")
      ?.disabled,
  ).toBe(true);
});
