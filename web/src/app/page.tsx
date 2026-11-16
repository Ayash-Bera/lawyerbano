import Link from "next/link";
import { Suspense } from "react";
import {
  ArrowUpRight,
  BookOpen,
  CalendarDays,
  GraduationCap,
  Landmark,
  MessageCircle,
  Scale,
  Video,
} from "lucide-react";
import {
  CourseCatalogue,
  CatalogueSkeleton,
} from "@/components/course-catalogue";

export const dynamic = "force-dynamic";

export default function Home() {
  return (
    <main id="main-content">
      <section className="site-container hero">
        <div>
          <p className="eyebrow">Legal learning. Real understanding.</p>
          <h1>
            Learn the law.
            <br />
            Understand
            <br />
            <em>its practice.</em>
          </h1>
          <p className="hero-copy">
            A space for curious law students and aspiring legal professionals.
            Explore the ideas, skills and everyday questions that bring the law
            to life.
          </p>
          <div className="mt-8 flex flex-wrap gap-3">
            <Link href="/courses" className="button-link button-dark">
              Explore courses <ArrowUpRight className="size-4" />
            </Link>
            <Link href="/how-to-join" className="button-link button-outline">
              How it works
            </Link>
          </div>
          <p className="hero-note">
            <GraduationCap className="size-4 shrink-0" />
            For law students and early-career advocates
          </p>
        </div>
        <div className="hero-art" aria-hidden="true">
          <div className="arch-label">THE PURSUIT OF UNDERSTANDING</div>
          <div className="law-arch">
            <div className="arch-symbol">
              <Scale size={68} strokeWidth={1} />
            </div>
          </div>
          <div className="arch-inner" />
          <div className="arch-caption">
            Knowledge opens doors.<span>LAWYERBANO</span>
          </div>
        </div>
      </section>
      <section className="promise-strip" aria-label="Learning at LawyerBano">
        <div className="site-container">
          <div className="promise-item">
            <Video />
            Live online learning
          </div>
          <div className="promise-item">
            <BookOpen />
            Five years of recordings & materials
          </div>
          <div className="promise-item">
            <CalendarDays />
            One-time course payments
          </div>
        </div>
      </section>
      <section
        className="site-container section-space"
        aria-labelledby="courses-heading"
      >
        <div className="section-heading">
          <div>
            <p className="eyebrow">Find your next step</p>
            <h2 id="courses-heading">Make room for deeper learning.</h2>
            <p>
              Explore our published courses and the batches currently open for
              enrollment.
            </p>
          </div>
          <Link href="/courses" className="text-link">
            View all courses <ArrowUpRight className="size-4" />
          </Link>
        </div>
        <Suspense fallback={<CatalogueSkeleton />}>
          <CourseCatalogue featured />
        </Suspense>
      </section>
      <section className="border-y border-border bg-[#f0ece3] py-16">
        <div className="site-container">
          <div className="section-heading">
            <div>
              <p className="eyebrow">Our approach</p>
              <h2>Go beyond knowing the rule.</h2>
            </div>
            <Link href="/about" className="text-link">
              Get to know LawyerBano <ArrowUpRight className="size-4" />
            </Link>
          </div>
          <div className="approach-grid">
            <article>
              <div className="approach-icon">
                <Landmark strokeWidth={1.3} />
              </div>
              <h3>Start with understanding.</h3>
              <p>
                Build context around legal principles. Connect what you study
                with the questions that give it meaning.
              </p>
            </article>
            <article>
              <div className="approach-icon">
                <MessageCircle strokeWidth={1.3} />
              </div>
              <h3>Bring your questions.</h3>
              <p>
                Learning should leave room for curiosity. Course learning is
                designed around teaching, discussion and reflection.
              </p>
            </article>
            <article>
              <div className="approach-icon">
                <BookOpen strokeWidth={1.3} />
              </div>
              <h3>Return to what matters.</h3>
              <p>
                Revisit course recordings and materials for five years from
                purchase, at a pace that fits your learning.
              </p>
            </article>
          </div>
        </div>
      </section>
      <section className="site-container section-space">
        <div className="help-strip">
          <div>
            <p className="eyebrow">A conversation can help</p>
            <h2>Not sure where to begin?</h2>
            <p className="mt-3 text-sm leading-7 text-muted-foreground">
              Tell us what you want to learn. Request a free callback from our
              team.
            </p>
          </div>
          <Link
            href="/contact#callback"
            className="button-link button-dark shrink-0"
          >
            Request a callback <ArrowUpRight className="size-4" />
          </Link>
        </div>
      </section>
    </main>
  );
}
