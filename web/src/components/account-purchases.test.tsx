// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import type { Role } from "@/lib/identity-contract";
import { jsonReply, sessionFixture } from "../../tests/session-fixture";
import { AccountOverview } from "./account";
import { SessionProvider } from "./session-provider";

vi.mock("next/navigation", () => ({ usePathname: () => "/account" }));
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

function mount(role?: Role) {
  vi.stubGlobal("fetch", async (input: RequestInfo | URL) => {
    const path = new URL(String(input)).pathname;
    if (path === "/v1/me") return role ? jsonReply(sessionFixture(role)) : jsonReply({ code: "unauthorized", message: "Signed out" }, 401);
    if (path === "/v1/capabilities") return jsonReply({ authentication: false, managed_security: false });
    throw new Error("Unexpected request");
  });
  const controller = createSessionController({ client: createApiClient("https://api.example") });
  render(<SessionProvider controller={controller}><AccountOverview /></SessionProvider>);
}

it("links a student account directly to owned assessment purchases", async () => {
  mount("student");
  expect(await screen.findByRole("link", { name: "Your assessment purchases" })).toHaveAttribute("href", "/assessments/purchases");
  expect(screen.getByRole("link", { name: "Your learning space" })).toHaveAttribute("href", "/learn");
});

it("retains staff navigation without presenting a student purchase workspace", async () => {
  mount("admin");
  expect(await screen.findByRole("link", { name: "Staff workspace" })).toHaveAttribute("href", "/staff");
  expect(screen.queryByRole("link", { name: "Your assessment purchases" })).not.toBeInTheDocument();
});

it("withholds purchase navigation before account access is confirmed", async () => {
  mount();
  await screen.findByRole("heading", { name: "Your account comes first." });
  expect(screen.queryByRole("link", { name: "Your assessment purchases" })).not.toBeInTheDocument();
});
