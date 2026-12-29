import { notFound } from "next/navigation";
import { isCanonicalId } from "@/lib/identifiers";
import { AssessmentVerifyPage } from "@/components/assessments/certificates";

export default async function VerifyPage({ params }: { params: Promise<{ certificateId: string }> }) {
  const { certificateId } = await params;
  if (!isCanonicalId(certificateId)) notFound();
  return <AssessmentVerifyPage key={certificateId} id={certificateId} />;
}
