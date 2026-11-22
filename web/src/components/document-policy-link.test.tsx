// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import type { ComponentProps } from "react";
import DocumentPolicyLink from "./document-policy-link";
import { SessionProvider } from "./session-provider";
import { useAccountCommand } from "./account-commands";
import { defineCommandChannel, type CommandBinding } from "@/lib/account-commands";
import { createSessionController } from "@/lib/session";
import { createApiClient } from "@/lib/api";
import { jsonReply, sessionFixture } from "../../tests/session-fixture";

const route = vi.hoisted(() => ({ pathname: "/learn" }));
vi.mock("next/navigation", () => ({ usePathname: () => route.pathname }));
vi.mock("next/link", () => ({ default: ({ href, ...props }: ComponentProps<"a">) => <a {...props} href={href} data-next-link="true" /> }));
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

for (const role of ["learn", "teach", "staff"]) {
  for (const suffix of ["", "/", "/class-id?mode=read#recording"]) {
    it(`uses document navigation to enter /${role}/schedule${suffix}`, () => {
      route.pathname = `/${role}`;
      render(<DocumentPolicyLink href={`/${role}/schedule${suffix}`}>Schedule</DocumentPolicyLink>);
      expect(screen.getByRole("link").hasAttribute("data-next-link")).toBe(false);
      expect(screen.getByRole("link").getAttribute("href")).toBe(`/${role}/schedule${suffix}`);
    });
  }
}

it("uses document navigation from schedule to checkout while preserving props and cancellation", () => {
  route.pathname = "/teach/schedule/class-id";
  const click = vi.fn(event => event.preventDefault());
  render(<DocumentPolicyLink href="/checkout?batch=chosen" className="current-class" aria-label="Purchase" target="_blank" rel="noopener" onClick={click}>Checkout</DocumentPolicyLink>);
  const link = screen.getByRole("link", { name: "Purchase" });
  expect(link.hasAttribute("data-next-link")).toBe(false);
  expect(link.getAttribute("target")).toBe("_blank");
  expect(link.getAttribute("rel")).toBe("noopener");
  expect(link.className).toBe("current-class");
  expect(fireEvent.click(link, { ctrlKey: true })).toBe(false);
  expect(click).toHaveBeenCalledOnce();
  expect(click.mock.calls[0][0].ctrlKey).toBe(true);
});

for (const [from, to] of [
  ["/learn/schedule", "/learn/schedule/class-id"],
  ["/teach/schedule/class-id", "/staff/schedule"],
  ["/account", "/checkout?batch=chosen"],
  ["/learn", "/learn/schedules"],
  ["/learn", "/learn/schedule-other"],
  ["/learn", "/other/learn/schedule"],
  ["/learn/schedule", "#recording"],
  ["/learn/schedule", "?mode=read"],
  ["/learn/schedule", "mailto:local@example.invalid"],
  ["/learn/schedule", "tel:+919876543210"],
  ["/learn/schedule", "https://external.invalid/checkout"],
]) {
  it(`retains ordinary Link semantics for ${from} to ${to}`, () => {
    route.pathname = from;
    render(<DocumentPolicyLink href={to}>Destination</DocumentPolicyLink>);
    expect(screen.getByRole("link").getAttribute("data-next-link")).toBe("true");
    expect(screen.getByRole("link").getAttribute("href")).toBe(to);
  });
}

it("recognizes absolute same-origin crossings without changing the supplied URL", () => {
  route.pathname = "/learn";
  const href = `${window.location.origin}/learn/schedule?mode=read`;
  render(<DocumentPolicyLink href={href}>Schedule</DocumentPolicyLink>);
  expect(screen.getByRole("link").hasAttribute("data-next-link")).toBe(false);
  expect(screen.getByRole("link").getAttribute("href")).toBe(href);
});

it("preserves an unresolved command when a schedule link would replace its document", async () => {
  route.pathname = "/teach/questions";
  vi.stubGlobal("fetch", async () => jsonReply(sessionFixture("instructor")));
  const controller = createSessionController({ client: createApiClient("http://127.0.0.1:18115") });
  await controller.bootstrap();
  const channel = defineCommandChannel<CommandBinding, boolean>("questions", "discussions");
  let attempts = 0;
  const navigated = vi.fn((event) => event.preventDefault());
  function View() {
    const command = useAccountCommand(channel);
    return <>
      <button onClick={() => command.run({ resourceIdentity: "question", destination: "/teach/questions/original", label: "Original question" }, async () => {
        if (++attempts === 1) throw new TypeError("Accepted response lost");
        return true;
      })}>Begin request</button>
      {command.held && <button onClick={() => void command.retryOriginal()}>Resolve request</button>}
      <DocumentPolicyLink href="/teach/schedule" onNavigate={navigated}>Schedule</DocumentPolicyLink>
      <DocumentPolicyLink href="/teach/materials">Materials</DocumentPolicyLink>
    </>;
  }
  render(<SessionProvider controller={controller}><View /></SessionProvider>);
  fireEvent.click(screen.getByRole("button", { name: "Begin request" }));
  await screen.findByRole("button", { name: "Resolve request" });
  expect(fireEvent.click(screen.getByRole("link", { name: "Schedule" }))).toBe(false);
  expect(navigated).not.toHaveBeenCalled();
  await screen.findByRole("alert");
  expect(screen.getByRole("link", { name: "Materials" }).hasAttribute("data-next-link")).toBe(true);
  fireEvent.click(screen.getByRole("button", { name: "Resolve request" }));
  await waitFor(() => expect(screen.queryByRole("button", { name: "Resolve request" })).toBeNull());
  expect(screen.queryByRole("alert")).toBeNull();
  fireEvent.click(screen.getByRole("link", { name: "Schedule" }));
  expect(navigated).toHaveBeenCalledOnce();
});
