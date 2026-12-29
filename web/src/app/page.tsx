import type { Metadata } from "next";
import { AssessmentShell } from "@/components/assessments/shell";
import { AssessmentCatalogue } from "@/components/assessments/catalogue";
import { platformUrl } from "@/lib/platform";

export const dynamic = "force-dynamic";
export const metadata: Metadata = {
  metadataBase: new URL(platformUrl()),
  title: { absolute: "LawyerBano | Legal assessments and certificates" },
  description: "Explore published legal assessments, review their requirements and build a verifiable record of your learning.",
  alternates: { canonical: platformUrl() },
};

export default function Home() {
  return <AssessmentShell><AssessmentCatalogue /></AssessmentShell>;
}
