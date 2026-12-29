import type { Metadata } from "next";
import { AssessmentShell } from "@/components/assessments/shell";

export const metadata: Metadata = { robots: { index: false, follow: true } };
export default function AssessmentLayout({ children }: { children: React.ReactNode }) {
  return <AssessmentShell>{children}</AssessmentShell>;
}
