// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { act, cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import { jsonReply, sessionFixture } from "../../tests/session-fixture";
import { AccountOverview } from "./account";
import { SessionProvider } from "./session-provider";

const initialURL = window.location.href;
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  window.history.replaceState(null, "", initialURL);
});

for (const code of ["authentication_required", "session_expired"] as const) {
  it(`requires ordinary login after ${code} until a current session is restored`, async () => {
    window.history.replaceState(null, "", "/login");
    let current = true;
    const me = sessionFixture();
    const reads: RequestInit[] = [];
    vi.stubGlobal("fetch", async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = new URL(String(input)).pathname;
      if (path === "/v1/capabilities") return jsonReply({ authentication: true, managed_security: true, checkout: false, callbacks: false });
      if (path === "/v1/me") {
        reads.push(init ?? {});
        return current ? jsonReply(me) : jsonReply({ code, message: "Authentication is required." }, 401);
      }
      throw new Error("Unexpected request");
    });
    const client = createApiClient("https://api.example");
    const securityUrl = vi.spyOn(client, "managedSecurityUrl");
    const controller = createSessionController({ client });
    render(<SessionProvider controller={controller}><AccountOverview security /></SessionProvider>);
    expect(await screen.findByRole("link", { name: "Continue to secure sign-in" })).toHaveAttribute("href", "https://api.example/auth/security");
    securityUrl.mockClear();

    current = false;
    await act(() => controller.bootstrap());
    const signIn = await screen.findByRole("link", { name: "Sign in for account security" });
    expect(signIn).toHaveAttribute("href", "https://api.example/auth/login?return_to=%2Faccount%2Fsecurity");
    expect(screen.queryByRole("link", { name: "Continue to secure sign-in" })).not.toBeInTheDocument();
    expect(screen.queryByText(me.account.email)).not.toBeInTheDocument();
    expect(securityUrl).not.toHaveBeenCalled();
    expect(reads.every((request) => request.credentials === "include")).toBe(true);

    current = true;
    await act(() => controller.bootstrap());
    expect(await screen.findByRole("link", { name: "Continue to secure sign-in" })).toHaveAttribute("href", "https://api.example/auth/security");
    expect(screen.queryByRole("link", { name: "Sign in for account security" })).not.toBeInTheDocument();
    expect(controller.getSnapshot()).toMatchObject({ status: "authenticated", me: { account: { id: me.account.id } } });
  });
}
