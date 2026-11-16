import { Suspense } from "react";
import { Mail, MapPin, Phone, ArrowUpRight } from "lucide-react";
import { api } from "@/lib/api";
import { CallbackForm } from "@/components/callback-form";
import { PageHeading } from "@/components/page-heading";
export const metadata = { title: "Contact & callback" };
export const dynamic = "force-dynamic";
async function CallbackAvailability({ courseSlug }: { courseSlug?: string }) {
  let enabled = false;
  try {
    enabled = (await api.capabilities()).callbacks;
  } catch {
    return <CallbackForm disabled />;
  }
  if (courseSlug) {
    let selectedCourse;
    try {
      selectedCourse = (await api.course(courseSlug)).course;
    } catch {
      return (
        <>
          <p className="mb-5 text-sm text-muted-foreground">
            We could not confirm the selected course. You can still send a
            general enquiry below.
          </p>
          <CallbackForm disabled={!enabled} />
        </>
      );
    }
    return (
      <>
        <p className="mb-5 rounded-lg bg-muted p-4 text-sm">
          Your enquiry is about <strong>{selectedCourse.title}</strong>.
        </p>
        <CallbackForm disabled={!enabled} courseSlug={selectedCourse.slug} />
      </>
    );
  }
  return <CallbackForm disabled={!enabled} />;
}
export default async function ContactPage({
  searchParams,
}: {
  searchParams: Promise<{ course?: string | string[] }>;
}) {
  const query = await searchParams;
  const courseSlug =
    typeof query.course === "string" && query.course.length <= 200
      ? query.course
      : undefined;
  return (
    <main id="main-content" className="site-container section-space">
      <PageHeading
        eyebrow="Let’s talk"
        title="Your next step starts with a question."
        description="Ask about a course, discuss your learning interests, or get help finding your way. We are here to hear from you."
      />
      <div className="grid items-start gap-12 lg:grid-cols-[0.85fr_1.15fr]">
        <div className="space-y-8">
          <div>
            <p className="eyebrow mb-5">Get in touch</p>
            <a href="tel:+919476261576" className="contact-link">
              <Phone />{" "}
              <span>
                +91 9476261576<small>Call LawyerBano</small>
              </span>
              <ArrowUpRight className="ml-auto" />
            </a>
            <a
              href="mailto:lawyerbano.contact@gmail.com"
              className="contact-link"
            >
              <Mail />
              <span className="min-w-0 break-all">
                lawyerbano.contact@gmail.com<small>General enquiries</small>
              </span>
            </a>
          </div>
          <div className="rounded-xl border border-border p-6">
            <h2 className="font-display text-2xl">Already learning with us?</h2>
            <p className="my-3 text-sm leading-7 text-muted-foreground">
              For account and course support, write to our support team.
            </p>
            <a
              href="mailto:support.lawyerbano@gmail.com"
              className="text-sm font-medium underline underline-offset-4 break-all"
            >
              support.lawyerbano@gmail.com
            </a>
          </div>
          <div id="operator" className="scroll-mt-8">
            <div className="mb-3 flex items-center gap-2">
              <MapPin className="size-4 text-[#7d602b]" />
              <h2 className="text-sm font-semibold">DOCTEM INFRA LLP</h2>
            </div>
            <p className="text-sm leading-7 text-muted-foreground">
              S2 SHOP NO 2, PURNIMALAY, 18, H.B. Town, Road No. 4, under Ward
              No. 31 of Panihati Municipality, P.S. Khardah, District North 24
              Parganas, Kol-700110, West Bengal.
            </p>
          </div>
        </div>
        <section id="callback" className="surface scroll-mt-8 p-6 sm:p-9">
          <p className="eyebrow">A conversation, at your pace</p>
          <h2 className="mt-3 font-display text-3xl">
            Request a free callback.
          </h2>
          <p className="mt-3 mb-7 text-sm leading-7 text-muted-foreground">
            Leave your details and tell us what you would like to discuss. We
            will contact you about your enquiry.
          </p>
          <Suspense
            fallback={
              <p role="status" className="py-12 text-sm text-muted-foreground">
                Checking callback availability...
              </p>
            }
          >
            <CallbackAvailability courseSlug={courseSlug} />
          </Suspense>
        </section>
      </div>
    </main>
  );
}
