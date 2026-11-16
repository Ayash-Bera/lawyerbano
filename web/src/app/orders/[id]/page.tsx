import { OrderDetails } from "@/components/checkout";
import { PageHeading } from "@/components/page-heading";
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
    </main>
  );
}
