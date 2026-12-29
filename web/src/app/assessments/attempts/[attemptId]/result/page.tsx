import { notFound } from "next/navigation";
import { isCanonicalId } from "@/lib/identifiers";
import { AssessmentResultPage } from "@/components/assessments/result";

export default async function ResultPage({ params }: { params: Promise<{ attemptId: string }> }) {
  const { attemptId } = await params;
  if (!isCanonicalId(attemptId)) notFound();
  return <AssessmentResultPage id={attemptId} />;
}
