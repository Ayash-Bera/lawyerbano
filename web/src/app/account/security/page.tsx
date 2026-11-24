import { AccountOverview } from "@/components/account";
import { CurrentSessionEntry } from "@/components/current-session-entry";
import { PageHeading } from "@/components/page-heading";
export const metadata = {
  title: "Account security",
  robots: { index: false, follow: false },
};
export default function Page() {
  return (
    <main id="main-content" className="site-container section-space">
      <PageHeading
        eyebrow="LawyerBano / Account"
        title="Account security."
        description="Review your identity details and manage your current session."
      />
      <AccountOverview security />
      <div className="mt-7"><CurrentSessionEntry /></div>
    </main>
  );
}
