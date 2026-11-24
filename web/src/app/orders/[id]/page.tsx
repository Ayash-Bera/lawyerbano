import { OrderDetails } from "@/components/checkout";
import { PageHeading } from "@/components/page-heading";
import Link from "@/components/document-policy-link";
import { isCanonicalId } from "@/lib/identifiers";
export const metadata = {
  title: "Your order",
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
        title="Follow your order."
        description="Check payment verification and admission separately, with your original purchase terms in view."
      />
      <OrderDetails id={id} />
      {isCanonicalId(id) && <p className="mt-8"><Link className="text-link" href={`/orders/${id}/review`}>Review recorded purchase evidence</Link></p>}
    </main>
  );
}
