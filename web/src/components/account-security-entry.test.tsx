// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { useQueryClient } from "@tanstack/react-query";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import { jsonReply, sessionFixture } from "../../tests/session-fixture";
import { AccountOverview, ManagedSignIn } from "./account";
import { SessionProvider } from "./session-provider";

afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

function CapabilityRefresh() {
  const queries = useQueryClient();
  return <button onClick={() => void queries.refetchQueries({ queryKey: ["capabilities"] })}>Refresh capability</button>;
}

for (const entry of ["security", "login"] as const) {
  it(`removes ${entry} hosted access on a failed capability refetch despite cached true`, async () => {
    let available = true;
    const me = sessionFixture();
    vi.stubGlobal("fetch", async (input: RequestInfo | URL) => {
      const path = new URL(String(input)).pathname;
      if (path === "/v1/me") return jsonReply(me);
      if (path === "/v1/capabilities") return available
        ? jsonReply({ authentication: true, managed_security: true, checkout: false, callbacks: false })
        : jsonReply({ code: "unavailable", message: "Unavailable" }, 503);
      throw new Error("Unexpected request");
    });
    const controller = createSessionController({ client: createApiClient("https://api.example") });
    render(<SessionProvider controller={controller}>
      {entry === "security" ? <AccountOverview security /> : <ManagedSignIn returnTo="/account/security" />}
      <CapabilityRefresh />
    </SessionProvider>);
    await screen.findByRole("link", { name: "Continue to secure sign-in" });
    available = false;
    fireEvent.click(screen.getByRole("button", { name: "Refresh capability" }));
    await screen.findByText("Secure sign-in is temporarily unavailable. Try again later.");
    expect(screen.queryByRole("link", { name: "Continue to secure sign-in" })).not.toBeInTheDocument();
    available = true;
    fireEvent.click(screen.getByRole("button", { name: "Refresh capability" }));
    expect(await screen.findByRole("link", { name: "Continue to secure sign-in" })).toHaveAttribute("href", "https://api.example/auth/security");
  });
}

it("withholds hosted security while the initial capability request is unresolved", async () => {
  let resolve!: () => void;
  const pending = new Promise<void>((done) => { resolve = done; });
  vi.stubGlobal("fetch", async (input: RequestInfo | URL) => {
    const path = new URL(String(input)).pathname;
    if (path === "/v1/me") return jsonReply(sessionFixture());
    if (path !== "/v1/capabilities") throw new Error("Unexpected request");
    await pending;
    return jsonReply({ authentication: true, managed_security: true, checkout: false, callbacks: false });
  });
  const controller = createSessionController({ client: createApiClient("https://api.example") });
  render(<SessionProvider controller={controller}><AccountOverview security /></SessionProvider>);
  await waitFor(() => expect(controller.getSnapshot().status).toBe("authenticated"));
  expect(screen.getByText("Checking secure sign-in availability...")).toBeVisible();
  expect(screen.queryByRole("link", { name: "Continue to secure sign-in" })).not.toBeInTheDocument();
  await act(async () => resolve());
  await screen.findByRole("link", { name: "Continue to secure sign-in" });
});

it("removes hosted access throughout sign-out and an unconfirmed logout", async () => {
  let resolve!: (value: Response) => void;
  const pending = new Promise<Response>((done) => { resolve = done; });
  vi.stubGlobal("fetch", async (input: RequestInfo | URL) => {
    const path = new URL(String(input)).pathname;
    if (path === "/auth/logout") return pending;
    if (path === "/v1/me") return jsonReply(sessionFixture());
    if (path === "/v1/capabilities") return jsonReply({ authentication: true, managed_security: true, checkout: false, callbacks: false });
    throw new Error("Unexpected request");
  });
  const controller = createSessionController({ client: createApiClient("https://api.example") });
  render(<SessionProvider controller={controller}><AccountOverview security /></SessionProvider>);
  await screen.findByRole("link", { name: "Continue to secure sign-in" });
  let ending!: Promise<void>;
  act(() => { ending = controller.logout(); });
  expect(controller.getSnapshot().status).toBe("signing_out");
  expect(screen.queryByRole("link", { name: "Continue to secure sign-in" })).not.toBeInTheDocument();
  await act(async () => {
    resolve(jsonReply({ code: "unavailable", message: "Unavailable" }, 503));
    await ending;
  });
  expect(controller.getSnapshot().status).toBe("unavailable");
  expect(screen.queryByRole("link", { name: "Continue to secure sign-in" })).not.toBeInTheDocument();
});

it("shows the restriction without a hosted action for a blocked account", async () => {
  vi.stubGlobal("fetch", async (input: RequestInfo | URL) =>
    new URL(String(input)).pathname === "/v1/me"
      ? jsonReply({ code: "forbidden", message: "Forbidden" }, 403)
      : jsonReply({ authentication: true, managed_security: true, checkout: false, callbacks: false }));
  const controller = createSessionController({ client: createApiClient("https://api.example") });
  render(<SessionProvider controller={controller}><AccountOverview security /></SessionProvider>);
  expect(await screen.findByText(/Password recovery does not remove an account restriction/)).toBeVisible();
  expect(screen.queryByRole("link", { name: "Continue to secure sign-in" })).not.toBeInTheDocument();
});

for (const flag of [undefined, false]) {
  it(`withholds security when managed_security is ${String(flag)} despite authentication`, async () => {
    vi.stubGlobal("fetch", async (input: RequestInfo | URL) =>
      new URL(String(input)).pathname === "/v1/me" ? jsonReply(sessionFixture())
        : jsonReply({ authentication: true, managed_security: flag, checkout: false, callbacks: false }));
    const controller = createSessionController({ client: createApiClient("https://api.example") });
    render(<SessionProvider controller={controller}><AccountOverview security /></SessionProvider>);
    await screen.findByText("Secure sign-in is temporarily unavailable. Try again later.");
    expect(screen.queryByRole("link", { name: "Continue to secure sign-in" })).not.toBeInTheDocument();
  });
}
