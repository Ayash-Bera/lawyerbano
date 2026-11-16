import Link from "next/link";
export default function NotFound() {
  return (
    <main id="main-content" className="site-container section-space">
      <p className="eyebrow">Page not found</p>
      <h1 className="mt-5 font-display text-4xl">
        Let’s get you back on course.
      </h1>
      <p className="mt-5 max-w-xl leading-7 text-muted-foreground">
        This page is unavailable or may have moved. The course catalogue is a
        good place to continue.
      </p>
      <Link href="/courses" className="button-link button-dark mt-8">
        Explore courses
      </Link>
    </main>
  );
}
