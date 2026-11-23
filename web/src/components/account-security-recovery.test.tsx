// @vitest-environment jsdom
import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, it } from "vitest";
import { AccountSecurityRecovery } from "./account-security-recovery";

afterEach(cleanup);

for (const status of ["signed_out", "authenticated", "reauthentication_required"] as const) {
  it(`offers direct hosted sign-in for ${status}`, () => {
    render(<AccountSecurityRecovery status={status} emailVerified={false} managedSecurityUrl="https://api.example/auth/security" />);
    const links = screen.getAllByRole("link");
    expect(links.length).toBe(1);
    expect(links[0].getAttribute("href")).toBe("https://api.example/auth/security");
    expect(links[0].getAttribute("target")).toBeNull();
    expect(screen.getByText(/Forgot password/)).toBeTruthy();
    expect(screen.getByText(/Google/)).toBeTruthy();
    expect(document.querySelector("input")).toBeNull();
  });
}

for (const status of ["loading", "unavailable", "blocked"] as const) {
  it(`offers no hosted action while ${status}`, () => {
    render(<AccountSecurityRecovery status={status} managedSecurityUrl="https://api.example/auth/security" />);
    expect(screen.queryByRole("link")).toBeNull();
    expect(screen.getByRole("status")).toBeTruthy();
  });
}

it("holds the action when its configured URL is absent", () => {
  render(<AccountSecurityRecovery status="authenticated" emailVerified={false} />);
  expect(screen.queryByRole("link")).toBeNull();
  expect(screen.getByRole("status").textContent).toMatch(/unavailable/);
});

it("explains a fresh sign-in after verification without setting account state", () => {
  const { rerender } = render(<AccountSecurityRecovery status="authenticated" emailVerified={false} managedSecurityUrl="https://api.example/auth/security" />);
  expect(screen.getByText(/use the confirmation link/)).toBeTruthy();
  expect(screen.getByText(/new sign-in/)).toBeTruthy();
  rerender(<AccountSecurityRecovery status="authenticated" emailVerified managedSecurityUrl="https://api.example/auth/security" />);
  expect(screen.queryByText(/use the confirmation link/)).toBeNull();
});
