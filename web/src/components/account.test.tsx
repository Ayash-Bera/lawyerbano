// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import { SessionProvider } from "./session-provider";
import { ManagedSignIn, ProfileForm, SessionGate } from "./account";
import { sessionFixture, jsonReply } from "../../tests/session-fixture";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});
function wrap(children: React.ReactNode) {
  const controller = createSessionController({
    client: createApiClient("http://localhost:8080"),
  });
  return render(
    <SessionProvider controller={controller}>{children}</SessionProvider>,
  );
}
it("shows unavailable authentication without a managed-login link", async () => {
  vi.stubGlobal("fetch", async (url: URL) =>
    url.pathname === "/v1/me"
      ? jsonReply(
          { code: "authentication_unavailable", message: "Unavailable" },
          503,
        )
      : jsonReply({ authentication: false, checkout: false, callbacks: true }),
  );
  wrap(<ManagedSignIn returnTo="//outside.example" />);
  expect(
    await screen.findByText(/Account access is not available yet/),
  ).toBeVisible();
  expect(
    screen.queryByRole("link", { name: "Continue to sign in" }),
  ).not.toBeInTheDocument();
});
it("uses a safe managed top-level login URL and shows an identity conflict without linking", async () => {
  vi.stubGlobal("fetch", async (url: URL) =>
    url.pathname === "/v1/me"
      ? jsonReply({ code: "authentication_required", message: "Sign in" }, 401)
      : jsonReply({ authentication: true, checkout: false, callbacks: true }),
  );
  wrap(<ManagedSignIn returnTo="//outside.example" error="account_conflict" />);
  expect(
    await screen.findByRole("link", { name: "Continue to sign in" }),
  ).toHaveAttribute(
    "href",
    "http://localhost:8080/auth/login?return_to=%2Faccount",
  );
  expect(screen.getByRole("alert")).toHaveTextContent(
    /original sign-in method/i,
  );
});
it("denies an instructor's platform staff view even if a permission payload names staff lists", async () => {
  const me = sessionFixture("instructor");
  me.permissions = [
    { action: "staff_lists.view", scope: { kind: "platform", id: "" } },
  ];
  vi.stubGlobal("fetch", async () => jsonReply(me));
  wrap(
    <SessionGate roles={["super_admin", "admin"]}>
      <p>Private contacts</p>
    </SessionGate>,
  );
  expect(
    await screen.findByText(/You do not have access to this workspace/),
  ).toBeVisible();
  expect(screen.queryByText("Private contacts")).not.toBeInTheDocument();
});
it("requires phone completion before showing learning content", async () => {
  const me = sessionFixture();
  me.account.profile_complete = false;
  me.account.phone = "";
  vi.stubGlobal("fetch", async () => jsonReply(me));
  wrap(
    <SessionGate>
      <p>Learning resources</p>
    </SessionGate>,
  );
  expect(
    await screen.findByRole("link", { name: "Complete your profile" }),
  ).toHaveAttribute("href", "/account/complete-profile");
  expect(screen.queryByText("Learning resources")).not.toBeInTheDocument();
});
it("keeps the selected batch through profile completion", async () => {
  const me = sessionFixture();
  me.account.profile_complete = false;
  const destination = "/checkout?batch=bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb";
  vi.stubGlobal("fetch", async () => jsonReply(me));
  wrap(
    <SessionGate returnTo={destination}>
      <p>Checkout</p>
    </SessionGate>,
  );
  expect(
    await screen.findByRole("link", { name: "Complete your profile" }),
  ).toHaveAttribute(
    "href",
    `/account/complete-profile?return_to=${encodeURIComponent(destination)}`,
  );
});
it("offers the validated purchase destination only after the profile is complete", async () => {
  let me = sessionFixture();
  me.account.profile_complete = false;
  const destination = "/orders/11111111-2222-3333-4444-555555555555";
  vi.stubGlobal("fetch", async (url: URL) => {
    if (url.pathname === "/v1/me/profile") {
      me = {
        ...me,
        account: { ...me.account, profile_complete: true, revision: 4 },
      };
    }
    return jsonReply(me);
  });
  wrap(<ProfileForm returnTo={destination} />);
  await screen.findByLabelText("Your name");
  expect(
    screen.queryByRole("link", { name: "Continue to your purchase" }),
  ).not.toBeInTheDocument();
  await userEvent.click(screen.getByRole("button", { name: "Save profile" }));
  expect(
    await screen.findByRole("link", { name: "Continue to your purchase" }),
  ).toHaveAttribute("href", destination);
});
it("rejects a nested profile continuation supplied to the profile form", async () => {
  vi.stubGlobal("fetch", async () => jsonReply(sessionFixture()));
  wrap(
    <ProfileForm returnTo="/account/complete-profile?return_to=%2Forders%2F11111111-2222-3333-4444-555555555555" />,
  );
  await screen.findByLabelText("Your name");
  expect(
    screen.queryByRole("link", { name: "Continue to your purchase" }),
  ).not.toBeInTheDocument();
});
it("submits a normalized phone with revision, CSRF and a UUID key, then uses the server's profile", async () => {
  const me = sessionFixture();
  me.account.profile_complete = false;
  me.account.phone = "";
  let sent:
    | { body: unknown; csrf: string | null; key: string | null }
    | undefined;
  vi.stubGlobal("fetch", async (url: URL, init: RequestInit) => {
    if (url.pathname === "/v1/me/profile") {
      sent = {
        body: JSON.parse(String(init.body)),
        csrf: new Headers(init.headers).get("X-CSRF-Token"),
        key: new Headers(init.headers).get("Idempotency-Key"),
      };
      return jsonReply({
        ...me,
        account: {
          ...me.account,
          phone: "+919876543211",
          profile_complete: true,
          revision: 4,
        },
      });
    }
    return jsonReply(me);
  });
  wrap(<ProfileForm />);
  await userEvent.type(
    await screen.findByLabelText("Phone number"),
    "98765 43211",
  );
  await userEvent.click(screen.getByRole("button", { name: "Save profile" }));
  expect(await screen.findByRole("status")).toHaveTextContent(/Profile saved/);
  expect(sent?.body).toEqual({
    name: "Local Test",
    phone: "9876543211",
    expected_revision: 3,
  });
  expect(sent?.csrf).toBe("test-csrf");
  expect(sent?.key).toMatch(
    /^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$/,
  );
  expect(screen.getByLabelText("Phone number")).toHaveValue("+919876543211");
});
it("keeps a pending profile receipt distinct from a saved profile", async () => {
  const me = sessionFixture();
  vi.stubGlobal("fetch", async (url: URL) =>
    url.pathname === "/v1/me/profile"
      ? jsonReply({ operation_id: "op-pending", status: "pending" }, 202)
      : url.pathname === "/v1/operations/op-pending"
        ? jsonReply({
            operation_id: "op-pending",
            status: "confirmed",
            account_id: me.account.id,
            revision: 3,
          })
        : jsonReply(me),
  );
  wrap(<ProfileForm />);
  await screen.findByLabelText("Phone number");
  await userEvent.click(screen.getByRole("button", { name: "Save profile" }));
  expect(await screen.findByRole("status")).toHaveTextContent(
    /Pending confirmation/,
  );
  expect(screen.queryByText(/Profile saved/)).not.toBeInTheDocument();
  await userEvent.click(
    screen.getByRole("button", { name: "Check confirmation" }),
  );
  expect(
    await screen.findByRole("button", { name: "Save profile" }),
  ).toBeEnabled();
});
