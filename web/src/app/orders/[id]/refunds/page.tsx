import { OwnedRefunds } from "@/components/finance-refunds";
import { PageHeading } from "@/components/page-heading";
export const metadata = {
  title: "Refund requests",
  robots: { index: false, follow: false },
};
export default async function Page({
  params,
}: {
  params: Promise<{ id: string }>;
}) {
  const { id } = await params;
  return (
    <main id="main-content" className="site-container section-space">
      <PageHeading
        eyebrow="LawyerBano / Your purchase"
        title="Review your refund request."
        description="Your purchased policy, request decision and processing history remain available separately from learning access."
      />
      <OwnedRefunds orderId={id} />
    </main>
  );
}
