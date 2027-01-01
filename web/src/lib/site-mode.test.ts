import { describe, expect, it } from "vitest";
import { homepageMetadata, resolveSiteMode } from "./site-mode";

describe("deployment site mode", () => {
  it("keeps bundles as the default and accepts explicit modes", () => {
    expect(resolveSiteMode(undefined)).toBe("bundles");
    expect(resolveSiteMode("bundles")).toBe("bundles");
    expect(resolveSiteMode("main")).toBe("main");
  });

  it.each(["", "MAIN", " main", "bundles ", "lawyerbano.com", "preview", "https://lawyerbano.com/"])("rejects %j instead of choosing another site", value => {
    expect(() => resolveSiteMode(value)).toThrow("LAWYERBANO_SITE_MODE must be main or bundles.");
  });

  it.each([
    ["main", "https://lawyerbano.com/", "LawyerBano | Practical legal learning"],
    ["bundles", "https://bundles.lawyerbano.com/", "LawyerBano | Legal assessments and certificates"],
  ] as const)("binds %s root metadata to its public canonical", (mode, canonical, title) => {
    const metadata = homepageMetadata(mode);
    expect(metadata.alternates?.canonical).toBe(canonical);
    expect(metadata.metadataBase?.toString()).toBe(canonical);
    expect(metadata.title).toEqual({ absolute: title });
  });
});
