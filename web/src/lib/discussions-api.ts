import { z } from "zod";
import { canonicalIdSchema as id } from "./identifiers";
import {
  questionSchema,
  replySchema,
  discussionHistorySchema,
  discussionBatchSchema,
  discussionReceiptSchema,
  productPage,
  discussionTextSchema,
  discussionEditSchema,
  discussionReplySchema,
  moderationSchema,
  type DiscussionText,
  type DiscussionEdit,
  type ReplyInput,
  type ModerationInput,
} from "./discussions-contract";
export type ProductTransport = {
  request: <T>(
    path: string,
    schema: z.ZodType<T>,
    init?: RequestInit,
  ) => Promise<T>;
  mutation: (
    method: string,
    csrf: string,
    body?: unknown,
    key?: string,
  ) => RequestInit;
};
export type ProductQuery = { cursor?: string; hidden?: boolean };
export function productQuery(query: ProductQuery = {}) {
  const p = new URLSearchParams({ limit: "20" });
  if (query.cursor) p.set("cursor", id.parse(query.cursor));
  if (query.hidden) p.set("hidden", "true");
  return p;
}
export function createDiscussionClient(io: ProductTransport) {
  const base = (batch: string) => `/v1/batches/${id.parse(batch)}/questions`;
  const question = (batch: string, q: string) =>
    `${base(batch)}/${id.parse(q)}`;
  const change = (
    path: string,
    method: string,
    body: unknown,
    csrf: string,
    key: string,
  ) =>
    io.request(
      path,
      discussionReceiptSchema,
      io.mutation(method, csrf, body, id.parse(key)),
    );
  return {
    batches: (q: ProductQuery = {}) =>
      io.request(
        `/v1/discussion-batches?${productQuery(q)}`,
        productPage(discussionBatchSchema),
      ),
    questions: (batch: string, q: ProductQuery = {}) =>
      io.request(
        `${base(batch)}?${productQuery(q)}`,
        productPage(questionSchema.refine((v) => v.batch_id === batch)),
      ),
    question: (batch: string, q: string) =>
      io.request(
        question(batch, q),
        questionSchema.refine((v) => v.batch_id === batch && v.id === q),
      ),
    replies: (batch: string, q: string, query: ProductQuery = {}) =>
      io.request(
        `${question(batch, q)}/replies?${productQuery(query)}`,
        productPage(
          replySchema.refine(
            (v) => v.batch_id === batch && v.question_id === q,
          ),
        ),
      ),
    history: (batch: string, q: string, query: ProductQuery = {}) =>
      io.request(
        `${question(batch, q)}/history?${productQuery(query)}`,
        productPage(discussionHistorySchema.refine((v) => v.question_id === q)),
      ),
    ask: async (
      batch: string,
      value: DiscussionText,
      csrf: string,
      key: string,
    ) =>
      change(base(batch), "POST", discussionTextSchema.parse(value), csrf, key),
    edit: async (
      batch: string,
      q: string,
      value: DiscussionEdit,
      csrf: string,
      key: string,
    ) =>
      change(
        question(batch, q),
        "PATCH",
        discussionEditSchema.parse(value),
        csrf,
        key,
      ),
    reply: async (
      batch: string,
      q: string,
      value: ReplyInput,
      csrf: string,
      key: string,
    ) =>
      change(
        `${question(batch, q)}/replies`,
        "POST",
        discussionReplySchema.parse(value),
        csrf,
        key,
      ),
    editReply: async (
      batch: string,
      q: string,
      reply: string,
      value: ReplyInput,
      csrf: string,
      key: string,
    ) =>
      change(
        `${question(batch, q)}/replies/${id.parse(reply)}`,
        "PATCH",
        discussionReplySchema.parse(value),
        csrf,
        key,
      ),
    moderate: async (
      batch: string,
      q: string,
      value: ModerationInput,
      csrf: string,
      key: string,
    ) =>
      change(
        `${question(batch, q)}/moderation`,
        "POST",
        moderationSchema.parse(value),
        csrf,
        key,
      ),
  };
}
export type DiscussionClient = ReturnType<typeof createDiscussionClient>;
