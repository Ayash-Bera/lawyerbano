import { Checkout } from "@/components/checkout";
import { PageHeading } from "@/components/page-heading";
export const metadata = {
  title: "Review your purchase",
  robots: { index: false, follow: false },
};
export default async function Page({
  searchParams,
}: {
  searchParams: Promise<{ batch?: string | string[] }>;
}) {
  const { batch } = await searchParams;
  return (
    <main id="main-content" className="site-container section-space">
      <PageHeading
        eyebrow="LawyerBano / Enrollment"
        title="Your batch. Your next step."
        description="Review the schedule, inclusive price and purchase terms before opening payment."
      />
      <Checkout batchId={typeof batch === "string" ? batch : ""} />
    </main>
  );
}
