import { z } from "zod";

export const roleSchema = z.enum([
  "super_admin",
  "admin",
  "instructor",
  "student",
]);
export type Role = z.infer<typeof roleSchema>;
export const scopeSchema = z.object({
  kind: z.enum(["platform", "course", "batch", "class"]),
  id: z.string(),
});
export const permissionSchema = z.object({
  action: z.string(),
  scope: scopeSchema,
});
const timestamp = z.iso.datetime({ offset: true });
export const meSchema = z.object({
  account: z.object({
    id: z.string(),
    email: z.string(),
    email_verified: z.boolean(),
    name: z.string(),
    phone: z.string(),
    phone_verified: z.literal(false),
    role: roleSchema,
    profile_complete: z.boolean(),
    revision: z.number().int().positive().safe(),
  }),
  session: z.object({
    expires_at: timestamp,
    absolute_expires_at: timestamp,
    idle_expires_at: timestamp,
    refresh_after: timestamp,
    csrf_token: z.string().min(1),
  }),
  permissions: z.array(permissionSchema),
});
export type Me = z.infer<typeof meSchema>;
export const operationSchema = z.discriminatedUnion("status", [
  z.object({ operation_id: z.string(), status: z.literal("pending") }),
  z.object({
    operation_id: z.string(),
    status: z.literal("confirmed"),
    account_id: z.string(),
    revision: z.number().int().positive().safe(),
  }),
]);
export type Operation = z.infer<typeof operationSchema>;
export const accountSummarySchema = z.object({
  id: z.string(),
  name: z.string(),
  email: z.string(),
  phone: z.string(),
  role: roleSchema,
  blocked: z.boolean(),
  profile_complete: z.boolean(),
  created_at: timestamp,
  revision: z.number().int().positive().safe(),
});
export type AccountSummary = z.infer<typeof accountSummarySchema>;
export const leadSchema = z.object({
  id: z.string(),
  name: z.string(),
  phone: z.string(),
  email: z.string(),
  message: z.string(),
  course_id: z.string().nullable(),
  course_title: z.string().nullable(),
  created_at: timestamp,
});
export type Lead = z.infer<typeof leadSchema>;
export const grantsSchema = z.object({
  account_id: z.string(),
  role: roleSchema,
  revision: z.number().int().positive().safe(),
  grants: z.array(
    permissionSchema.extend({
      id: z.string(),
      starts_at: timestamp,
      expires_at: timestamp.nullable(),
      revoked_at: timestamp.nullable(),
    }),
  ),
});
export type AccountGrants = z.infer<typeof grantsSchema>;
export type Scope = z.infer<typeof scopeSchema>;
