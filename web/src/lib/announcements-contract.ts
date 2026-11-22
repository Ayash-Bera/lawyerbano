import { z } from "zod";
import { canonicalIdSchema as id } from "./identifiers";
import { plainText, revisionSchema } from "./discussions-contract";
export const announcementScopeSchema = z.discriminatedUnion("kind", [
  z.object({ kind: z.literal("platform"), id: z.literal("") }),
  z.object({ kind: z.literal("course"), id }),
  z.object({ kind: z.literal("batch"), id }),
]);
export const announcementScopeKindSchema = z.enum([
  "platform",
  "course",
  "batch",
]);
export const announcementScopeChoiceSchema = z.object({
  scope: announcementScopeSchema,
  label: plainText(400),
});
export type AnnouncementScopeChoice = z.infer<
  typeof announcementScopeChoiceSchema
>;
export const announcementTextSchema = z
  .object({ title: plainText(160), body: plainText(4000) })
  .strict();
export const publicationCategorySchema = z.enum(["operational", "promotional"]);
export type PublicationCategory = z.infer<typeof publicationCategorySchema>;
const storedCategorySchema = z.enum([
  "operational",
  "promotional",
  "held_unclassified",
]);
export const publicationSchema = z.object({
  category: storedCategorySchema,
  event_id: id,
  revision: revisionSchema,
  recipient_count: z.number().int().nonnegative(),
  created_at: z.iso.datetime({ offset: true }),
  delivery_status: z.enum(["pending_delivery", "held_unclassified"]),
});
export const announcementSchema = z.object({
  id,
  scope: announcementScopeSchema,
  title: plainText(160),
  body: plainText(4000),
  revision: revisionSchema,
  created_at: z.iso.datetime({ offset: true }),
  publication: publicationSchema.nullable(),
});
export const announcementReceiptSchema = z.object({
  id,
  revision: revisionSchema,
  publication: publicationSchema.nullable(),
});
export const noticeSchema = z.object({
  category: storedCategorySchema,
  event_id: id,
  announcement_id: id,
  revision: revisionSchema,
  scope: announcementScopeSchema,
  title: plainText(160),
  body: plainText(4000),
  created_at: z.iso.datetime({ offset: true }),
});
export type AnnouncementScope = z.infer<typeof announcementScopeSchema>;
export type Announcement = z.infer<typeof announcementSchema>;
export type Notice = z.infer<typeof noticeSchema>;
export type AnnouncementText = z.infer<typeof announcementTextSchema>;
export type AnnouncementReceipt = z.infer<typeof announcementReceiptSchema>;
