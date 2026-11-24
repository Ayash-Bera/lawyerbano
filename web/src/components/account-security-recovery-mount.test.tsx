// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import type { ReactNode } from "react";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import { jsonReply, sessionFixture } from "../../tests/session-fixture";
import { AccountOverview, ManagedSignIn, SessionGate } from "./account";
import { SessionProvider } from "./session-provider";

const origin = "https://api.example";
const initialURL = window.location.href;

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  window.history.replaceState(null, "", initialURL);
});

function mount(
  children: ReactNode,
  options: {
    me?: ReturnType<typeof sessionFixture>;
    status?: number;
    code?: string;
    authentication?: boolean;
    apiOrigin?: string;
  } = {},
) {
  const me = options.me ?? sessionFixture();
  const requests: { path: string; method: string }[] = [];
  vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input));
    requests.push({ path: url.pathname, method: init?.method ?? "GET" });
    if (url.pathname === "/v1/me") {
      return options.status
        ? jsonReply({ code: options.code ?? "authentication_required", message: "Unavailable" }, options.status)
        : jsonReply(me);
    }
    if (url.pathname === "/v1/capabilities") {
      return jsonReply({ authentication: options.authentication ?? true, managed_security: true, checkout: false, callbacks: true });
    }
    throw new Error("Unexpected account recovery request");
  });
  const controller = createSessionController({
    client: createApiClient(options.apiOrigin ?? origin),
  });
  render(<SessionProvider controller={controller}>{children}</SessionProvider>);
  return { controller, requests };
}

async function secureLink() {
  const link = await screen.findByRole("link", { name: "Continue to secure sign-in" });
  expect(link).toHaveAttribute("href", `${origin}/auth/security`);
  expect(link).not.toHaveAttribute("target");
  expect(link).not.toHaveAttribute("download");
  return link;
}

async function prerequisiteLink() {
  const link = await screen.findByRole("link", { name: "Sign in for account security" });
  expect(link).toHaveAttribute("href", `${origin}/auth/login?return_to=%2Faccount%2Fsecurity`);
  expect(screen.queryByRole("link", { name: "Continue to secure sign-in" })).not.toBeInTheDocument();
  expect(screen.getByText(/Sign in first to return to account security/)).toBeVisible();
  return link;
}

it("mounts the direct security entry for an authenticated account", async () => {
  const { requests } = mount(<AccountOverview security />);
  await secureLink();
  expect(screen.getByText(/Forgot password/)).toBeVisible();
  expect(screen.getByText(/Google/)).toBeVisible();
  expect(document.querySelector('input[type="password"]')).toBeNull();
  expect(requests.every((request) => request.method === "GET")).toBe(true);
});

it("keeps recovery available while profile and email completion remain required", async () => {
  const me = sessionFixture();
  me.account.profile_complete = false;
  me.account.phone = "";
  me.account.email_verified = false;
  mount(<AccountOverview security />, { me });
  await secureLink();
  expect(screen.getByText(/Required to complete your profile/)).toBeVisible();
  expect(screen.getByText("Confirmation required")).toBeVisible();
  expect(screen.getByText(/Profile completion is still required/)).toBeVisible();
});

it("requires ordinary sign-in when signed out without exposing account details", async () => {
  mount(<AccountOverview security />, { status: 401 });
  await prerequisiteLink();
  expect(screen.queryByText("local@example.test")).not.toBeInTheDocument();
  expect(screen.queryByText("+919876543210")).not.toBeInTheDocument();
});

it("keeps the security entry visible through the authenticated login shortcut", async () => {
  mount(<ManagedSignIn returnTo="/account/security" />);
  await secureLink();
});

it("explains hosted recovery from signed-out login", async () => {
  mount(<ManagedSignIn returnTo="//outside.example" />, { status: 401 });
  await prerequisiteLink();
  expect(screen.getByRole("link", { name: "Continue to sign in" })).toHaveAttribute(
    "href", `${origin}/auth/login?return_to=%2Faccount`,
  );
  expect(screen.getByText(/Forgot password/)).toBeVisible();
  expect(screen.getByText(/Google/)).toBeVisible();
});

it("offers explicit reauthentication after an expired session on login", async () => {
  window.history.replaceState(null, "", "/login");
  mount(<ManagedSignIn returnTo="/account/security" error="reauthentication_required" />, {
    status: 401, code: "session_expired",
  });
  await prerequisiteLink();
  expect(screen.getByRole("alert")).toHaveTextContent(/Your session needs a fresh sign-in/);
});

it("keeps the email gate closed after a local account refresh", async () => {
  const me = sessionFixture();
  me.account.email_verified = false;
  const { controller, requests } = mount(
    <SessionGate><p>Protected learning content</p></SessionGate>, { me },
  );
  await secureLink();
  expect(screen.queryByText("Protected learning content")).not.toBeInTheDocument();
  await act(() => controller.bootstrap());
  expect(screen.getByText("Email confirmation is required.")).toBeVisible();
  expect(screen.queryByText("Protected learning content")).not.toBeInTheDocument();
  expect(requests.every((request) => request.method === "GET")).toBe(true);
});

it("does not infer verification from return query text", async () => {
  window.history.replaceState(null, "", "/account/security?success=true&email_verified=true");
  const me = sessionFixture();
  me.account.email_verified = false;
  mount(<AccountOverview security />, { me });
  await secureLink();
  expect(screen.getByText("Confirmation required")).toBeVisible();
  expect(screen.getByText(/use the confirmation link/)).toBeVisible();
});

it("preserves the required phone gate for protected content", async () => {
  const me = sessionFixture();
  me.account.profile_complete = false;
  me.account.phone = "";
  mount(<SessionGate><p>Protected learning content</p></SessionGate>, { me });
  expect(await screen.findByRole("link", { name: "Complete your profile" })).toHaveAttribute(
    "href", "/account/complete-profile",
  );
  expect(screen.queryByText("Protected learning content")).not.toBeInTheDocument();
});

for (const entry of [
  { name: "unavailable", status: 503, code: "identity_unavailable" },
  { name: "forbidden", status: 403, code: "forbidden" },
]) {
  it(`mounts unavailable recovery without a hosted action for ${entry.name}`, async () => {
    const { controller } = mount(<AccountOverview security />, entry);
    await waitFor(() => expect(controller.getSnapshot().status).toBe("unavailable"));
    expect(await screen.findByRole("heading", { name: "Password and email confirmation" })).toBeVisible();
    expect(screen.queryByRole("link", { name: "Continue to secure sign-in" })).not.toBeInTheDocument();
    expect(screen.queryByText("local@example.test")).not.toBeInTheDocument();
  });
}

it("withholds the hosted action when authentication is unavailable", async () => {
  mount(<AccountOverview security />, { authentication: false });
  expect(await screen.findByRole("heading", { name: "Password and email confirmation" })).toBeVisible();
  expect(await screen.findByText("Secure sign-in is temporarily unavailable. Try again later.")).toBeVisible();
  expect(screen.queryByRole("link", { name: "Continue to secure sign-in" })).not.toBeInTheDocument();
});

it("withholds the hosted action when the central API origin is missing", async () => {
  const { controller, requests } = mount(<AccountOverview security />, { apiOrigin: "" });
  await waitFor(() => expect(controller.getSnapshot().status).toBe("unavailable"));
  expect(await screen.findByRole("heading", { name: "Password and email confirmation" })).toBeVisible();
  expect(screen.queryByRole("link", { name: "Continue to secure sign-in" })).not.toBeInTheDocument();
  expect(requests).toEqual([]);
});
