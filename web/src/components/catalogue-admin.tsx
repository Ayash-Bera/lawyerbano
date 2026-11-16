"use client";
import { useState } from "react";
import Link from "next/link";
import { useQuery } from "@tanstack/react-query";
import {
  reasonSchema,
  type CatalogueFilters,
  type StaffBatch,
  type StaffCourse,
} from "@/lib/catalogue-contract";
import { formatDate, formatMoney } from "@/lib/format";
import { useSession } from "./session-provider";
import { RequestError, SessionGate } from "./account";
import { UnavailableFeature } from "./staff";
import {
  CatalogueFeedback,
  MutationForm,
  PublicationBlockers,
  formText,
  useCatalogueActions,
  type CatalogueActions,
} from "./catalogue-controls";
import {
  AssignmentForm,
  BatchForm,
  CourseForm,
  PolicyForm,
  PriceForm,
} from "./catalogue-forms";
import { Badge } from "./ui/badge";
import { Button, buttonVariants } from "./ui/button";
import { Input } from "./ui/input";
import { Label } from "./ui/label";
import { NativeSelect, NativeSelectOption } from "./ui/native-select";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "./ui/table";

export function CatalogueAdmin({
  courseId,
  batchId,
  instructor = false,
}: {
  courseId?: string;
  batchId?: string;
  instructor?: boolean;
}) {
  const { state } = useSession();
  const identity =
    state.status === "authenticated" ? state.me.account : undefined;
  return (
    <SessionGate roles={instructor ? ["instructor"] : ["super_admin", "admin"]}>
      <CatalogueAvailability instructor={instructor}>
        <div
          key={`${identity?.id}:${identity?.role}:${identity?.revision}:${courseId ?? batchId ?? "list"}`}
        >
          {batchId && !instructor ? (
            <BatchDetail id={batchId} />
          ) : courseId && !instructor ? (
            <CourseDetail id={courseId} />
          ) : (
            <CourseList instructor={instructor} />
          )}
        </div>
      </CatalogueAvailability>
    </SessionGate>
  );
}

function CatalogueAvailability({
  children,
  instructor,
}: {
  children: React.ReactNode;
  instructor: boolean;
}) {
  const { controller } = useSession();
  const query = useQuery({
    queryKey: ["capabilities"],
    queryFn: () => controller.client.capabilities(),
  });
  if (query.isPending)
    return (
      <p role="status" className="p-6">
        Checking catalogue access...
      </p>
    );
  if (query.isError)
    return (
      <RequestError error={query.error} retry={() => void query.refetch()} />
    );
  if (
    !(instructor ? query.data.instructor_catalogue : query.data.staff_catalogue)
  )
    return (
      <UnavailableFeature
        title="Course administration is not available yet."
        description="Catalogue access requires a configured account service. No private drafts or completed changes are displayed here."
      />
    );
  return children;
}

function useCatalogueIdentity() {
  const { state, controller } = useSession();
  const identity =
    state.status === "authenticated" ? state.me.account : undefined;
  return {
    controller,
    identity,
    canWrite: identity?.role === "super_admin",
    key: ["catalogue", identity?.id, identity?.role, identity?.revision],
  };
}

function CourseList({ instructor }: { instructor: boolean }) {
  const { controller, identity, canWrite, key } = useCatalogueIdentity();
  const [search, setSearch] = useState("");
  const [q, setQuery] = useState("");
  const [cursor, setCursor] = useState<string>();
  const [status, setStatus] = useState<CatalogueFilters["status"]>("all");
  const query = useQuery({
    queryKey: [...key, instructor ? "assigned" : "all", q, status, cursor],
    enabled: !!identity,
    queryFn: () =>
      controller.request(() =>
        instructor
          ? controller.client.instructorCourses({ q, status, cursor })
          : controller.client.staffCourses({ q, status, cursor }),
      ),
  });
  const actions = useCatalogueActions(async () => {
    const result = await query.refetch();
    if (result.error) throw result.error;
  });
  return (
    <div className="space-y-6">
      <section className="surface p-5 sm:p-7">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <h2 className="font-display text-3xl">
            {instructor ? "Assigned courses and batches" : "Course catalogue"}
          </h2>
          <Badge variant="secondary">
            {canWrite && !instructor ? "Super admin controls" : "View only"}
          </Badge>
        </div>
        <p className="mt-4 text-sm leading-7 text-muted-foreground">
          {instructor
            ? "Only your current course and batch assignments are included. This view does not provide platform contact lists."
            : "Review drafts, published courses and their batches. Public offers are filtered separately by publication and sales windows."}
        </p>
        <form
          aria-label="Filter courses"
          className="my-6 flex flex-wrap items-end gap-3"
          onSubmit={(event) => {
            event.preventDefault();
            setQuery(search.trim());
            setCursor(undefined);
          }}
        >
          <div className="min-w-40 flex-1 space-y-2">
            <Label htmlFor="course-search">Find a course</Label>
            <Input
              id="course-search"
              value={search}
              onChange={(event) => setSearch(event.target.value)}
              maxLength={120}
            />
          </div>
          <div className="space-y-2">
            <Label htmlFor="publication-filter">Publication</Label>
            <NativeSelect
              id="publication-filter"
              value={status}
              onChange={(event) => {
                setStatus(event.target.value as CatalogueFilters["status"]);
                setCursor(undefined);
              }}
            >
              <NativeSelectOption value="all">All courses</NativeSelectOption>
              <NativeSelectOption value="published">
                Published
              </NativeSelectOption>
              <NativeSelectOption value="unpublished">
                Unpublished
              </NativeSelectOption>
            </NativeSelect>
          </div>
          <Button type="submit" variant="outline">
            Search courses
          </Button>
        </form>
        {query.isPending ? (
          <p role="status">Loading courses...</p>
        ) : query.isError ? (
          <RequestError
            error={query.error}
            retry={() => void query.refetch()}
          />
        ) : query.data.courses.length === 0 ? (
          <p className="py-6 text-sm text-muted-foreground">
            No courses match this view.
          </p>
        ) : (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Course</TableHead>
                <TableHead>Publication</TableHead>
                <TableHead>Batches</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {query.data.courses.map((course) => (
                <TableRow key={course.id}>
                  <TableCell className="max-w-72 whitespace-normal">
                    {instructor ? (
                      <span className="font-medium">{course.title}</span>
                    ) : (
                      <Link
                        className="font-medium underline underline-offset-4"
                        href={`/staff/courses/${encodeURIComponent(course.id)}`}
                      >
                        {course.title}
                      </Link>
                    )}
                    <p className="mt-1 text-xs text-muted-foreground">
                      {course.slug}
                    </p>
                  </TableCell>
                  <TableCell>
                    <Badge variant="secondary">
                      {course.published ? "Published" : "Unpublished"}
                    </Badge>
                  </TableCell>
                  <TableCell>{course.batches.length}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
        <div className="mt-5 flex flex-wrap gap-3">
          {cursor && (
            <Button variant="outline" onClick={() => setCursor(undefined)}>
              First page
            </Button>
          )}
          {query.data?.next_cursor && (
            <Button
              variant="outline"
              onClick={() => setCursor(query.data!.next_cursor!)}
            >
              Next page
            </Button>
          )}
        </div>
      </section>
      {instructor &&
        query.data?.courses.map((course) => (
          <section className="surface space-y-5 p-5 sm:p-7" key={course.id}>
            <h3 className="font-display text-2xl">
              {course.title}: assigned batches
            </h3>
            <p className="whitespace-pre-wrap text-sm leading-7">
              {course.description}
            </p>
            <BatchTable course={course} linked={false} />
            <PolicyHistory course={course} />
          </section>
        ))}
      {canWrite && !instructor && (
        <>
          <CatalogueFeedback actions={actions} />
          {actions.receipt?.status === "confirmed" &&
            actions.receipt.resource_type === "course" && (
              <Link
                className={buttonVariants({ variant: "outline" })}
                href={`/staff/courses/${encodeURIComponent(actions.receipt.resource_id)}`}
              >
                Open confirmed course
              </Link>
            )}
          <CourseForm actions={actions} />
        </>
      )}
    </div>
  );
}

function CourseDetail({ id }: { id: string }) {
  const { controller, identity, canWrite, key } = useCatalogueIdentity();
  const query = useQuery({
    queryKey: [...key, "course", id],
    enabled: !!identity,
    queryFn: () => controller.request(() => controller.client.staffCourse(id)),
  });
  const actions = useCatalogueActions(async () => {
    const result = await query.refetch();
    if (result.error) throw result.error;
  });
  if (query.isPending) return <p role="status">Loading course...</p>;
  if (query.isError)
    return (
      <RequestError error={query.error} retry={() => void query.refetch()} />
    );
  const course = query.data.course;
  return (
    <div className="space-y-6">
      <Link href="/staff/courses" className="text-link">
        Back to courses
      </Link>
      <RecordHeading
        title={course.title}
        published={course.published}
        revision={course.revision}
      />
      <CatalogueFeedback actions={actions} />
      <PublicationBlockers items={course.publication_blockers} />
      {canWrite ? (
        <>
          <PublicationForm course={course} actions={actions} />
          <CourseForm course={course} actions={actions} />
        </>
      ) : (
        <section className="surface space-y-4 p-6">
          <p className="text-sm text-muted-foreground">
            Admin / Moderator: view only
          </p>
          <p>{course.summary}</p>
          <p className="whitespace-pre-wrap text-sm leading-7">
            {course.description}
          </p>
          <p className="text-xs">
            Content approval reference:{" "}
            {course.content_approval_ref || "Not supplied"}
          </p>
        </section>
      )}
      <section className="surface space-y-4 p-5 sm:p-7">
        <h3 className="font-display text-2xl">Batches</h3>
        <BatchTable course={course} linked />
      </section>
      {canWrite && <BatchForm course={course} actions={actions} />}
      <PolicyHistory course={course} />
      {canWrite && <PolicyForm course={course} actions={actions} />}
      <section className="surface space-y-5 p-5 sm:p-7">
        <h3 className="font-display text-2xl">Instructor assignments</h3>
        {course.assignments.length === 0 ? (
          <p className="text-sm text-muted-foreground">
            No assignments recorded.
          </p>
        ) : (
          course.assignments.map((assignment) => (
            <div
              className="space-y-3 border-t border-border pt-5"
              key={assignment.id}
            >
              <p className="font-medium">{assignment.display_name}</p>
              <p className="break-all text-xs text-muted-foreground">
                {assignment.scope.kind}: {assignment.scope.id}
              </p>
              <p className="text-sm">
                Starts {formatDate(assignment.starts_at)}
                {assignment.expires_at
                  ? `, expires ${formatDate(assignment.expires_at)}`
                  : ", no scheduled expiry"}
              </p>
              {assignment.revoked_at ? (
                <Badge variant="secondary">
                  Revoked {formatDate(assignment.revoked_at)}
                </Badge>
              ) : (
                canWrite && (
                  <MutationForm
                    title={`Revoke assignment for ${assignment.display_name}`}
                    actions={actions}
                    build={(form) => ({
                      expected_revision: course.revision,
                      reason: reasonSchema.parse(formText(form, "reason")),
                    })}
                    send={(csrf, token, payload) =>
                      controller.client.revokeInstructor(
                        csrf,
                        course.id,
                        assignment.id,
                        payload,
                        token,
                      )
                    }
                  />
                )
              )}
            </div>
          ))
        )}
      </section>
      {canWrite && <AssignmentForm course={course} actions={actions} />}
    </div>
  );
}

function BatchDetail({ id }: { id: string }) {
  const { controller, identity, canWrite, key } = useCatalogueIdentity();
  const query = useQuery({
    queryKey: [...key, "batch", id],
    enabled: !!identity,
    queryFn: () => controller.request(() => controller.client.staffBatch(id)),
  });
  const parentId = query.data?.batch.course_id;
  const parent = useQuery({
    queryKey: [...key, "course", parentId],
    enabled: !!identity && !!parentId,
    queryFn: () =>
      controller.request(() => controller.client.staffCourse(parentId!)),
  });
  const actions = useCatalogueActions(async () => {
    const result = await query.refetch();
    if (result.error) throw result.error;
    const course = await parent.refetch();
    if (course.error) throw course.error;
  });
  if (query.isError || parent.isError)
    return (
      <RequestError
        error={query.error ?? parent.error}
        retry={() => {
          void query.refetch();
          if (parentId) void parent.refetch();
        }}
      />
    );
  if (query.isPending || parent.isPending)
    return <p role="status">Loading batch...</p>;
  const batch = query.data.batch;
  const course = parent.data.course;
  return (
    <div className="space-y-6">
      <Link
        href={`/staff/courses/${encodeURIComponent(course.id)}`}
        className="text-link"
      >
        Back to {course.title}
      </Link>
      <RecordHeading
        title={batch.title}
        published={batch.published}
        revision={batch.revision}
      />
      <p className="text-sm text-muted-foreground">
        Sales state reported by the server: {batch.sales_state}
      </p>
      <CatalogueFeedback actions={actions} />
      <PublicationBlockers items={batch.publication_blockers} />
      {canWrite ? (
        <>
          <PublicationForm course={course} batch={batch} actions={actions} />
          <BatchForm course={course} batch={batch} actions={actions} />
        </>
      ) : (
        <section className="surface p-6">
          <p className="mb-4 text-sm text-muted-foreground">
            Admin / Moderator: view only
          </p>
          <BatchTable course={{ ...course, batches: [batch] }} linked={false} />
        </section>
      )}
      <section className="surface space-y-5 p-5 sm:p-7">
        <h3 className="font-display text-2xl">Price versions</h3>
        <p className="text-sm text-muted-foreground">
          Immutable, tax-inclusive INR prices. A reference records approval
          evidence; publication checks remain authoritative.
        </p>
        {batch.prices.length === 0 ? (
          <p className="text-sm">No price versions yet.</p>
        ) : (
          batch.prices.map((price) => (
            <div
              className="space-y-2 border-t border-border pt-4"
              key={price.id}
            >
              <div className="flex flex-wrap items-center gap-3">
                <span className="text-xl font-semibold">
                  {formatMoney(price.total_paise)}
                </span>
                <Badge variant="secondary">
                  {price.id === batch.price_version_id
                    ? "Selected"
                    : "Not selected"}
                </Badge>
              </div>
              <p className="break-all text-xs text-muted-foreground">
                {price.id} | {formatDate(price.created_at)}
              </p>
              <p className="text-sm">
                Tax approval: {price.tax_approval_ref || "Draft, no reference"}
              </p>
            </div>
          ))
        )}
      </section>
      {canWrite && <PriceForm batch={batch} actions={actions} />}
      <PolicyHistory course={course} selectedId={batch.policy_version_id} />
    </div>
  );
}

function RecordHeading({
  title,
  published,
  revision,
}: {
  title: string;
  published: boolean;
  revision: number;
}) {
  return (
    <header className="surface p-5 sm:p-7">
      <p className="eyebrow">Catalogue record</p>
      <h2 className="mt-3 font-display text-3xl">{title}</h2>
      <div className="mt-4 flex items-center gap-3">
        <Badge variant="secondary">
          {published ? "Published" : "Unpublished"}
        </Badge>
        <span className="text-xs text-muted-foreground">
          Revision {revision}
        </span>
      </div>
    </header>
  );
}

function PublicationForm({
  course,
  batch,
  actions,
}: {
  course: StaffCourse;
  batch?: StaffBatch;
  actions: CatalogueActions;
}) {
  const { controller } = useSession();
  const record = batch ?? course;
  const title = `${record.published ? "Withdraw" : "Publish"} ${batch ? "batch" : "course"}`;
  return (
    <MutationForm
      title={title}
      actions={actions}
      disabled={!record.published && record.publication_blockers.length > 0}
      description="Publication controls public advertising and sales. Purchased learning access is unchanged by withdrawal. The server rechecks all publication requirements."
      build={(form) => ({
        published: !record.published,
        expected_revision: record.revision,
        reason: reasonSchema.parse(formText(form, "reason")),
      })}
      send={(csrf, key, payload) =>
        batch
          ? controller.client.publishBatch(csrf, batch.id, payload, key)
          : controller.client.publishCourse(csrf, course.id, payload, key)
      }
    />
  );
}

function BatchTable({
  course,
  linked,
}: {
  course: StaffCourse;
  linked: boolean;
}) {
  if (!course.batches.length)
    return (
      <p className="text-sm text-muted-foreground">No batches in this view.</p>
    );
  return (
    <div className="space-y-5">
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead>Batch</TableHead>
            <TableHead>Starts (IST)</TableHead>
            <TableHead>Publication</TableHead>
            <TableHead>Sales</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {course.batches.map((batch) => (
            <TableRow key={batch.id}>
              <TableCell className="max-w-64 whitespace-normal">
                {linked ? (
                  <Link
                    href={`/staff/batches/${encodeURIComponent(batch.id)}`}
                    className="font-medium underline underline-offset-4"
                  >
                    {batch.title}
                  </Link>
                ) : (
                  batch.title
                )}
              </TableCell>
              <TableCell>{formatDate(batch.starts_at)}</TableCell>
              <TableCell>
                {batch.published ? "Published" : "Unpublished"}
              </TableCell>
              <TableCell>{batch.sales_state}</TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
      {!linked &&
        course.batches.map((batch) => (
          <div
            key={batch.id}
            className="space-y-2 border-t border-border pt-4 text-sm"
          >
            <h4 className="font-medium">{batch.title}</h4>
            <p className="whitespace-pre-wrap leading-7">
              {batch.schedule_disclosure || "No schedule disclosure recorded."}
            </p>
            <p className="text-xs text-muted-foreground">
              Sales: {formatDate(batch.sales_open_at)} to{" "}
              {formatDate(batch.sales_close_at)} (IST)
            </p>
            <p className="break-all text-xs text-muted-foreground">
              Selected price: {batch.price_version_id || "None"}. Selected
              policy: {batch.policy_version_id || "None"}.
            </p>
          </div>
        ))}
    </div>
  );
}

function PolicyHistory({
  course,
  selectedId,
}: {
  course: StaffCourse;
  selectedId?: string | null;
}) {
  return (
    <section className="surface space-y-5 p-5 sm:p-7">
      <h3 className="font-display text-2xl">Refund policy versions</h3>
      <p className="text-sm text-muted-foreground">
        Created versions are immutable. A batch selects one policy for its
        public offer.
      </p>
      {course.policies.length === 0 ? (
        <p className="text-sm">No policy versions yet.</p>
      ) : (
        course.policies.map((policy) => (
          <div
            key={policy.id}
            className="space-y-3 border-t border-border pt-4"
          >
            <div className="flex flex-wrap gap-2">
              <Badge variant="secondary">
                {policy.approval_ref ? "Approval reference supplied" : "Draft"}
              </Badge>
              {selectedId === policy.id && <Badge>Selected</Badge>}
            </div>
            <p className="break-all text-xs text-muted-foreground">
              {policy.id} | {formatDate(policy.created_at)}
            </p>
            <p className="whitespace-pre-wrap text-sm leading-7">
              {policy.terms}
            </p>
            <p className="text-xs text-muted-foreground">
              Approval: {policy.approval_ref || "Not supplied"}
            </p>
          </div>
        ))
      )}
    </section>
  );
}
