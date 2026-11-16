import { AccountOverview } from "@/components/account";
import { AccountOrders } from "@/components/checkout";
import { PageHeading } from "@/components/page-heading";
export const metadata = {
  title: "Your account",
  robots: { index: false, follow: false },
};
export default function Page() {
  return (
    <main id="main-content" className="site-container section-space">
      <PageHeading
        eyebrow="LawyerBano / Account"
        title="Your account, your next step."
        description="Manage your details and find the workspace for your learning or teaching."
      />
      <AccountOverview />
      <AccountOrders />
    </main>
  );
}
