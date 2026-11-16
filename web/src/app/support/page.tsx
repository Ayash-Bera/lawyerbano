import Link from "next/link";
import { ArrowUpRight } from "lucide-react";
import { PageHeading } from "@/components/page-heading";
export const metadata = { title: "Help & support" };
export default function SupportPage() {
  return (
    <main id="main-content" className="site-container section-space">
      <PageHeading
        eyebrow="Help & support"
        title="Let’s find a way forward."
        description="For course questions, account support or accessibility assistance, contact the LawyerBano team."
      />
      <div className="grid gap-6 md:grid-cols-2">
        <section id="accessibility-technical-support" className="surface p-8">
          <h2 className="font-display text-2xl">
            Technical & accessibility support
          </h2>
          <p className="mt-4 text-sm leading-7 text-muted-foreground">
            Tell us which page or feature you need help with and the device or
            browser you use. Please avoid sending passwords, payment credentials
            or private case documents.
          </p>
          <a
            href="mailto:support.lawyerbano@gmail.com"
            className="text-link mt-6 break-all"
          >
            support.lawyerbano@gmail.com{" "}
            <ArrowUpRight className="size-4 shrink-0" />
          </a>
        </section>
        <section className="surface p-8">
          <h2 className="font-display text-2xl">Course enquiries</h2>
          <p className="mt-4 text-sm leading-7 text-muted-foreground">
            Ask about published courses, batch schedules and what is included. A
            callback request is free and does not reserve an appointment.
          </p>
          <Link href="/contact#callback" className="text-link mt-6">
            Request a callback <ArrowUpRight className="size-4" />
          </Link>
        </section>
      </div>
      <p className="mt-8 text-sm text-muted-foreground">
        Account access and online enrollment are not available yet.
      </p>
    </main>
  );
}
