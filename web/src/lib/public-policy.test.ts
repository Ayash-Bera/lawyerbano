import { afterEach, expect, it, vi } from "vitest";
import { createHash } from "node:crypto";
import { mkdtemp, writeFile, symlink, rm } from "node:fs/promises";
import { join } from "node:path";
import { tmpdir } from "node:os";
vi.mock("server-only", () => ({}));
import { findPublicDocument, isPolicySlug, publicContentBundleSchema, type PublicContentBundle } from "./public-policy";
import { MAX_PUBLIC_CONTENT_BYTES, parsePublicPolicyContent, publicContentVersion, readPublicPolicyContent } from "./public-policy-config";
import { bundleFixture, bundleBytes, contentTestNow, documentFixture } from "./public-policy-test-fixture";

const scratch: string[] = [];
afterEach(async () => { await Promise.all(scratch.splice(0).map((path) => rm(path, { recursive: true, force: true }))); });
function parse(bundle: unknown) {
  const { bytes, sha256 } = bundleBytes(bundle);
  return parsePublicPolicyContent(bytes, sha256, contentTestNow);
}

it("accepts exact content and freezes nested data", () => {
  const state = parse(bundleFixture());
  expect(state.status).toBe("available");
  const document = findPublicDocument(state, "terms", undefined, contentTestNow)!;
  expect(document.content.sections[0].paragraphs).toEqual(["Controlled content for enrollment-access."]);
  expect(Object.isFrozen(document.content.sections[0].paragraphs)).toBe(true);
});

it("keeps a prior version readable when the current version changes", () => {
  const bundle = bundleFixture();
  const original = bundle.documents[0];
  const later = structuredClone(original);
  later.content.sections[0].paragraphs = ["Controlled revised content."];
  later.version = publicContentVersion(later.content);
  bundle.documents.push(later);
  bundle.current.terms = later.version;
  const state = parse(bundle);
  expect(findPublicDocument(state, "terms", original.version, contentTestNow)).toEqual(original);
  expect(findPublicDocument(state, "terms", undefined, contentTestNow)).toEqual(later);
  expect(findPublicDocument(state, "terms", "0".repeat(64), contentTestNow)).toBeUndefined();
  expect(findPublicDocument(state, "privacy", original.version, contentTestNow)).toBeUndefined();
});

it.each<[string, (bundle: PublicContentBundle) => void]>([
  ["changed words under the old digest", (b) => { b.documents[0].content.sections[0].paragraphs[0] += " revised"; }],
  ["empty approval", (b) => { b.documents[0].approval.operator_reference = " "; }],
  ["missing reviewer", (b) => { b.documents[0].approval.review_reference = ""; }],
  ["future approval", (b) => { b.documents[0].approval.approved_at = "2027-01-01T00:00:00Z"; }],
  ["retroactive approval", (b) => { b.documents[0].approval.approved_at = "2026-11-21T00:00:00Z"; }],
  ["dangling current version", (b) => { b.current.terms = "0".repeat(64); }],
  ["duplicate version", (b) => { b.documents.push(b.documents[0]); }],
  ["duplicate section", (b) => { b.documents[0].content.sections.push(b.documents[0].content.sections[0]); }],
  ["missing legacy subject", (b) => { b.documents[0].content.sections.shift(); }],
  ["bracket placeholder", (b) => { b.documents[0].content.sections[0].paragraphs = ["Contact [owner]."]; }],
  ["review placeholder", (b) => { b.documents[0].approval.review_reference = "TBD"; }],
  ["wrong envelope schema", (b) => { Object.assign(b, { schema_version: 2 }); }],
  ["unknown content field", (b) => { Object.assign(b.documents[0].content, { verified: true }); }],
])("rejects %s", (_name, mutate) => {
  const bundle = bundleFixture();
  mutate(bundle);
  expect(parse(bundle)).toEqual({ status: "unavailable", reason: "invalid_content" });
});

it("requires structured operator details and keeps them out of unrelated documents", () => {
  const bundle = bundleFixture("operator");
  expect(parse(bundle).status).toBe("available");
  delete bundle.documents[0].content.operator;
  expect(publicContentBundleSchema.safeParse(bundle).success).toBe(false);
  const other = bundleFixture();
  other.documents[0].content.operator = documentFixture("operator").content.operator;
  expect(publicContentBundleSchema.safeParse(other).success).toBe(false);
});

it("holds future effective content without replacing it with a different version", () => {
  const bundle = bundleFixture();
  bundle.documents[0].content.effective_at = "2027-01-01T00:00:00Z";
  bundle.documents[0].version = publicContentVersion(bundle.documents[0].content);
  bundle.current.terms = bundle.documents[0].version;
  const state = parse(bundle);
  expect(state.status).toBe("available");
  expect(findPublicDocument(state, "terms", undefined, contentTestNow)).toBeUndefined();
});

it.each(["constructor", "__proto__", "toString", "operator", "missing"])("rejects unregistered policy slug %s", (slug) => {
  expect(isPolicySlug(slug)).toBe(false);
});

it("hashes content independently of input object key order", () => {
  const content = documentFixture("operator").content;
  const reordered = Object.fromEntries(Object.entries(content).reverse()) as typeof content;
  reordered.operator = Object.fromEntries(Object.entries(content.operator!).reverse()) as typeof content.operator;
  expect(publicContentVersion(reordered)).toBe(publicContentVersion(content));
});

it("rejects wrong file digests, invalid UTF8, oversized content and non-JSON", () => {
  const { bytes } = bundleBytes(bundleFixture());
  expect(parsePublicPolicyContent(bytes, "0".repeat(64)).status).toBe("unavailable");
  for (const invalid of [Buffer.from([0xff]), Buffer.alloc(MAX_PUBLIC_CONTENT_BYTES + 1), Buffer.from("not JSON")]) {
    const hash = createHash("sha256").update(invalid).digest("hex");
    expect(parsePublicPolicyContent(invalid, hash).status).toBe("unavailable");
  }
});

it("reads a bounded pinned file, refuses symlinks and does not reuse stale content", async () => {
  const dir = await mkdtemp(join(tmpdir(), "public-content-")); scratch.push(dir);
  const file = join(dir, "content.json");
  const { bytes, sha256 } = bundleBytes(bundleFixture());
  await writeFile(file, bytes);
  expect((await readPublicPolicyContent({ file, sha256 }, contentTestNow)).status).toBe("available");
  const link = join(dir, "alias.json"); await symlink(file, link);
  expect((await readPublicPolicyContent({ file: link, sha256 })).status).toBe("unavailable");
  expect((await readPublicPolicyContent({ file: dir, sha256 })).status).toBe("unavailable");
  await writeFile(file, "{}");
  expect((await readPublicPolicyContent({ file, sha256 })).status).toBe("unavailable");
});

it.each([{}, { file: "/missing" }, { sha256: "a".repeat(64) }, { file: "relative.json", sha256: "a".repeat(64) }, { file: "/missing", sha256: "A".repeat(64) }, { file: "/missing", sha256: "a".repeat(64) }])("holds absent, partial or unreadable configuration %j", async (config) => {
  expect((await readPublicPolicyContent(config)).status).toBe("unavailable");
});
