// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { LiveSchedule } from "./live-schedule";
import { SessionProvider } from "./session-provider";
import { createSessionController } from "@/lib/session";
import { createApiClient } from "@/lib/api";
import { sessionFixture } from "../../tests/session-fixture";
const id = "11111111-1111-4111-8111-111111111111";
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});
async function setup(
  role: "admin" | "super_admin" | "instructor",
  enabled = true,
) {
  const requested: string[] = [];
  vi.stubGlobal("fetch", async (url: URL) => {
    requested.push(url.pathname);
    const data =
      url.pathname === "/v1/me"
        ? sessionFixture(role)
        : url.pathname === "/v1/capabilities"
          ? {
              authentication: true,
              callbacks: true,
              checkout: false,
              scheduling: enabled,
              schedule_changes: enabled,
              live_classes: false,
            }
          : url.pathname.includes("hosts")
            ? { hosts: [], next_cursor: null }
            : url.pathname.includes("instructors")
              ? { instructors: [], next_cursor: null }
              : url.pathname.includes("courses")
                ? { courses: [], next_cursor: null }
                : { classes: [], next_cursor: null };
    return new Response(JSON.stringify({ request_id: id, data }));
  });
  const controller = createSessionController({
    client: createApiClient("http://127.0.0.1:8080"),
  });
  await controller.bootstrap();
  render(
    <SessionProvider controller={controller}>
      <LiveSchedule space={role === "instructor" ? "instructor" : "staff"} />
    </SessionProvider>,
  );
  return requested;
}
it("keeps admin schedule controls view-only", async () => {
  await setup("admin");
  await screen.findByText("No classes match this view.");
  expect(screen.queryByRole("button", { name: "Schedule class" })).toBeNull();
});
it("shows super admin creation only when schedule changes are enabled", async () => {
  await setup("super_admin");
  await screen.findByRole("button", { name: "Schedule class" });
});
it("uses only assigned class reads for instructors", async () => {
  const requested = await setup("instructor");
  await screen.findByText("No classes match this view.");
  expect(requested).toContain("/v1/classes");
  expect(requested.some((path) => path.startsWith("/v1/staff/"))).toBe(false);
});
it("shows unavailable without starting protected list reads", async () => {
  const requested = await setup("super_admin", false);
  await screen.findByText("Classes are not available yet.");
  await waitFor(() =>
    expect(requested.some((path) => path.includes("/classes"))).toBe(false),
  );
});

it("connects filter validation to the accessible form without requesting invalid dates", async () => {
  const requested = await setup("admin");
  await screen.findByText("No classes match this view.");
  const reads = requested.filter((path) => path.endsWith("/classes")).length;
  fireEvent.change(screen.getByLabelText("From (Asia/Kolkata)"), { target: { value: "2027-01-01T10:00" } });
  fireEvent.submit(screen.getByRole("form", { name: "Filter schedule" }));
  const alert = await screen.findByRole("alert");
  expect(alert.textContent).toContain("ordered date range");
  expect(screen.getByRole("form", { name: "Filter schedule" }).getAttribute("aria-describedby")).toBe(alert.id);
  expect(requested.filter((path) => path.endsWith("/classes"))).toHaveLength(reads);
});
