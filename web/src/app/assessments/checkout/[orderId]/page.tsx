import { notFound } from "next/navigation";
import { isCanonicalId } from "@/lib/identifiers";
import { AssessmentCheckoutPage } from "@/components/assessments/checkout";

export default async function CheckoutPage({ params }: { params: Promise<{ orderId: string }> }) {
  const { orderId } = await params;
  if (!isCanonicalId(orderId)) notFound();
  return <AssessmentCheckoutPage id={orderId} />;
}
