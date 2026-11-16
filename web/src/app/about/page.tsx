import Link from "next/link";
import { ArrowUpRight, BookOpen, MessagesSquare, Landmark } from "lucide-react";
import { PageHeading } from "@/components/page-heading";
export const metadata = { title: "About us" };
export default function AboutPage() {
  return (
    <main id="main-content">
      <section className="site-container section-space">
        <PageHeading
          eyebrow="About LawyerBano"
          title="The law deserves a closer look."
          description="Legal learning should make room for careful reading, practical questions and thoughtful discussion. That is the idea behind LawyerBano."
        />
        <div className="about-story">
          <div className="editorial-quote">
            <span className="eyebrow">Our perspective</span>
            <p>
              From knowing a provision
              <br />
              to understanding its <em>context.</em>
            </p>
            <Landmark strokeWidth={1} className="mt-8 size-16 text-[#bd9955]" />
          </div>
          <div className="space-y-6 py-4 text-base leading-8 text-muted-foreground">
            <h2 className="font-display text-3xl leading-snug text-foreground">
              A considered approach to legal education.
            </h2>
            <p>
              LawyerBano is a legal education platform for law students,
              early-career advocates and learners who want to explore how law is
              understood and applied.
            </p>
            <p>
              Our course format brings live teaching, batch discussions and
              study resources into one learning journey. You choose an
              individual course and a specific batch, with clear information
              about its schedule and price.
            </p>
            <p>
              We believe that good learning starts with good questions. If you
              are weighing up a course, speak to us about your interests before
              you decide.
            </p>
            <Link href="/contact#callback" className="text-link">
              Start a conversation <ArrowUpRight className="size-4" />
            </Link>
          </div>
        </div>
      </section>
      <section className="border-t border-border bg-[#efebe1]">
        <div className="site-container grid gap-10 py-16 md:grid-cols-3">
          {[
            [
              BookOpen,
              "Study with structure",
              "Follow a course and batch with a defined learning schedule.",
            ],
            [
              MessagesSquare,
              "Make space for questions",
              "Bring course-related questions into the conversation with your instructor.",
            ],
            [
              Landmark,
              "Keep the context",
              "Connect your reading with the practical context of legal work.",
            ],
          ].map(([Icon, title, copy]) => {
            const Glyph = Icon as typeof BookOpen;
            return (
              <div key={String(title)}>
                <Glyph
                  className="mb-5 size-7 text-[#7d602b]"
                  strokeWidth={1.5}
                />
                <h2 className="font-display text-2xl">{String(title)}</h2>
                <p className="mt-3 text-sm leading-7 text-muted-foreground">
                  {String(copy)}
                </p>
              </div>
            );
          })}
        </div>
      </section>
    </main>
  );
}
