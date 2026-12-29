"use client";
import Link from "./document-policy-link";
import { ArrowUpRight } from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import { PageHeading } from "./page-heading";
import { SessionGate, RequestError, roleNames, SignOutButton } from "./account";
import { useSession } from "./session-provider";
import { StaffList, StaffPermissions, UnavailableFeature } from "./staff";
import { CatalogueAdmin } from "./catalogue-admin";
import { AssessmentAdmin } from "./assessments/admin";
import { StaffRefunds } from "./finance-refunds";
import { FinanceReports, Disputes } from "./finance-reports";
import { Documents } from "./finance-documents";
import { LiveSchedule } from "./live-schedule";
import { LiveClassPage } from "./live-class";
import { LiveHosts } from "./live-hosts";
import { DiscussionWorkspace } from "./discussions";
import { AnnouncementWorkspace } from "./announcements";
import { FollowupWorkspace } from "./followup";
import { NotificationNavigationLink } from "./notification-workspace";
import { CourseworkOverview } from "./coursework-overview";
import { CourseworkRoute } from "./coursework-route";
import { RecordingsEntry } from "./recordings-entry";
import { TeachingOverview } from "./teaching/overview";
import { TeachingRoster } from "./teaching/roster";
import { AttendanceEntry, AttendanceNavigationLink } from "./attendance-workspace";
import { OperationsMonitoring } from "./operations-monitoring";
import { OperationsHeldEntry } from "./operations-held-entry";
import { CertificatesRoute } from "./certificates-route";
import { useWorkspaceCapabilities } from "./use-workspace-capabilities";
import { Badge } from "./ui/badge";
import { buttonVariants } from "./ui/button";
const spaces = {
  student: {
    name: "Your learning space",
    base: "/learn",
    links: [
      ["My courses", ""],
      ["Schedule", "/schedule"],
      ["Recordings", "/recordings"],
      ["Materials", "/materials"],
      ["Assignments", "/assignments"],
      ["Questions", "/questions"],
      ["Announcements", "/announcements"],
      ["Certificates", "/certificates"],
    ],
  },
  instructor: {
    name: "Instructor workspace",
    base: "/teach",
    links: [
      ["Overview", ""],
      ["My batches", "/batches"],
      ["Schedule", "/schedule"],
      ["Recordings", "/recordings"],
      ["Assignments", "/assignments"],
      ["Materials", "/materials"],
      ["Questions", "/questions"],
      ["Announcements", "/announcements"],
    ],
  },
  staff: {
    name: "Staff workspace",
    base: "/staff",
    links: [
      ["Overview", ""],
      ["Students", "/students"],
      ["Purchases", "/purchases"],
      ["Contacts", "/leads"],
      ["Events", "/events"],
      ["Courses", "/courses"],
      ["Materials", "/materials"],
      ["Assignments", "/assignments"],
      ["Schedule", "/schedule"],
      ["Meeting hosts", "/live-hosts"],
      ["Recordings", "/recordings"],
      ["Questions", "/questions"],
      ["Announcements", "/announcements"],
      ["Permissions", "/permissions"],
      ["Refunds", "/refunds"],
      ["Finance", "/finance"],
      ["Disputes", "/disputes"],
      ["Documents", "/documents"],
      ["Exports", "/exports"],
      ["Certificates", "/certificates"],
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
  const { state } = useSession();
  const space = spaces[role];
  const current = section.length ? "/" + section.join("/") : "";
  const rosterRoute = role === "instructor" && section[0] === "batches" && (
    (section.length === 3 && section[2] === "roster") ||
    (section.length === 5 && section[2] === "classes" && section[4] === "roster")
  );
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
      <SessionGate
        returnTo={space.base + current}
        roles={
          role === "staff"
            ? current === "/operations"
              ? ["super_admin"]
              : current === "/leads"
                ? ["super_admin", "admin", "instructor"]
                : ["super_admin", "admin"]
            : role === "instructor"
              ? section.length === 0 || rosterRoute
                ? ["super_admin", "admin", "instructor"]
                : ["super_admin", "instructor"]
              : undefined
        }
      >
        {state.status === "authenticated" && (
          <div className="mb-6 flex flex-wrap items-center justify-between gap-4">
            <Badge variant="secondary">
              {roleNames[state.me.account.role]}
            </Badge>
            <SignOutButton />
          </div>
        )}
        <div className="workspace">
          <nav
            aria-label={`${role} workspace navigation`}
            className="workspace-nav"
          >
            <NotificationNavigationLink />
            <AttendanceNavigationLink space={role} />
            {role === "staff" && state.status === "authenticated" && state.me.account.role === "super_admin" && <Link href="/staff/assessments" aria-current={current === "/assessments" ? "page" : undefined}>Assessment catalogue</Link>}
            {role === "staff" && state.status === "authenticated" && state.me.account.role === "super_admin" && <OperationsNavigationLink current={current === "/operations"} />}
            {role === "staff" && state.status === "authenticated" && state.me.account.role !== "instructor" && <TeachingNavigationLink />}
            {role === "instructor" && (
              <>
                <Link href="/staff/exports">Financial exports</Link>
                <InstructorContactExports />
              </>
            )}
            {role === "staff" && state.status === "authenticated" && state.me.account.role === "instructor" && (
              <Link href="/teach">Instructor workspace</Link>
            )}
            {space.links
              .filter(([, path]) => role !== "staff" || state.status !== "authenticated" || state.me.account.role !== "instructor" || path === "/leads")
              .filter(
                ([, path]) =>
                  (path !== "/permissions" &&
                    path !== "/events" &&
                    !(role === "staff" && path === "/questions")) ||
                  (state.status === "authenticated" &&
                    state.me.account.role === "super_admin"),
              )
              .map(([label, path]) => (
                <Link
                  key={path}
                  href={space.base + path}
                  aria-current={current === path ? "page" : undefined}
                >
                  {label}
                </Link>
              ))}
          </nav>
          <div className="min-w-0">
            {(role === "student" || role === "instructor") && section.length === 0 ? (
              <div className="space-y-8">
                {(role === "student" || (state.status === "authenticated" && state.me.account.role === "instructor")) && <WorkspaceCoursework role={role} />}
                {role === "instructor" && <WorkspaceTeaching />}
              </div>
            ) : section[0] === "materials" || section[0] === "assignments" ? (
              <CourseworkRoute space={role} section={section} />
            ) : role === "student" && current === "/certificates" ? (
              <CertificatesRoute />
            ) : role === "staff" && current === "/certificates" ? (
              <CertificatesRoute staff />
            ) : section[0] === "recordings" ? (
              <RecordingsEntry scope={role === "student" ? "learn" : role === "instructor" ? "teach" : "staff"} section={section} />
            ) : rosterRoute ? (
              <WorkspaceTeaching batchId={section[1]} classId={section.length === 5 ? section[3] : undefined} />
            ) : section[0] === "attendance" && (section.length === 1 || (role !== "student" && section.length === 2)) ? (
              <AttendanceEntry space={role} classId={section[1]} />
            ) : role === "staff" && current === "/operations" ? (
              <WorkspaceOperations />
            ) : (section[0] === "questions" && section.length <= 3) ||
            (section[0] === "announcements" && section.length === 1) ? (
              <SessionGate
                returnTo={space.base + current}
                roles={role === "student"
                  ? ["student"]
                  : role === "instructor"
                    ? ["instructor", "super_admin"]
                    : section[0] === "questions"
                      ? ["super_admin"]
                      : ["super_admin", "admin"]}
              >
                <WorkspaceProduct
                  role={role}
                  resource={section[0] === "questions" ? "questions" : "announcements"}
                  batchId={section[1]}
                  questionId={section[2]}
                />
              </SessionGate>
            ) : section[0] === "schedule" && section.length <= 2 ? (
              section[1] ? (
                <LiveClassPage id={section[1]} space={role} />
              ) : (
                <LiveSchedule space={role} />
              )
            ) : role === "staff" &&
              section[0] === "live-hosts" &&
              section.length <= 2 ? (
              <LiveHosts id={section[1]} />
            ) : role === "staff" &&
              section[0] === "refunds" &&
              section.length <= 2 ? (
              <StaffRefunds id={section[1]} />
            ) : role === "staff" && current === "/finance" ? (
              <FinanceReports />
            ) : role === "staff" &&
              section[0] === "disputes" &&
              section.length <= 2 ? (
              <Disputes id={section[1]} />
            ) : role === "staff" &&
              section[0] === "documents" &&
              section.length <= 2 ? (
              <Documents documentId={section[1]} />
            ) : role === "staff" && current === "/students" ? (
              <StaffList kind="students" />
            ) : role === "staff" && section.length === 1 &&
              (section[0] === "leads" || section[0] === "purchases" || section[0] === "events") ? (
              <SessionGate returnTo={space.base + current} roles={section[0] === "events" ? ["super_admin"]
                : section[0] === "leads" ? ["super_admin", "admin", "instructor"] : ["super_admin", "admin"]}>
                <WorkspaceFollowup view={section[0]} />
              </SessionGate>
            ) : role === "staff" && current === "/assessments" ? (
              <AssessmentAdmin />
            ) : role === "staff" && current === "/permissions" ? (
              <StaffPermissions />
            ) : role === "staff" &&
              section[0] === "courses" &&
              section.length <= 2 ? (
              <CatalogueAdmin courseId={section[1]} />
            ) : role === "staff" &&
              section[0] === "batches" &&
              section.length === 2 ? (
              <CatalogueAdmin batchId={section[1]} />
            ) : role === "instructor" && current === "/batches" ? (
              <CatalogueAdmin instructor />
            ) : role === "staff" && current === "" ? (
              <section className="surface p-7 sm:p-9">
                <p className="eyebrow">Staff overview</p>
                <h2 className="mt-4 font-display text-3xl">
                  Review the people behind the learning.
                </h2>
                <p className="mt-5 text-sm leading-7 text-muted-foreground">
                  Student and contact lists are view-only. Only super admin can
                  change roles, account access and scoped permissions.
                </p>
                <div className="mt-7 flex flex-wrap gap-3">
                  <Link className={buttonVariants()} href="/staff/students">
                    View students <ArrowUpRight />
                  </Link>
                  <Link
                    className={buttonVariants({ variant: "outline" })}
                    href="/staff/leads"
                  >
                    View contacts
                  </Link>
                </div>
              </section>
            ) : (
              <UnavailableFeature
                title={
                  role === "student"
                    ? "Learning resources are not available yet."
                    : role === "instructor"
                      ? "Assigned teaching resources are not available yet."
                      : "This staff feature is not available yet."
                }
                description={
                  role === "instructor"
                    ? "Your current account and scoped permissions are available under My account. Assigned rosters, classes and teaching resources will appear only when their protected services are ready."
                    : "This view does not yet load private course, purchase or learning records. Your account details are available under My account."
                }
              />
            )}
          </div>
        </div>
      </SessionGate>
    </main>
  );
}

function WorkspaceCoursework({ role }: { role: "student" | "instructor" }) {
  const { controller, capabilities } = useWorkspaceCapabilities();
  if (capabilities.isPending || capabilities.isFetching)
    return <p role="status">Checking coursework availability...</p>;
  if (capabilities.isError)
    return <RequestError error={capabilities.error} retry={() => void capabilities.refetch()} />;
  if (!capabilities.data.coursework)
    return <UnavailableFeature title="Coursework is not available yet." description="Your batches will appear when their protected service is ready." />;
  return <CourseworkOverview space={role} client={controller.client.coursework} resources={{ questions: capabilities.data.discussions }} />;
}

function WorkspaceOperations() {
  const { controller, capabilities } = useWorkspaceCapabilities();
  if (capabilities.isPending || capabilities.isFetching)
    return <p role="status">Checking operational monitoring availability...</p>;
  if (capabilities.isError)
    return <RequestError error={capabilities.error} retry={() => void capabilities.refetch()} />;
  if (!capabilities.data.operations)
    return <UnavailableFeature title="Operational monitoring is unavailable." description="Current operational evidence will appear when this protected service is available." />;
  return <div className="space-y-8">
    <OperationsMonitoring client={controller.client.operations} />
    <OperationsHeldEntry />
  </div>;
}

function OperationsNavigationLink({ current }: { current: boolean }) {
  const { capabilities } = useWorkspaceCapabilities();
  if (capabilities.isPending || capabilities.isFetching || capabilities.isError || !capabilities.data?.operations) return null;
  return <Link href="/staff/operations" aria-current={current ? "page" : undefined}>Operations</Link>;
}

function WorkspaceTeaching({ batchId, classId }: { batchId?: string; classId?: string }) {
  const { controller, capabilities } = useWorkspaceCapabilities();
  if (capabilities.isPending || capabilities.isFetching)
    return <p role="status">Checking teaching roster availability...</p>;
  if (capabilities.isError)
    return <RequestError error={capabilities.error} retry={() => void capabilities.refetch()} />;
  if (!capabilities.data.instructor_roster)
    return <UnavailableFeature title="Teaching rosters are not available yet." description="Your current batch and class rosters will appear when their protected service is ready." />;
  return batchId
    ? <TeachingRoster client={controller.client.teaching} batchId={batchId} classId={classId} />
    : <TeachingOverview client={controller.client.teaching} />;
}

function TeachingNavigationLink() {
  const { capabilities } = useWorkspaceCapabilities();
  if (capabilities.isFetching || capabilities.isError || !capabilities.data?.instructor_roster) return null;
  return <Link href="/teach">Teaching rosters</Link>;
}

function WorkspaceProduct({
  role,
  resource,
  batchId,
  questionId,
}: {
  role: keyof typeof spaces;
  resource: "questions" | "announcements";
  batchId?: string;
  questionId?: string;
}) {
  const { controller, capabilities } = useWorkspaceCapabilities();
  const title = resource === "questions" ? "Questions" : "Announcements";
  if (capabilities.isPending || capabilities.isFetching)
    return <p role="status">Checking {title} availability...</p>;
  if (capabilities.isError)
    return <RequestError error={capabilities.error} retry={() => void capabilities.refetch()} />;
  if (!capabilities.data[resource === "questions" ? "discussions" : "announcements"])
    return <UnavailableFeature title={`${title} are not available yet.`} description={`${title} will appear when their protected service is ready.`} />;
  if (resource === "announcements")
    return <AnnouncementWorkspace space={role} client={controller.client.announcements} />;
  return <DiscussionWorkspace space={role} client={controller.client.discussions} batchId={batchId} questionId={questionId} />;
}

function WorkspaceFollowup({ view }: { view: "leads" | "purchases" | "events" }) {
  const { controller, capabilities } = useWorkspaceCapabilities();
  if (capabilities.isPending || capabilities.isFetching)
    return <p role="status">Checking follow-up availability...</p>;
  if (capabilities.isError)
    return <RequestError error={capabilities.error} retry={() => void capabilities.refetch()} />;
  if (!capabilities.data.followup)
    return <UnavailableFeature title="Follow-up tools are not available yet." description="Contact, purchase and event tools will appear when their protected service is ready." />;
  return <FollowupWorkspace client={controller.client.followup} view={view} />;
}

function InstructorContactExports() {
  const { state, controller, identity, capabilities } = useWorkspaceCapabilities();
  const scopes = useQuery({
    queryKey: ["followup", identity, "scopes"],
    queryFn: () => controller.request(() => controller.client.followup.scopes()),
    enabled: state.status === "authenticated" && capabilities.data?.followup === true,
  });
  if (capabilities.isFetching || capabilities.isError || !capabilities.data?.followup || scopes.isFetching || scopes.isError || !scopes.data?.export.length) return null;
  return <Link href="/staff/leads">Contact exports</Link>;
}
