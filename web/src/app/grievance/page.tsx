import Link from "@/components/document-policy-link";
import { PageHeading } from "@/components/page-heading";
import { PublicContentSections } from "@/components/public-policy";
import { loadPublicPolicyContent } from "@/lib/public-policy-config";
export const metadata = { title: "Grievance support" };
export const dynamic = "force-dynamic";
export default async function Page() {
  const state = await loadPublicPolicyContent();
  return (
    <main id="main-content" className="site-container section-space">
      <PageHeading eyebrow="Support" title="Raise a concern." description="Review the designated grievance contact and process when available." />
      <PublicContentSections state={state} kind="grievance" />
      <p className="mt-6 max-w-3xl text-sm leading-7 text-muted-foreground">General support is separate from a designated grievance officer. No response deadline or legal process is stated without approved information.</p>
      <Link href="/support" className="text-link mt-5">General support information</Link>
    </main>
  );
}
