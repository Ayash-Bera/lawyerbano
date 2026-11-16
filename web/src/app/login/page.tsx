import { ManagedSignIn } from "@/components/account";
export const metadata = {
  title: "Account access",
  robots: { index: false, follow: false },
};
export default async function LoginPage({
  searchParams,
}: {
  searchParams: Promise<{ return_to?: string; error?: string }>;
}) {
  const params = await searchParams;
  return (
    <main id="main-content" className="site-container section-space">
      <section className="surface mx-auto max-w-xl p-8 text-center sm:p-12">
        <ManagedSignIn returnTo={params.return_to} error={params.error} />
      </section>
    </main>
  );
}
