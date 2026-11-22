import { Suspense } from "react";
import { api } from "@/lib/api";
import { CallbackForm } from "@/components/callback-form";
import { PageHeading } from "@/components/page-heading";
import { PublicOperatorDetails, PublicSupportContact } from "@/components/public-policy";
import { loadPublicPolicyContent } from "@/lib/public-policy-config";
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
      <CallbackForm
        disabled={!enabled}
        courseSlug={selectedCourse.slug}
        courseTitle={selectedCourse.title}
      />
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
  const state = await loadPublicPolicyContent();
  const courseSlug =
    typeof query.course === "string" && query.course.length <= 200
      ? query.course
      : undefined;
  return (
    <main id="main-content" className="site-container section-space">
      <PageHeading
        eyebrow="Contact"
        title="Contact and course enquiries."
        description="Review the available operator details and check callback availability below."
      />
      <div className="grid items-start gap-12 lg:grid-cols-[0.85fr_1.15fr]">
        <div className="space-y-8">
          <PublicOperatorDetails state={state} />
          <div className="rounded-xl border border-border p-6">
            <h2 className="font-display text-2xl">Already learning with us?</h2>
            <p className="my-3 text-sm leading-7 text-muted-foreground">
              Use the approved support contact when it is available.
            </p>
            <PublicSupportContact state={state} />
          </div>
        </div>
        <section id="callback" className="surface scroll-mt-8 p-6 sm:p-9">
          <p className="eyebrow">A conversation, at your pace</p>
          <h2 className="mt-3 font-display text-3xl">
            Request a free callback.
          </h2>
          <p className="mt-3 mb-7 text-sm leading-7 text-muted-foreground">
            If callback requests are available below, leave your details for
            the team to consider your enquiry. A request does not reserve an appointment.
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
