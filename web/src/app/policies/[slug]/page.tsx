import Link from "@/components/document-policy-link";
import { notFound } from "next/navigation";
import { PageHeading } from "@/components/page-heading";
import { PublicContentSections } from "@/components/public-policy";
import { isPolicySlug, policyDefinitions } from "@/lib/public-policy";
import { loadPublicPolicyContent } from "@/lib/public-policy-config";

export const dynamic = "force-dynamic";
function policySlug(slug: string) {
  if (!isPolicySlug(slug)) notFound();
  return slug;
}
export async function generateMetadata({ params }: { params: Promise<{ slug: string }> }) {
  return { title: policyDefinitions[policySlug((await params).slug)].title };
}
export default async function Page({ params }: { params: Promise<{ slug: string }> }) {
  const slug = policySlug((await params).slug);
  const state = await loadPublicPolicyContent();
  return (
    <main id="main-content" className="site-container section-space">
      <PageHeading eyebrow="Information & policies" title={policyDefinitions[slug].title} description="Review the available policy version and its effective date." />
      <PublicContentSections state={state} kind={slug} />
      <Link href="/contact#operator" className="text-link mt-9">Operator and contact details</Link>
    </main>
  );
}
