import type { Metadata } from "next";

export type SiteMode = "main" | "bundles";

export function resolveSiteMode(value: string | undefined): SiteMode {
  if (value === undefined || value === "bundles") return "bundles";
  if (value === "main") return "main";
  throw new Error("LAWYERBANO_SITE_MODE must be main or bundles.");
}

export function homepageMetadata(mode: SiteMode): Metadata {
  const main = mode === "main";
  const canonical = main ? "https://lawyerbano.com/" : "https://bundles.lawyerbano.com/";
  return {
    metadataBase: new URL(canonical),
    title: { absolute: main ? "LawyerBano | Practical legal learning" : "LawyerBano | Legal assessments and certificates" },
    description: main
      ? "Practical legal learning for the work beyond the textbook. Explore courses and legal assessments with LawyerBano."
      : "Explore published legal assessments, review their requirements and build a verifiable record of your learning.",
    alternates: { canonical },
  };
}
