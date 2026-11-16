import Link from "next/link";
import Image from "next/image";
import {
  ArrowUpRight,
  BookOpen,
  CalendarDays,
  SearchX,
  WifiOff,
} from "lucide-react";
import { api, type Course } from "@/lib/api";
import { formatDate, formatMoney } from "@/lib/format";
import { Card, CardContent } from "@/components/ui/card";
import { Badge } from "@/components/ui/badge";
import { Skeleton } from "@/components/ui/skeleton";
import { RefreshButton } from "./refresh-button";

function safeImage(value: string) {
  try {
    const url = new URL(value);
    return url.protocol === "https:" ? url.href : undefined;
  } catch {
    return undefined;
  }
}
export function CourseCard({ course }: { course: Course }) {
  const first = course.batches[0];
  const minimum = course.batches.length
    ? Math.min(...course.batches.map((batch) => batch.price_paise))
    : null;
  const image = safeImage(course.image_url);
  return (
    <Card className="course-card group h-full overflow-hidden rounded-xl border-border bg-[#fdfcf8] p-0 shadow-none">
      <Link
        href={`/courses/${encodeURIComponent(course.slug)}`}
        className="course-image"
        tabIndex={-1}
        aria-hidden="true"
      >
        {image ? (
          <Image
            src={image}
            alt=""
            fill
            sizes="(max-width: 768px) 100vw, 33vw"
            unoptimized
            className="object-cover"
          />
        ) : (
          <div className="course-art">
            <BookOpen strokeWidth={1} />
            <span>LAWYERBANO / LEGAL LEARNING</span>
          </div>
        )}
      </Link>
      <CardContent className="flex flex-1 flex-col p-6">
        <Badge
          variant="outline"
          className="mb-4 border-[#d8c7a7] text-[#715728]"
        >
          {first ? "Live online" : "Course overview"}
        </Badge>
        <h3 className="font-display text-2xl leading-snug">
          <Link
            href={`/courses/${encodeURIComponent(course.slug)}`}
            className="hover:underline"
          >
            {course.title}
          </Link>
        </h3>
        <p className="mt-3 flex-1 text-sm leading-6 text-muted-foreground">
          {course.summary}
        </p>
        {first && (
          <p className="mt-5 flex items-start gap-2 text-xs leading-5 text-muted-foreground">
            <CalendarDays className="mt-0.5 size-4 shrink-0" />
            {formatDate(first.starts_at)} IST
          </p>
        )}
        <div className="mt-5 flex items-end justify-between gap-3 border-t border-border pt-5">
          <div>
            {minimum === null ? (
              <p className="text-sm text-muted-foreground">
                New batches to be announced
              </p>
            ) : (
              <>
                <p className="text-lg font-semibold">
                  {course.batches.length > 1 ? "From " : ""}
                  {formatMoney(minimum)}
                </p>
                <p className="mt-1 text-xs text-muted-foreground">
                  One-time, tax inclusive
                </p>
              </>
            )}
          </div>
          <Link
            href={`/courses/${encodeURIComponent(course.slug)}`}
            aria-label={`View ${course.title}`}
            className="round-link"
          >
            <ArrowUpRight className="size-5" />
          </Link>
        </div>
      </CardContent>
    </Card>
  );
}
export function CatalogueSkeleton() {
  return (
    <div
      aria-label="Loading courses"
      role="status"
      className="grid gap-6 md:grid-cols-3"
    >
      {[1, 2, 3].map((item) => (
        <div key={item} className="space-y-4">
          <Skeleton className="h-52 w-full" />
          <Skeleton className="h-6 w-3/4" />
          <Skeleton className="h-4 w-full" />
        </div>
      ))}
    </div>
  );
}
export async function CourseCatalogue({
  q,
  cursor,
  featured = false,
}: {
  q?: string;
  cursor?: string;
  featured?: boolean;
}) {
  let result;
  try {
    result = await api.courses({ q, cursor, limit: featured ? 3 : 20 });
  } catch {
    return (
      <div className="empty-state">
        <WifiOff className="size-7 text-[#7d602b]" />
        <div>
          <h3>We couldn’t load the courses.</h3>
          <p>
            The catalogue is temporarily unavailable. Please try again, or
            contact us for help.
          </p>
        </div>
        <RefreshButton />
      </div>
    );
  }
  if (!result.courses.length)
    return (
      <div className="empty-state">
        {q ? (
          <SearchX className="size-7 text-[#7d602b]" />
        ) : (
          <BookOpen className="size-7 text-[#7d602b]" />
        )}
        <div>
          <h3>
            {q
              ? "No courses match your search."
              : "The next chapter is being prepared."}
          </h3>
          <p>
            {q
              ? "Try another legal topic or clear your search to see all published courses."
              : "There are no published courses to browse yet. Speak with us about your learning interests."}
          </p>
        </div>
        <Link href={q ? "/courses" : "/contact#callback"} className="text-link">
          {q ? "Clear search" : "Talk to us"}{" "}
          <ArrowUpRight className="size-4" />
        </Link>
      </div>
    );
  return (
    <>
      <div className="grid gap-6 md:grid-cols-2 xl:grid-cols-3">
        {result.courses.map((course) => (
          <CourseCard key={course.id} course={course} />
        ))}
      </div>
      {!featured && result.next_cursor && (
        <div className="mt-8 flex justify-center">
          <Link
            className="button-link button-outline"
            href={`/courses?${new URLSearchParams({ ...(q ? { q } : {}), cursor: result.next_cursor })}`}
          >
            Next courses <ArrowUpRight className="size-4" />
          </Link>
        </div>
      )}
    </>
  );
}
