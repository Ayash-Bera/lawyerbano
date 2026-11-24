import { OrderEvidenceEntry } from "@/components/order-evidence-entry";
import { PageHeading } from "@/components/page-heading";

export const metadata = {
  title: "Recorded purchase evidence",
  robots: { index: false, follow: false },
};

export default async function Page({ params }: { params: Promise<{ id: string }> }) {
  const { id } = await params;
  return <main id="main-content" className="site-container section-space">
    <PageHeading eyebrow="LawyerBano / Your purchase" title="Review your recorded purchase." description="Read the stored order and its original terms. Payment, enrollment and capture evidence remain separate." />
    <OrderEvidenceEntry id={id} />
  </main>;
}
