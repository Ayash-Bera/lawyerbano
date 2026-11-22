import { NotificationPreferences } from "@/components/notifications/inbox";
import { PageHeading } from "@/components/page-heading";
export const metadata = { title: "Notification preferences", robots: { index: false, follow: false } };
export default function Page() {
  return <main id="main-content" className="site-container section-space">
    <PageHeading eyebrow="LawyerBano / Account" title="Notification preferences" description="Choose whether to receive promotional notifications in your inbox." />
    <NotificationPreferences />
  </main>;
}
