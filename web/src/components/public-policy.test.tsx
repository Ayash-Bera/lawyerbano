import { beforeEach, expect, it, vi } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
vi.mock("server-only", () => ({}));
vi.mock("@/lib/public-policy-config", async (importOriginal) => ({
  ...await importOriginal<typeof import("@/lib/public-policy-config")>(),
  loadPublicPolicyContent: vi.fn(),
}));
import { PublicContentSections, PublicOperatorDetails, PublicSupportContact } from "./public-policy";
import { findPublicDocument, policyDefinitions, type PublicContentState, type PublicContentKind } from "@/lib/public-policy";
import { loadPublicPolicyContent, parsePublicPolicyContent } from "@/lib/public-policy-config";
import { bundleFixture, bundleBytes } from "@/lib/public-policy-test-fixture";
import nextConfig from "../../next.config";
import PolicyPage from "@/app/policies/[slug]/page";
import ArchivePage from "@/app/policies/[slug]/versions/[version]/page";
import SupportPage from "@/app/support/page";
import GrievancePage from "@/app/grievance/page";

const unavailable: PublicContentState = { status: "unavailable", reason: "not_configured" };
beforeEach(() => vi.mocked(loadPublicPolicyContent).mockResolvedValue(unavailable));
function available(kind: PublicContentKind = "terms") {
  const { bytes, sha256 } = bundleBytes(bundleFixture(kind));
  return parsePublicPolicyContent(bytes, sha256);
}

it("renders supplied text literally and keeps provenance references private", () => {
  const state = available();
  const html = renderToStaticMarkup(<PublicContentSections state={state} kind="terms" />);
  expect(html).toContain("Controlled content for enrollment-access.");
  expect(html).toContain("Link to this exact version");
  expect(html).not.toContain("controlled-operator-reference");
  expect(html).not.toContain("controlled-review-reference");
  const raw = structuredClone(state);
  const document = findPublicDocument(raw, "terms")!;
  document.content.sections[0].paragraphs = ['<script>alert("test")</script>'];
  const escaped = renderToStaticMarkup(<PublicContentSections state={raw} kind="terms" />);
  expect(escaped).not.toContain("<script>");
  expect(escaped).toContain("&lt;script&gt;");
});

it("publishes no candidate contacts when configuration is unavailable", () => {
  const html = renderToStaticMarkup(<><PublicOperatorDetails state={unavailable} /><PublicSupportContact state={unavailable} /></>);
  expect(html).toContain('id="operator"');
  expect(html).toContain("Approved operator and contact details are not available");
  expect(html).not.toContain("mailto:");
  expect(html).not.toContain("tel:");
  expect(html).not.toContain("DOCTEM");
});

it("uses exact configured contact values without asserting registry or tax approval", () => {
  const state = available("operator");
  const html = renderToStaticMarkup(<><PublicOperatorDetails state={state} /><PublicSupportContact state={state} /></>);
  expect(html).toContain('href="mailto:support@example.test"');
  expect(html).toContain('href="tel:+919000000000"');
  expect(html).toContain("TEST-GST");
  expect(html).toContain("do not independently establish registry verification or course tax treatment");
});

it("explains both retired subjects without importing the old obligations", () => {
  const terms = renderToStaticMarkup(<PublicContentSections state={unavailable} kind="terms" />);
  const delivery = renderToStaticMarkup(<PublicContentSections state={unavailable} kind="digital-delivery" />);
  expect(terms).toContain("no automatic renewal or recurring learner charge");
  expect(delivery).toContain("no physical shipment");
  expect(terms).toContain("Approved content is not available");
});

it.each(Object.keys(policyDefinitions) as PublicContentKind[])("keeps every required %s anchor in available and unavailable content", (kind) => {
  for (const state of [unavailable, available(kind)]) {
    const html = renderToStaticMarkup(<PublicContentSections state={state} kind={kind} />);
    for (const id of Object.keys(policyDefinitions[kind].sections)) expect(html).toContain(`id="${id}"`);
  }
});

it("links recording notices from privacy and course access", () => {
  for (const kind of ["privacy", "terms"] as const) {
    expect(renderToStaticMarkup(<PublicContentSections state={unavailable} kind={kind} />)).toContain('href="/policies/recordings"');
  }
});

it("resolves all16 legacy subjects to the specified destination and existing anchor", async () => {
  const expected: Record<string, string> = {
    "website-details": "/contact#operator", terms: "/policies/terms", "privacy-policy": "/policies/privacy",
    "payment-terms": "/policies/terms#payments", refund_returns: "/policies/refunds",
    "course-enrollment-and-access": "/policies/terms#enrollment-access", "service-delivery": "/policies/digital-delivery",
    "grievance-redressal": "/grievance", disclaimer: "/policies/terms#education-disclaimer",
    "intellectual-property-and-copyright": "/policies/terms#intellectual-property", "user-account-and-acceptable-use": "/policies/terms#acceptable-use",
    "shipping-and-delivery": "/policies/digital-delivery", "subscription-and-auto-renewal": "/policies/terms#payments",
    "certificate-and-assessment": "/policies/terms#certificates", "instructor-and-third-party-services": "/policies/terms#instructors-third-parties",
    "accessibility-and-technical-support": "/support#accessibility-technical-support",
  };
  const redirects = await nextConfig.redirects!();
  expect(Object.keys(expected)).toHaveLength(16);
  for (const [source, destination] of Object.entries(expected)) {
    expect(redirects.find((redirect) => redirect.source === `/${source}`)).toEqual({ source: `/${source}`, destination, permanent: true });
    const [path, anchor] = destination.split("#");
    let html: string;
    if (path === "/contact") html = renderToStaticMarkup(<PublicOperatorDetails state={unavailable} />);
    else if (path === "/support") html = renderToStaticMarkup(await SupportPage());
    else if (path === "/grievance") html = renderToStaticMarkup(await GrievancePage());
    else html = renderToStaticMarkup(await PolicyPage({ params: Promise.resolve({ slug: path.split("/").at(-1)! }) }));
    expect(html).toContain("<section");
    if (anchor) expect(html).toContain(`id="${anchor}"`);
  }
});

it("renders exact archived content and refuses unknown versions rather than showing current text", async () => {
  const state = available();
  vi.mocked(loadPublicPolicyContent).mockResolvedValue(state);
  const version = findPublicDocument(state, "terms")!.version;
  const html = renderToStaticMarkup(await ArchivePage({ params: Promise.resolve({ slug: "terms", version }) }));
  expect(html).toContain(version);
  expect(html).toContain("specific content version");
  for (const unknown of ["0".repeat(64), "current", "../terms"]) {
    await expect(ArchivePage({ params: Promise.resolve({ slug: "terms", version: unknown }) })).rejects.toMatchObject({ digest: "NEXT_HTTP_ERROR_FALLBACK;404" });
  }
});

it("shows an unavailable historical record when its configured archive cannot be read", async () => {
  const html = renderToStaticMarkup(await ArchivePage({ params: Promise.resolve({ slug: "terms", version: "0".repeat(64) }) }));
  expect(html).toContain("This content version is unavailable");
  expect(html).not.toContain("Controlled content");
});

it("does not hardcode account availability or designate general support as a grievance officer", async () => {
  const html = renderToStaticMarkup(<>{await SupportPage()}{await GrievancePage()}</>);
  expect(html).not.toContain("Account access and online enrollment are not available yet");
  expect(html).toContain("General support is separate from a designated grievance officer");
  expect(html).not.toContain("mailto:");
});
