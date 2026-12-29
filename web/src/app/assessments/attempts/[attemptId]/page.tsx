import { notFound } from "next/navigation";
import { isCanonicalId } from "@/lib/identifiers";
import { AssessmentAttemptPage } from "@/components/assessments/attempt";

export default async function AttemptPage({ params }: { params: Promise<{ attemptId: string }> }) {
  const { attemptId } = await params;
  if (!isCanonicalId(attemptId)) notFound();
  return <AssessmentAttemptPage id={attemptId} />;
}
