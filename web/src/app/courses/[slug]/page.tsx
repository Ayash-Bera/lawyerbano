import Link from "next/link";
import { notFound } from "next/navigation";
import { ArrowLeft, BookOpen, Clock3, MessageSquare } from "lucide-react";
import { api, ApiError } from "@/lib/api";
import { BatchPicker } from "@/components/batch-picker";
import { RefreshButton } from "@/components/refresh-button";
export const metadata = { title: "Course details" };
export default async function CoursePage({
  params,
}: {
  params: Promise<{ slug: string }>;
}) {
  const { slug } = await params;
  let course;
  let checkoutAvailable = false;
  try {
    const [detail, capabilities] = await Promise.all([
      api.course(slug),
      api.capabilities().catch(() => undefined),
    ]);
    course = detail.course;
    checkoutAvailable = capabilities?.checkout === true;
  } catch (error) {
    if (error instanceof ApiError && error.status === 404) notFound();
    return (
      <main id="main-content" className="site-container section-space">
        <Link href="/courses" className="text-link">
          <ArrowLeft className="size-4" />
          All courses
        </Link>
        <div className="empty-state mt-10">
          <div>
            <h1 className="font-display text-3xl">
              This course is temporarily unavailable.
            </h1>
            <p>
              We couldn’t retrieve its current details. Please try again before
              making any course decision.
            </p>
          </div>
          <RefreshButton />
        </div>
      </main>
    );
  }
  return (
    <main id="main-content" className="site-container section-space">
      <Link href="/courses" className="text-link mb-10">
        <ArrowLeft className="size-4" />
        All courses
      </Link>
      <div className="grid items-start gap-12 lg:grid-cols-[1.45fr_1fr]">
        <div>
          <p className="eyebrow">Legal learning / Course overview</p>
          <h1 className="mt-5 font-display text-4xl leading-tight sm:text-5xl">
            {course.title}
          </h1>
          <p className="mt-6 text-lg leading-8 text-muted-foreground">
            {course.summary}
          </p>
          <div className="my-9 grid gap-3 border-y border-border py-6 text-sm sm:grid-cols-3">
            <span className="flex items-center gap-2">
              <BookOpen className="size-4" />
              Live online classes
            </span>
            <span className="flex items-center gap-2">
              <Clock3 className="size-4" />
              5-year resource access
            </span>
            <span className="flex items-center gap-2">
              <MessageSquare className="size-4" />
              Batch Q&A
            </span>
          </div>
          <h2 className="font-display text-3xl">About this course</h2>
          <p className="mt-5 whitespace-pre-line leading-8 text-muted-foreground">
            {course.description}
          </p>
          <div className="mt-10 rounded-xl bg-[#eee8db] p-6">
            <h2 className="font-semibold">Know what your purchase includes</h2>
            <p className="mt-3 text-sm leading-7">
              A purchase covers live classes in one selected batch, plus that
              batch’s recordings and materials for five years from purchase.
              Future batches are purchased separately.
            </p>
            <p className="mt-3 text-sm leading-7">
              Certificates are based on attendance, with presence in at least
              45% of held classes and at least 45% of each qualifying class’s
              actual duration. Assignment marks do not determine eligibility.
            </p>
            <Link href="/policies/refunds" className="text-link mt-4">
              Refund information
            </Link>
          </div>
        </div>
        <aside className="lg:sticky lg:top-8">
          <BatchPicker
            key={course.id}
            batches={course.batches}
            courseSlug={course.slug}
            checkoutAvailable={checkoutAvailable}
          />
        </aside>
      </div>
    </main>
  );
}
