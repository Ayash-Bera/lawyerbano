import { Suspense } from "react";
import { Search, ArrowUpRight } from "lucide-react";
import Link from "next/link";
import {
  CourseCatalogue,
  CatalogueSkeleton,
} from "@/components/course-catalogue";
import { PageHeading } from "@/components/page-heading";
import { Input } from "@/components/ui/input";
import { Button } from "@/components/ui/button";
export const metadata = { title: "Courses" };
export default async function CoursesPage({
  searchParams,
}: {
  searchParams: Promise<{ q?: string; cursor?: string }>;
}) {
  const params = await searchParams;
  const q = typeof params.q === "string" ? params.q.slice(0, 200) : "";
  const cursor = typeof params.cursor === "string" ? params.cursor : undefined;
  return (
    <main id="main-content">
      <section className="site-container section-space">
        <PageHeading
          eyebrow="The course catalogue"
          title="Make room for your next chapter."
          description="Explore published courses and choose the batch that fits your learning. Every available offer shows its schedule and full one-time price."
        />
        <div className="catalogue-toolbar">
          <form action="/courses" className="flex w-full max-w-xl gap-3">
            <div className="relative flex-1">
              <label htmlFor="course-search" className="sr-only">
                Search courses
              </label>
              <Search className="absolute top-3.5 left-4 size-4 text-muted-foreground" />
              <Input
                id="course-search"
                name="q"
                defaultValue={q}
                maxLength={200}
                placeholder="Search by course or legal topic"
                className="h-12 bg-white pl-11"
              />
            </div>
            <Button type="submit" className="min-h-12 px-6">
              Search
            </Button>
          </form>
          {q && (
            <Link
              href="/courses"
              className="text-sm underline underline-offset-4"
            >
              Clear search
            </Link>
          )}
          <span className="text-xs text-muted-foreground">
            Live online · Individual courses
          </span>
        </div>
        <Suspense key={q + cursor} fallback={<CatalogueSkeleton />}>
          <CourseCatalogue q={q} cursor={cursor} />
        </Suspense>
      </section>
      <section className="site-container pb-20">
        <div className="help-strip">
          <div>
            <p className="eyebrow">A little guidance</p>
            <h2>Not sure where to begin?</h2>
          </div>
          <Link href="/contact#callback" className="button-link button-dark">
            Ask for a callback <ArrowUpRight className="size-4" />
          </Link>
        </div>
      </section>
    </main>
  );
}
