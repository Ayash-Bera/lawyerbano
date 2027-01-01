import { AssessmentShell } from "@/components/assessments/shell";
import { AssessmentCatalogue } from "@/components/assessments/catalogue";
import { MainHomepage } from "@/components/homepage/homepage";
import { siteMode } from "@/lib/site-config";
import { homepageMetadata } from "@/lib/site-mode";
import { displayFont, bodyFont } from "@/components/landing/fonts";

export const dynamic = "force-dynamic";
export const metadata = homepageMetadata(siteMode);

export default function Home() {
  if (siteMode === "main") return <MainHomepage fontClass={`${displayFont.variable} ${bodyFont.variable}`} />;
  return <AssessmentShell><AssessmentCatalogue /></AssessmentShell>;
}
