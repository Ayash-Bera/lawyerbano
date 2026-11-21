import { z } from "zod";
import { canonicalIdSchema as id } from "./identifiers";
export const revisionSchema = z.number().int().positive().safe();
export const plainText = (max: number) =>
  z
    .string()
    .refine(
      (v) =>
        v.trim().length > 0 &&
        Array.from(v).length <= max &&
        !/[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f-\u009f]/u.test(v),
      "Enter bounded plain text.",
    );
export const discussionTextSchema = z
  .object({ title: plainText(160), body: plainText(4000) })
  .strict();
export const discussionEditSchema = discussionTextSchema.extend({
  expected_revision: revisionSchema,
});
export const discussionReplySchema = z
  .object({ body: plainText(4000), expected_revision: revisionSchema })
  .strict();
export const moderationSchema = z
  .object({
    expected_revision: revisionSchema,
    hidden: z.boolean(),
    reason: plainText(1000),
    reply_id: id.optional(),
  })
  .strict();
export const questionSchema = z.object({
  id,
  batch_id: id,
  owner_id: id,
  title: plainText(160),
  body: plainText(4000),
  revision: revisionSchema,
  hidden: z.boolean(),
  created_at: z.iso.datetime({ offset: true }),
  updated_at: z.iso.datetime({ offset: true }),
  allowed_actions: z.object({
    edit: z.boolean(),
    reply: z.boolean(),
    moderate: z.boolean(),
  }),
});
export const replySchema = z.object({
  id,
  question_id: id,
  batch_id: id,
  author_id: id,
  body: plainText(4000),
  hidden: z.boolean(),
  created_at: z.iso.datetime({ offset: true }),
  can_edit: z.boolean(),
});
export const discussionHistorySchema = z.object({
  id,
  question_id: id,
  reply_id: id.nullable(),
  actor_id: id,
  kind: z.enum(["ask", "edit", "reply", "edit_reply", "moderate"]),
  revision: revisionSchema,
  title: z.string(),
  body: z.string(),
  hidden: z.boolean(),
  reason: z.string(),
  created_at: z.iso.datetime({ offset: true }),
});
export const discussionBatchSchema = z.object({
  id,
  course_id: id,
  title: z.string(),
});
export const discussionReceiptSchema = z.object({
  question_id: id,
  reply_id: id.nullable(),
  revision: revisionSchema,
});
export const productPage = <T extends z.ZodType>(item: T) =>
  z.object({ items: z.array(item).max(100), next_cursor: id.nullable() });
export type Question = z.infer<typeof questionSchema>;
export type DiscussionReply = z.infer<typeof replySchema>;
export type DiscussionHistory = z.infer<typeof discussionHistorySchema>;
export type DiscussionBatch = z.infer<typeof discussionBatchSchema>;
export type DiscussionText = z.infer<typeof discussionTextSchema>;
export type DiscussionEdit = z.infer<typeof discussionEditSchema>;
export type ReplyInput = z.infer<typeof discussionReplySchema>;
export type ModerationInput = z.infer<typeof moderationSchema>;
export type DiscussionReceipt = z.infer<typeof discussionReceiptSchema>;
export type ProductPage<T> = { items: T[]; next_cursor: string | null };
