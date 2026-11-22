import { beforeEach, expect, it, vi } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
vi.mock("server-only", () => ({}));
vi.mock("next/server", () => ({ connection: vi.fn().mockResolvedValue(undefined) }));
vi.mock("@/lib/public-policy-config", async (original) => ({
  ...await original<typeof import("@/lib/public-policy-config")>(),
  loadPublicPolicyContent: vi.fn(),
}));
import { SiteFooter } from "./site-footer";
import { connection } from "next/server";
import { loadPublicPolicyContent, parsePublicPolicyContent, publicContentVersion } from "@/lib/public-policy-config";
import { bundleBytes, bundleFixture } from "@/lib/public-policy-test-fixture";
import type { PublicContentState } from "@/lib/public-policy";

beforeEach(() => {
  vi.mocked(loadPublicPolicyContent).mockReset();
  vi.mocked(connection).mockClear();
});

it("loads configured content after the request-time rendering boundary", async () => {
  vi.mocked(loadPublicPolicyContent).mockResolvedValue({ status: "unavailable", reason: "not_configured" });
  await SiteFooter();
  expect(connection).toHaveBeenCalledTimes(1);
  expect(loadPublicPolicyContent).toHaveBeenCalledTimes(1);
  expect(vi.mocked(connection).mock.invocationCallOrder[0]).toBeLessThan(
    vi.mocked(loadPublicPolicyContent).mock.invocationCallOrder[0],
  );
});

it.each(["not_configured", "invalid_configuration", "invalid_content", "unreadable"] as const)(
  "shows unavailable operator contacts without a candidate fallback for %s content", async (reason) => {
    vi.mocked(loadPublicPolicyContent).mockResolvedValue({ status: "unavailable", reason });
    const html = renderToStaticMarkup(await SiteFooter());
    expect(html).toContain("Approved operator and contact details are not available.");
    expect(html).not.toContain("mailto:");
    expect(html).not.toContain("tel:");
    expect(html).not.toContain("DOCTEM");
    expect(loadPublicPolicyContent).toHaveBeenCalledTimes(1);
  },
);

function configured(future = false): PublicContentState {
  const bundle = bundleFixture("operator");
  if (future) {
    const document = bundle.documents[0];
    document.content.effective_at = "2999-01-01T00:00:00Z";
    document.version = publicContentVersion(document.content);
    bundle.current.operator = document.version;
  }
  const { bytes, sha256 } = bundleBytes(bundle);
  return parsePublicPolicyContent(bytes, sha256);
}

it("renders only selected effective operator details without exposing approval provenance", async () => {
  vi.mocked(loadPublicPolicyContent).mockResolvedValue(configured());
  const html = renderToStaticMarkup(await SiteFooter());
  expect(html).toContain("Operated by Controlled operator");
  expect(html).toContain('href="tel:+919000000000"');
  expect(html).toContain('href="mailto:contact@example.test"');
  expect(html).not.toContain("Approved operator and contact details are not available.");
  expect(html).not.toContain("controlled-operator-reference");
  expect(html).not.toContain("controlled-review-reference");
  expect(html).not.toContain("DOCTEM");
});

it("does not publish contacts from a future-effective operator document", async () => {
  vi.mocked(loadPublicPolicyContent).mockResolvedValue(configured(true));
  const html = renderToStaticMarkup(await SiteFooter());
  expect(html).toContain("Approved operator and contact details are not available.");
  expect(html).not.toContain("Controlled operator");
  expect(html).not.toContain("mailto:");
  expect(html).not.toContain("tel:");
});

it("keeps every canonical policy and operator destination reachable when content is unavailable", async () => {
  vi.mocked(loadPublicPolicyContent).mockResolvedValue({ status: "unavailable", reason: "not_configured" });
  const html = renderToStaticMarkup(await SiteFooter());
  for (const path of ["/policies/terms", "/policies/privacy", "/policies/refunds", "/policies/digital-delivery", "/policies/recordings", "/grievance", "/contact#operator", "/support"]) {
    expect(html).toContain(`href="${path}"`);
  }
});
