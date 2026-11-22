import { NotificationInbox } from "@/components/notifications/inbox";
import { PageHeading } from "@/components/page-heading";
export const metadata = { title: "Notifications", robots: { index: false, follow: false } };
export default function Page() {
  return <main id="main-content" className="site-container section-space">
    <PageHeading eyebrow="LawyerBano / Account" title="Notifications" description="Your purchase confirmations and announcements." />
    <NotificationInbox />
  </main>;
}
