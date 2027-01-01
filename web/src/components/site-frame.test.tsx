import type { ReactNode } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { beforeEach, expect, it, vi } from "vitest";
import { usePathname } from "next/navigation";
import { SiteFrame } from "./site-frame";
import { SessionProvider } from "./session-provider";

vi.mock("next/navigation", () => ({ usePathname: vi.fn() }));
vi.mock("./session-provider", () => ({ SessionProvider: vi.fn(({ children }: { children: ReactNode }) => <div data-session="active">{children}</div>) }));

beforeEach(() => { vi.mocked(SessionProvider).mockClear(); });

it("keeps the main homepage independent of account bootstrap and standard chrome", () => {
  vi.mocked(usePathname).mockReturnValue("/");
  const html = renderToStaticMarkup(<SiteFrame mode="main" header="standard header" footer="standard footer"><main>Homepage</main></SiteFrame>);
  expect(html).toBe("<main>Homepage</main>");
  expect(SessionProvider).not.toHaveBeenCalled();
});

it.each(["bundles", "main"] as const)("retains session context on %s assessment and account routes", mode => {
  for (const path of ["/assessments/verify", "/assessments/checkout/order", "/account", "/login", "/courses"]) {
    vi.mocked(usePathname).mockReturnValue(path);
    const html = renderToStaticMarkup(<SiteFrame mode={mode} header="standard header" footer="standard footer">Route content</SiteFrame>);
    expect(html).toContain('data-session="active"');
    expect(html).toContain("Route content");
    if (path.startsWith("/assessments")) expect(html).not.toContain("standard header");
    else expect(html).toContain("standard header");
  }
});

it("retains bundles root context without duplicate standard chrome", () => {
  vi.mocked(usePathname).mockReturnValue("/");
  const html = renderToStaticMarkup(<SiteFrame mode="bundles" header="standard header" footer="standard footer">Assessment catalogue</SiteFrame>);
  expect(html).toBe('<div data-session="active">Assessment catalogue</div>');
  expect(SessionProvider).toHaveBeenCalledTimes(1);
});
