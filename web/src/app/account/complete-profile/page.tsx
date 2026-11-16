import { ProfileForm } from "@/components/account";
import { PageHeading } from "@/components/page-heading";
export const metadata = {
  title: "Complete your profile",
  robots: { index: false, follow: false },
};
export default async function Page({
  searchParams,
}: {
  searchParams: Promise<{ return_to?: string }>;
}) {
  const { return_to } = await searchParams;
  return (
    <main id="main-content" className="site-container section-space">
      <div className="mx-auto max-w-2xl">
        <PageHeading
          eyebrow="LawyerBano / Account"
          title="A few details before you begin."
          description="Add your name and phone number to complete your LawyerBano profile."
        />
        <ProfileForm returnTo={return_to} />
      </div>
    </main>
  );
}
