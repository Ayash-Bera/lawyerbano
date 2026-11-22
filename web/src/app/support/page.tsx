import Link from "@/components/document-policy-link";
import { PageHeading } from "@/components/page-heading";
import { PublicContentSections, PublicSupportContact } from "@/components/public-policy";
import { loadPublicPolicyContent } from "@/lib/public-policy-config";
export const metadata = { title: "Help & support" };
export const dynamic = "force-dynamic";
export default async function SupportPage() {
  const state = await loadPublicPolicyContent();
  return (
    <main id="main-content" className="site-container section-space">
      <PageHeading eyebrow="Help & support" title="Help with your learning." description="Technical support, accessibility assistance and course enquiries." />
      <PublicContentSections state={state} kind="support" />
      <section className="surface mt-6 max-w-3xl p-7">
        <h2 className="font-display text-2xl">Contact and enquiries</h2>
        <p className="my-4 text-sm leading-7 text-muted-foreground">When requesting help, describe the page and device involved. Do not send passwords, payment credentials or private case documents.</p>
        <PublicSupportContact state={state} />
        <p className="mt-4"><Link href="/contact#callback" className="text-link">Check callback availability</Link></p>
        <p className="mt-4"><Link href="/grievance" className="text-link">Grievance information</Link></p>
      </section>
    </main>
  );
}
