import Link from "next/link";
import { FinanceExports } from "@/components/finance-exports";
import { PageHeading } from "@/components/page-heading";
export const metadata = {
  title: "Financial exports",
  robots: { index: false, follow: false },
};
export default function Page() {
  return (
    <main id="main-content" className="site-container section-space">
      <PageHeading
        eyebrow="LawyerBano / Permitted work"
        title="Export within your scope."
        description="Current export grants control which financial records your account can request."
      />
      <Link className="text-link mb-6 inline-block" href="/account">
        Back to your account
      </Link>
      <FinanceExports />
    </main>
  );
}
