import { z } from "zod";
import { MAX_PAISE } from "./catalogue-money";

const timestamp = z.iso.datetime({ offset: true });
const revision = z.number().int().positive().safe();
export const blockerSchema = z.object({ code: z.string(), field: z.string() });
export const policySchema = z.object({
  id: z.string(),
  course_id: z.string(),
  terms: z.string(),
  approval_ref: z.string(),
  created_at: timestamp,
});
export const priceSchema = z.object({
  id: z.string(),
  batch_id: z.string(),
  total_paise: z.number().int().positive().max(MAX_PAISE).safe(),
  currency: z.literal("INR"),
  tax_inclusive: z.literal(true),
  tax_approval_ref: z.string(),
  created_at: timestamp,
});
export const assignmentSchema = z.object({
  id: z.string(),
  account_id: z.string(),
  display_name: z.string(),
  scope: z.object({ kind: z.enum(["course", "batch"]), id: z.string() }),
  starts_at: timestamp,
  expires_at: timestamp.nullable(),
  revoked_at: timestamp.nullable(),
});
export const staffBatchSchema = z.object({
  id: z.string(),
  course_id: z.string(),
  title: z.string(),
  starts_at: timestamp,
  ends_at: timestamp.nullable(),
  sales_open_at: timestamp,
  sales_close_at: timestamp,
  schedule_disclosure: z.string(),
  schedule_approval_ref: z.string(),
  price_version_id: z.string().nullable(),
  policy_version_id: z.string().nullable(),
  published: z.boolean(),
  revision,
  sales_state: z.enum(["upcoming", "open", "closed", "unavailable"]),
  publication_blockers: z.array(blockerSchema),
  prices: z.array(priceSchema),
});
export const staffCourseSchema = z.object({
  id: z.string(),
  slug: z.string(),
  title: z.string(),
  summary: z.string(),
  description: z.string(),
  image_url: z.string(),
  content_approval_ref: z.string(),
  published: z.boolean(),
  ever_published: z.boolean(),
  revision,
  publication_blockers: z.array(blockerSchema),
  batches: z.array(staffBatchSchema),
  policies: z.array(policySchema),
  assignments: z.array(assignmentSchema),
});
export const catalogueReceiptSchema = z.discriminatedUnion("status", [
  z.object({ operation_id: z.string().min(1), status: z.literal("pending") }),
  z.object({
    operation_id: z.string().min(1),
    status: z.literal("confirmed"),
    resource_type: z.enum(["course", "batch", "policy", "price", "assignment"]),
    resource_id: z.string().min(1),
    revision,
  }),
]);
export type CatalogueReceipt = z.infer<typeof catalogueReceiptSchema>;
export type StaffCourse = z.infer<typeof staffCourseSchema>;
export type StaffBatch = z.infer<typeof staffBatchSchema>;
export type Blocker = z.infer<typeof blockerSchema>;
export type CatalogueFilters = {
  q?: string;
  cursor?: string;
  status?: "all" | "published" | "unpublished";
};

export const reasonSchema = z
  .string()
  .trim()
  .min(3, "Give a reason of at least 3 characters.")
  .max(500);
export const courseInputSchema = z.object({
  slug: z
    .string()
    .trim()
    .max(120)
    .regex(
      /^[a-z0-9]+(?:-[a-z0-9]+)*$/,
      "Use lowercase words separated by hyphens.",
    ),
  title: z.string().trim().min(1).max(200),
  summary: z.string().trim().max(1000),
  description: z.string().trim().max(20000),
  image_url: z.string(),
  content_approval_ref: z.string().trim().max(500),
  reason: reasonSchema,
});
export const batchInputSchema = z
  .object({
    title: z.string().trim().min(1).max(200),
    starts_at: timestamp,
    ends_at: timestamp.nullable(),
    sales_open_at: timestamp,
    sales_close_at: timestamp,
    schedule_disclosure: z.string().trim().max(4000),
    schedule_approval_ref: z.string().trim().max(500),
    reason: reasonSchema,
  })
  .superRefine((value, ctx) => {
    if (
      value.ends_at &&
      Date.parse(value.ends_at) <= Date.parse(value.starts_at)
    )
      ctx.addIssue({
        code: "custom",
        path: ["ends_at"],
        message: "End must follow the start.",
      });
    if (Date.parse(value.sales_open_at) >= Date.parse(value.sales_close_at))
      ctx.addIssue({
        code: "custom",
        path: ["sales_close_at"],
        message: "Sales must close after they open.",
      });
    if (Date.parse(value.sales_close_at) > Date.parse(value.starts_at))
      ctx.addIssue({
        code: "custom",
        path: ["sales_close_at"],
        message: "Sales must close before the first class starts.",
      });
  });
export type CourseInput = z.infer<typeof courseInputSchema>;
export type BatchInput = z.infer<typeof batchInputSchema>;
export type RevisionReason = { expected_revision: number; reason: string };
export type PublicationInput = RevisionReason & { published: boolean };
export type PolicyInput = RevisionReason & {
  terms: string;
  approval_ref: string;
};
export type PriceInput = RevisionReason & {
  total_paise: number;
  currency: "INR";
  tax_inclusive: true;
  tax_approval_ref: string;
};
export type AssignmentInput = RevisionReason & {
  account_id: string;
  scope: { kind: "course" | "batch"; id: string };
  starts_at: string;
  expires_at: string | null;
};
