import Link from "next/link";
import { LockKeyhole, ArrowUpRight } from "lucide-react";
export const metadata = {
  title: "Account access",
  robots: { index: false, follow: false },
};
export default function LoginPage() {
  return (
    <main id="main-content" className="site-container section-space">
      <section className="surface mx-auto max-w-xl p-8 text-center sm:p-12">
        <LockKeyhole
          className="mx-auto mb-7 size-10 text-[#7d602b]"
          strokeWidth={1.5}
        />
        <p className="eyebrow">Your LawyerBano account</p>
        <h1 className="mt-4 font-display text-4xl">
          Account access is not available yet.
        </h1>
        <p className="mt-6 text-sm leading-7 text-muted-foreground">
          Sign-in and online enrollment are being prepared. You can explore
          published courses or contact the team without creating an account.
        </p>
        <Link href="/courses" className="button-link button-dark mt-8">
          Explore courses <ArrowUpRight className="size-4" />
        </Link>
        <Link href="/contact" className="text-link mt-6 block">
          Contact LawyerBano
        </Link>
        <p className="mt-8 border-t border-border pt-6 text-xs leading-6 text-muted-foreground">
          No account, payment or course access is created on this page.
        </p>
      </section>
    </main>
  );
}
