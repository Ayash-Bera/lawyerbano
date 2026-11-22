import Link from "@/components/document-policy-link";
import { notFound } from "next/navigation";
import { PageHeading } from "@/components/page-heading";
import { PublicContentSections } from "@/components/public-policy";
import { findPublicDocument, isPolicySlug, policyDefinitions } from "@/lib/public-policy";
import { loadPublicPolicyContent } from "@/lib/public-policy-config";

export const dynamic = "force-dynamic";
type Props = { params: Promise<{ slug: string; version: string }> };
function validParams({ slug, version }: { slug: string; version: string }) {
  if (!isPolicySlug(slug) || !/^[a-f0-9]{64}$/.test(version)) notFound();
  return { slug, version };
}
export async function generateMetadata({ params }: Props) {
  const { slug } = validParams(await params);
  return { title: `${policyDefinitions[slug].title}: specific version`, robots: { index: false } };
}
export default async function Page({ params }: Props) {
  const { slug, version } = validParams(await params);
  const state = await loadPublicPolicyContent();
  if (state.status === "available" && !findPublicDocument(state, slug, version)) notFound();
  return (
    <main id="main-content" className="site-container section-space">
      <PageHeading eyebrow="Policy version" title={policyDefinitions[slug].title} description="This address identifies one exact content version." />
      <PublicContentSections state={state} kind={slug} version={version} />
      <Link href={`/policies/${slug}`} className="text-link mt-9">Current information</Link>
    </main>
  );
}
