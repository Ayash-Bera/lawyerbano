import Link from "next/link";
import { LockKeyhole, ArrowUpRight } from "lucide-react";
import { PageHeading } from "./page-heading";
const spaces = {
  student: {
    name: "Your learning space",
    base: "/learn",
    links: [
      ["My courses", ""],
      ["Schedule", "/schedule"],
      ["Materials", "/materials"],
      ["Assignments", "/assignments"],
      ["Questions", "/questions"],
      ["Certificates", "/certificates"],
    ],
  },
  instructor: {
    name: "Instructor workspace",
    base: "/teach",
    links: [
      ["Overview", ""],
      ["My batches", "/batches"],
      ["Assignments", "/assignments"],
      ["Materials", "/materials"],
      ["Questions", "/questions"],
    ],
  },
  staff: {
    name: "Staff workspace",
    base: "/staff",
    links: [
      ["Overview", ""],
      ["Students", "/students"],
      ["Purchases", "/purchases"],
      ["Enquiries", "/leads"],
      ["Courses", "/courses"],
      ["Schedule", "/schedule"],
      ["Permissions", "/permissions"],
    ],
  },
};
export function WorkspaceShell({
  role,
  section = [],
}: {
  role: keyof typeof spaces;
  section?: string[];
}) {
  const space = spaces[role];
  const current = section.length ? "/" + section.join("/") : "";
  return (
    <main id="main-content" className="site-container section-space">
      <PageHeading
        eyebrow="LawyerBano / Account"
        title={space.name}
        description={
          role === "student"
            ? "Your purchased batches and learning resources belong in one place."
            : "A dedicated space for your assigned work and permitted actions."
        }
      />
      <div className="workspace">
        <nav
          aria-label={`${role} workspace navigation`}
          className="workspace-nav"
        >
          {space.links.map(([label, path]) => (
            <Link
              key={path}
              href={space.base + path}
              aria-current={current === path ? "page" : undefined}
            >
              {label}
            </Link>
          ))}
        </nav>
        <section className="surface flex flex-col items-center justify-center px-6 py-16 text-center">
          <span className="mb-6 grid size-16 place-items-center rounded-full bg-secondary">
            <LockKeyhole className="size-7 text-[#7d602b]" strokeWidth={1.5} />
          </span>
          <h2 className="font-display text-3xl">Your account comes first.</h2>
          <p className="mt-5 max-w-md text-sm leading-7 text-muted-foreground">
            Sign in is required to access this workspace. Account access is not
            available yet, and no private learning or staff information is
            displayed here.
          </p>
          <Link href="/login" className="button-link button-dark mt-7">
            Account access <ArrowUpRight className="size-4" />
          </Link>
          <Link href="/courses" className="text-link mt-5">
            Browse public courses
          </Link>
        </section>
      </div>
    </main>
  );
}
