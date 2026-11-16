// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, expect, it, vi } from "vitest";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import { SessionProvider } from "./session-provider";
import { StaffList, StaffPermissions } from "./staff";
import { jsonReply, sessionFixture } from "../../tests/session-fixture";
import type { Role } from "@/lib/identity-contract";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});
const account = {
  id: "staff-2",
  name: "Local Colleague",
  email: "colleague@example.test",
  phone: "+919876543211",
  role: "admin",
  blocked: false,
  profile_complete: true,
  created_at: "2026-11-16T12:00:00Z",
  revision: 7,
};
const capabilities = {
  authentication: true,
  staff: true,
  purchases: false,
  instructor_roster: false,
  checkout: false,
  callbacks: true,
};
function renderStaff(
  role: Role,
  child: React.ReactNode,
  respond?: (url: URL, init: RequestInit) => Promise<Response>,
) {
  const requested: string[] = [];
  vi.stubGlobal("fetch", async (url: URL, init: RequestInit) => {
    requested.push(url.pathname);
    if (url.pathname === "/v1/me") return jsonReply(sessionFixture(role));
    if (url.pathname === "/v1/capabilities") return jsonReply(capabilities);
    if (respond) return respond(url, init);
    return jsonReply({ students: [account], next_cursor: null });
  });
  const controller = createSessionController({
    client: createApiClient("http://localhost:8080"),
  });
  render(<SessionProvider controller={controller}>{child}</SessionProvider>);
  return { controller, requested };
}
it("keeps admin contact lists view-only and reveals details only on request", async () => {
  renderStaff("admin", <StaffList kind="students" />);
  expect(await screen.findByText("Local Colleague")).toBeVisible();
  expect(screen.queryByText("colleague@example.test")).not.toBeInTheDocument();
  await userEvent.click(screen.getByRole("button", { name: /Show contact/ }));
  expect(screen.getByText("colleague@example.test")).toBeVisible();
  expect(
    screen.queryByRole("button", {
      name: /Manage access|Change role|Grant permission|Block account/,
    }),
  ).not.toBeInTheDocument();
});
it("does not request platform contacts for an instructor", async () => {
  const { requested } = renderStaff(
    "instructor",
    <StaffList kind="students" />,
  );
  expect(await screen.findByText(/You do not have access/)).toBeVisible();
  expect(requested).not.toContain("/v1/staff/students");
});
it("denies admin permission management without requesting target accounts", async () => {
  const { requested } = renderStaff("admin", <StaffPermissions />);
  expect(await screen.findByText(/You do not have access/)).toBeVisible();
  expect(requested).not.toContain("/v1/staff/accounts");
});
it("shows forbidden instead of claiming that a denied list is empty", async () => {
  renderStaff("admin", <StaffList kind="students" />, async () =>
    jsonReply({ code: "forbidden", message: "Denied" }, 403),
  );
  expect(await screen.findByRole("alert")).toHaveTextContent(
    /do not have permission/,
  );
  expect(screen.queryByText(/No students found/)).not.toBeInTheDocument();
});
it("drops a late staff response after logout", async () => {
  let resolveList: (response: Response) => void = () => {};
  const { controller, requested } = renderStaff(
    "admin",
    <StaffList kind="students" />,
    async (url) => {
      if (url.pathname === "/auth/logout")
        return jsonReply({ signed_out: true });
      return new Promise<Response>((resolve) => {
        resolveList = resolve;
      });
    },
  );
  await waitFor(() => expect(requested).toContain("/v1/staff/students"));
  await act(() => controller.logout());
  await act(async () =>
    resolveList(jsonReply({ students: [account], next_cursor: null })),
  );
  expect(screen.queryByText("Local Colleague")).not.toBeInTheDocument();
  expect(screen.getByText(/Sign in is required/)).toBeVisible();
});
it("allows a super admin to request only a delegable permission and treats 202 as pending", async () => {
  const mutations: { path: string; body: unknown; headers: Headers }[] = [];
  renderStaff("super_admin", <StaffPermissions />, async (url, init) => {
    if (init.method === "POST") {
      mutations.push({
        path: url.pathname,
        body: JSON.parse(String(init.body)),
        headers: new Headers(init.headers),
      });
      return jsonReply(
        { operation_id: "permission-op", status: "pending" },
        202,
      );
    }
    if (url.pathname.endsWith("/permissions"))
      return jsonReply({
        account_id: account.id,
        role: "admin",
        revision: 7,
        grants: [],
      });
    return jsonReply({ accounts: [account], next_cursor: null });
  });
  await userEvent.click(
    await screen.findByRole("button", {
      name: "Manage access for Local Colleague",
    }),
  );
  const action = await screen.findByLabelText("Permission action");
  expect(action).not.toHaveTextContent(
    /question\.moderate|permissions\.manage/,
  );
  await userEvent.selectOptions(action, "material.upload");
  await userEvent.selectOptions(
    screen.getByLabelText("Permission scope"),
    "batch",
  );
  await userEvent.type(screen.getByLabelText("Resource ID"), "batch-2");
  await userEvent.type(
    screen.getByLabelText("Reason for permission"),
    "Cover this assigned batch",
  );
  await userEvent.click(
    screen.getByRole("button", { name: "Grant permission" }),
  );
  expect(await screen.findByRole("status")).toHaveTextContent(
    /Pending confirmation/,
  );
  expect(mutations).toHaveLength(1);
  expect(mutations[0].body).toEqual({
    action: "material.upload",
    scope: { kind: "batch", id: "batch-2" },
    expected_revision: 7,
    reason: "Cover this assigned batch",
  });
  expect(mutations[0].headers.get("X-CSRF-Token")).toBe("test-csrf");
  expect(mutations[0].headers.get("Idempotency-Key")).toMatch(
    /^[a-f0-9-]{36}$/,
  );
  expect(
    screen.getByRole("button", { name: "Grant permission" }),
  ).toBeDisabled();
});
