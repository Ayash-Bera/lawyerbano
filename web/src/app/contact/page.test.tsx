import { beforeEach, expect, it, vi } from "vitest";
import { renderToReadableStream } from "react-dom/server";

const responses = vi.hoisted(() => ({
  capabilities: vi.fn(),
  course: vi.fn(),
}));

vi.mock("server-only", () => ({}));
vi.mock("@/lib/api", async (importOriginal) => {
  const original = await importOriginal<typeof import("@/lib/api")>();
  return { ...original, api: { ...original.api, ...responses } };
});
vi.mock("@/lib/public-policy-config", () => ({
  loadPublicPolicyContent: async () => ({
    status: "unavailable",
    reason: "not_configured",
  }),
}));

import ContactPage from "./page";

beforeEach(() => {
  responses.capabilities.mockReset();
  responses.course.mockReset();
  responses.course.mockRejectedValue(new Error("Course lookup unavailable"));
});

it.each([true, false])(
  "keeps failed-course guidance truthful when callbacks are %s",
  async (enabled) => {
    responses.capabilities.mockResolvedValue({ callbacks: enabled });
    const stream = await renderToReadableStream(
      await ContactPage({
        searchParams: Promise.resolve({ course: "missing-course" }),
      }),
    );
    await stream.allReady;
    const html = await new Response(stream).text();

    expect(responses.capabilities).toHaveBeenCalledOnce();
    expect(responses.course).toHaveBeenCalledWith("missing-course");
    expect(html).toContain(
      "We could not confirm the selected course. Check callback availability below.",
    );
    expect(html).not.toContain("You can still send a general enquiry below.");
    const fieldset = html.match(/<fieldset\b[^>]*>/)?.[0];
    expect(fieldset).toBeDefined();
    expect(fieldset?.includes('disabled=""')).toBe(!enabled);
    expect(html.includes("Callback requests are temporarily unavailable.")).toBe(
      !enabled,
    );
  },
);
