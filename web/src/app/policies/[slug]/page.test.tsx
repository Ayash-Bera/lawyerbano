import { expect, it, vi } from "vitest";
vi.mock("server-only", () => ({}));
vi.mock("@/lib/public-policy-config", () => ({ loadPublicPolicyContent: async () => ({ status: "unavailable", reason: "not_configured" }) }));
import { renderToStaticMarkup } from "react-dom/server";
import Page, { generateMetadata } from "./page";

it.each(["constructor", "__proto__", "toString", "missing"])(
  "returns not-found for policy %s in metadata and rendering",
  async (slug) => {
    const props = { params: Promise.resolve({ slug }) };
    await expect(generateMetadata(props)).rejects.toMatchObject({
      digest: "NEXT_HTTP_ERROR_FALLBACK;404",
    });
    await expect(Page(props)).rejects.toMatchObject({
      digest: "NEXT_HTTP_ERROR_FALLBACK;404",
    });
  },
);

it.each([
  ["terms", "Terms & course access"],
  ["privacy", "Privacy information"],
  ["refunds", "Refund information"],
  ["digital-delivery", "Digital course delivery"],
  ["recordings", "Recording information"],
])("renders the registered %s policy", async (slug, title) => {
  const props = { params: Promise.resolve({ slug }) };
  await expect(generateMetadata(props)).resolves.toEqual({ title });
  const html = renderToStaticMarkup(await Page(props));
  expect(html).toContain(title.replaceAll("&", "&amp;"));
  expect(html).toContain("<section");
});
