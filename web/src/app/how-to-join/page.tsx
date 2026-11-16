import Link from "next/link";
import {
  ArrowUpRight,
  BookOpen,
  CalendarDays,
  Monitor,
  FolderOpen,
} from "lucide-react";
import { PageHeading } from "@/components/page-heading";
export const metadata = { title: "How to join" };
const steps = [
  {
    icon: BookOpen,
    title: "Find a course that fits",
    copy: "Read the course overview and learning information. Ask us a question if you need help deciding.",
    note: "Explore the course catalogue",
  },
  {
    icon: CalendarDays,
    title: "Choose your batch",
    copy: "Check the live schedule, instructors and complete tax-inclusive price. Each purchase is for one selected batch.",
    note: "Clear schedule. One-time payment.",
  },
  {
    icon: Monitor,
    title: "Join the live classroom",
    copy: "Once account access and enrollment are available, your purchased batch will be the place to join scheduled classes and follow your learning.",
    note: "Online enrollment is not available yet.",
  },
  {
    icon: FolderOpen,
    title: "Return to what you learned",
    copy: "The course access term includes five years of your batch’s streamed recordings and downloadable materials, measured from purchase.",
    note: "Keep learning beyond the live class.",
  },
];
export default function HowToJoinPage() {
  return (
    <main id="main-content" className="site-container section-space">
      <PageHeading
        eyebrow="How it works"
        title="A clear path into the classroom."
        description="Understand the course, choose a batch and know what is included before you make a commitment."
      />
      <ol className="steps-list">
        {steps.map(({ icon: Icon, title, copy, note }, index) => (
          <li key={title}>
            <span className="step-number">0{index + 1}</span>
            <div>
              <div className="flex items-center gap-3">
                <Icon className="size-5 text-[#7d602b]" />
                <h2 className="font-display text-2xl sm:text-3xl">{title}</h2>
              </div>
              <p className="mt-4 max-w-2xl leading-7 text-muted-foreground">
                {copy}
              </p>
              <p className="mt-4 text-xs font-semibold tracking-wide text-[#715728]">
                {note}
              </p>
            </div>
          </li>
        ))}
      </ol>
      <div className="help-strip mt-14">
        <div>
          <p className="eyebrow">Ready to explore?</p>
          <h2>Start with the subject that interests you.</h2>
        </div>
        <Link href="/courses" className="button-link button-dark">
          Explore courses <ArrowUpRight className="size-4" />
        </Link>
      </div>
    </main>
  );
}
