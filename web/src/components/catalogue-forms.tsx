"use client";
import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { z } from "zod";
import {
  courseInputSchema,
  batchInputSchema,
  reasonSchema,
  type StaffCourse,
  type StaffBatch,
  type AssignmentInput,
} from "@/lib/catalogue-contract";
import { parseRupees } from "@/lib/catalogue-money";
import { formatMoney } from "@/lib/format";
import { useSession } from "./session-provider";
import {
  Field,
  MutationForm,
  formText,
  indiaInput,
  indiaTimestamp,
  type CatalogueActions,
} from "./catalogue-controls";
import { RequestError } from "./account";
import { Button } from "./ui/button";
import { Input } from "./ui/input";
import { Label } from "./ui/label";

export function CourseForm({
  course,
  actions,
}: {
  course?: StaffCourse;
  actions: CatalogueActions;
}) {
  const { controller } = useSession();
  return (
    <MutationForm
      key={course?.revision ?? "new"}
      title={course ? "Update course" : "Create course"}
      actions={actions}
      disabled={course?.published}
      description={
        course?.published
          ? "Withdraw this course before editing its content. Its slug remains fixed after first publication."
          : "Approval references identify operator-reviewed content. Leave a reference empty to keep an unapproved draft."
      }
      build={(form) => ({
        ...courseInputSchema.parse({
          slug: formText(form, "slug"),
          title: formText(form, "title"),
          summary: formText(form, "summary"),
          description: formText(form, "description"),
          image_url: course?.image_url ?? "",
          content_approval_ref: formText(form, "content_approval_ref"),
          reason: formText(form, "reason"),
        }),
        expected_revision: course?.revision ?? 0,
      })}
      send={(csrf, key, payload) => {
        if (course)
          return controller.client.updateCourse(csrf, course.id, payload, key);
        const { expected_revision: unused, ...create } = payload;
        void unused;
        return controller.client.createCourse(csrf, create, key);
      }}
    >
      <Field
        name="title"
        label="Course title"
        defaultValue={course?.title}
        required
        codePointLimit={200}
      />
      <Field
        name="slug"
        label="Course slug"
        defaultValue={course?.slug}
        required
        maxLength={120}
        readOnly={course?.ever_published}
        help="Lowercase words separated by hyphens. This cannot change after first publication."
      />
      <Field
        name="summary"
        label="Short summary"
        defaultValue={course?.summary}
        textarea
        codePointLimit={1000}
      />
      <Field
        name="description"
        label="Course description"
        defaultValue={course?.description}
        textarea
        codePointLimit={20000}
      />
      <Field
        name="content_approval_ref"
        label="Content approval reference"
        defaultValue={course?.content_approval_ref}
        codePointLimit={500}
      />
      {course?.image_url && (
        <p className="text-xs text-muted-foreground">
          The existing approved course image is retained. Image changes are not
          available here.
        </p>
      )}
    </MutationForm>
  );
}

export function BatchForm({
  course,
  batch,
  actions,
}: {
  course: StaffCourse;
  batch?: StaffBatch;
  actions: CatalogueActions;
}) {
  const { controller } = useSession();
  return (
    <MutationForm
      key={batch?.revision ?? course.revision}
      title={batch ? "Update batch" : "Create batch"}
      actions={actions}
      disabled={batch?.published}
      description="Enter all dates and times in India Standard Time (UTC+05:30). Published batches must be withdrawn before changing their schedule or selected versions."
      build={(form) => ({
        ...batchInputSchema.parse({
          title: formText(form, "title"),
          starts_at: indiaTimestamp(formText(form, "starts_at")),
          ends_at: formText(form, "ends_at")
            ? indiaTimestamp(formText(form, "ends_at"))
            : null,
          sales_open_at: indiaTimestamp(formText(form, "sales_open_at")),
          sales_close_at: indiaTimestamp(formText(form, "sales_close_at")),
          schedule_disclosure: formText(form, "schedule_disclosure"),
          schedule_approval_ref: formText(form, "schedule_approval_ref"),
          reason: formText(form, "reason"),
        }),
        expected_revision: batch?.revision ?? course.revision,
        ...(batch
          ? {
              price_version_id: formText(form, "price_version_id") || null,
              policy_version_id: formText(form, "policy_version_id") || null,
            }
          : {}),
      })}
      send={(csrf, key, payload) =>
        batch
          ? controller.client.updateBatch(
              csrf,
              batch.id,
              {
                ...payload,
                price_version_id: payload.price_version_id ?? null,
                policy_version_id: payload.policy_version_id ?? null,
              },
              key,
            )
          : controller.client.createBatch(csrf, course.id, payload, key)
      }
    >
      <Field
        name="title"
        label="Batch title"
        defaultValue={batch?.title}
        required
        codePointLimit={200}
      />
      <div className="grid gap-5 sm:grid-cols-2">
        <Field
          name="starts_at"
          label="First class (IST)"
          type="datetime-local"
          defaultValue={indiaInput(batch?.starts_at)}
          required
        />
        <Field
          name="ends_at"
          label="Last class (IST, optional)"
          type="datetime-local"
          defaultValue={indiaInput(batch?.ends_at)}
        />
        <Field
          name="sales_open_at"
          label="Sales open (IST)"
          type="datetime-local"
          defaultValue={indiaInput(batch?.sales_open_at)}
          required
        />
        <Field
          name="sales_close_at"
          label="Sales close (IST)"
          type="datetime-local"
          defaultValue={indiaInput(batch?.sales_close_at)}
          required
        />
      </div>
      <Field
        name="schedule_disclosure"
        label="Schedule disclosure"
        textarea
        defaultValue={batch?.schedule_disclosure}
        codePointLimit={4000}
        help="Describe the approved class schedule for learners before purchase."
      />
      <Field
        name="schedule_approval_ref"
        label="Schedule approval reference"
        defaultValue={batch?.schedule_approval_ref}
        codePointLimit={500}
      />
      {batch && (
        <div className="grid gap-5 sm:grid-cols-2">
          <Field
            name="price_version_id"
            label="Selected price version"
            defaultValue={batch.price_version_id ?? ""}
            options={[
              { value: "", label: "No price selected" },
              ...batch.prices.map((price) => ({
                value: price.id,
                label: `${formatMoney(price.total_paise)} | ${price.tax_approval_ref ? "Approved reference" : "Draft"} | ${price.id}`,
              })),
            ]}
          />
          <Field
            name="policy_version_id"
            label="Selected refund policy"
            defaultValue={batch.policy_version_id ?? ""}
            options={[
              { value: "", label: "No policy selected" },
              ...course.policies.map((policy) => ({
                value: policy.id,
                label: `${policy.approval_ref ? "Approved reference" : "Draft"} | ${policy.id}`,
              })),
            ]}
          />
        </div>
      )}
      <p className="text-xs leading-6 text-muted-foreground">
        Live classes cover one selected batch. Recordings and materials last
        five years from each purchase. Certificate eligibility requires
        attendance in 45% of classes and at least 45% of each counted class.
        Marks do not determine eligibility.
      </p>
    </MutationForm>
  );
}

export function PolicyForm({
  course,
  actions,
}: {
  course: StaffCourse;
  actions: CatalogueActions;
}) {
  const { controller } = useSession();
  return (
    <MutationForm
      title="Add refund policy version"
      actions={actions}
      description="Versions cannot be edited after creation. To approve or revise a draft, create a new version. Select it on an unpublished batch."
      build={(form) => ({
        terms: z
          .string()
          .trim()
          .min(1)
          .max(20000)
          .parse(formText(form, "terms")),
        approval_ref: z.string().max(500).parse(formText(form, "approval_ref")),
        expected_revision: course.revision,
        reason: reasonSchema.parse(formText(form, "reason")),
      })}
      send={(csrf, key, payload) =>
        controller.client.createPolicy(csrf, course.id, payload, key)
      }
    >
      <Field
        name="terms"
        label="Refund terms"
        textarea
        required
        codePointLimit={20000}
      />
      <Field
        name="approval_ref"
        label="Policy approval reference"
        codePointLimit={500}
      />
    </MutationForm>
  );
}

export function PriceForm({
  batch,
  actions,
}: {
  batch: StaffBatch;
  actions: CatalogueActions;
}) {
  const { controller } = useSession();
  return (
    <MutationForm
      title="Add price version"
      actions={actions}
      description="One-time INR price, inclusive of applicable taxes. Add an accountant-approved reference without guessing a tax rate. Versions cannot be edited."
      build={(form) => ({
        total_paise: parseRupees(formText(form, "price")),
        currency: "INR" as const,
        tax_inclusive: true as const,
        tax_approval_ref: z
          .string()
          .max(500)
          .parse(formText(form, "tax_approval_ref")),
        expected_revision: batch.revision,
        reason: reasonSchema.parse(formText(form, "reason")),
      })}
      send={(csrf, key, payload) =>
        controller.client.createPrice(csrf, batch.id, payload, key)
      }
    >
      <Field
        name="price"
        label="Inclusive price (INR)"
        inputMode="decimal"
        required
        maxLength={20}
        help="Use a positive amount with at most two decimal places, without commas. Maximum 90000000000000.00."
      />
      <Field
        name="tax_approval_ref"
        label="Tax approval reference"
        codePointLimit={500}
      />
    </MutationForm>
  );
}

export function AssignmentForm({
  course,
  actions,
}: {
  course: StaffCourse;
  actions: CatalogueActions;
}) {
  const { state, controller } = useSession();
  const [search, setSearch] = useState("");
  const [q, setQuery] = useState("");
  const [cursor, setCursor] = useState<string>();
  const identity =
    state.status === "authenticated" ? state.me.account : undefined;
  const query = useQuery({
    queryKey: [
      "catalogue-instructors",
      identity?.id,
      identity?.revision,
      q,
      cursor,
    ],
    enabled: !!identity,
    queryFn: () =>
      controller.request(() =>
        controller.client.catalogueInstructors({ q, cursor }),
      ),
  });
  return (
    <section className="space-y-4">
      <form
        className="surface flex flex-wrap items-end gap-3 p-5"
        aria-label="Find instructors"
        onSubmit={(event) => {
          event.preventDefault();
          setQuery(search.trim());
          setCursor(undefined);
        }}
      >
        <div className="flex-1 space-y-2">
          <Label htmlFor="instructor-search">Find an eligible instructor</Label>
          <Input
            id="instructor-search"
            value={search}
            onChange={(event) => setSearch(event.target.value)}
            maxLength={120}
          />
        </div>
        <Button type="submit" variant="outline">
          Search instructors
        </Button>
        {cursor && (
          <Button variant="ghost" onClick={() => setCursor(undefined)}>
            First page
          </Button>
        )}
        {query.data?.next_cursor && (
          <Button
            variant="outline"
            onClick={() => setCursor(query.data!.next_cursor!)}
          >
            More instructors
          </Button>
        )}
      </form>
      {query.isPending ? (
        <p role="status">Loading eligible instructors...</p>
      ) : query.isError ? (
        <RequestError error={query.error} retry={() => void query.refetch()} />
      ) : (
        <MutationForm
          key={`${q}:${cursor ?? ""}`}
          title="Assign instructor"
          actions={actions}
          disabled={query.data.instructors.length === 0}
          description={
            query.data.instructors.length
              ? "Choose a current instructor account and a course or batch scope. This does not activate live-class hosting."
              : "No eligible instructor matches this search."
          }
          build={(form): AssignmentInput => {
            const ends = formText(form, "expires_at");
            const starts_at = indiaTimestamp(formText(form, "starts_at"));
            const expires_at = ends ? indiaTimestamp(ends) : null;
            if (expires_at && Date.parse(expires_at) <= Date.parse(starts_at))
              throw new Error("Assignment expiry must follow its start.");
            const scopeId = formText(form, "scope");
            return {
              account_id: z.string().min(1).parse(formText(form, "account_id")),
              scope: {
                kind: scopeId === course.id ? "course" : "batch",
                id: scopeId,
              },
              starts_at,
              expires_at,
              expected_revision: course.revision,
              reason: reasonSchema.parse(formText(form, "reason")),
            };
          }}
          send={(csrf, key, payload) =>
            controller.client.assignInstructor(csrf, course.id, payload, key)
          }
        >
          <Field
            name="account_id"
            label="Instructor"
            required
            options={[
              { value: "", label: "Choose instructor" },
              ...query.data.instructors.map((item) => ({
                value: item.id,
                label: `${item.display_name} (${item.id})`,
              })),
            ]}
          />
          <Field
            name="scope"
            label="Assignment scope"
            options={[
              { value: course.id, label: `Course: ${course.title}` },
              ...course.batches.map((batch) => ({
                value: batch.id,
                label: `Batch: ${batch.title}`,
              })),
            ]}
          />
          <Field
            name="starts_at"
            label="Assignment starts (IST)"
            type="datetime-local"
            required
          />
          <Field
            name="expires_at"
            label="Assignment expires (IST, optional)"
            type="datetime-local"
          />
        </MutationForm>
      )}
    </section>
  );
}
