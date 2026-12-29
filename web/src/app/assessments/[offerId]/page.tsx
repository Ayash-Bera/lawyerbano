import { notFound } from "next/navigation";
import { isCanonicalId } from "@/lib/identifiers";
import { AssessmentOfferPage } from "@/components/assessments/offer";

export default async function OfferPage({ params }: { params: Promise<{ offerId: string }> }) {
  const { offerId } = await params;
  if (!isCanonicalId(offerId)) notFound();
  return <AssessmentOfferPage id={offerId} />;
}
