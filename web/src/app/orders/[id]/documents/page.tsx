import { Documents } from "@/components/finance-documents";
import { PageHeading } from "@/components/page-heading";
export const metadata = {
  title: "Purchase documents",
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
        title="Your purchase documents."
        description="View issued invoice and credit note records, including their current download status."
      />
      <Documents orderId={id} />
    </main>
  );
}
