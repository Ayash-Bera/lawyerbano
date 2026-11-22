import { canonicalIdSchema as id } from "./identifiers";
import { ApiError } from "./api";
import type { ProductTransport } from "./discussions-api";
import {
  followupQuerySchema,
  followupScopesSchema,
  followupChoicePage,
  followupLeadPage,
  followupPurchasePage,
  staffEventPage,
  staffEventSchema,
  contactExportSchema,
  contactDownloadSchema,
  type FollowupQuery,
  type StaffEvent,
  type FollowupScope,
} from "./followup-contract";
const base = "/v1/staff/followup";
function canonicalQuery(q: FollowupQuery) {
  return JSON.stringify([
    q.scope.kind,
    q.scope.id ?? "",
    q.q ?? "",
    q.source ?? "",
    q.state ?? "",
    q.type ?? "",
    q.severity ?? "",
    q.unread ?? false,
    q.limit,
    q.after ?? "",
  ]);
}
function query(value: FollowupQuery) {
  const q = followupQuerySchema.parse(value);
  const p = new URLSearchParams({
    scope_kind: q.scope.kind,
    limit: String(q.limit),
  });
  if (q.scope.id) p.set("scope_id", q.scope.id);
  for (const [key, v] of Object.entries(q)) {
    if (key !== "scope" && key !== "limit" && v !== undefined)
      p.set(key, String(v));
  }
  return p.toString();
}
export function createFollowupClient(io: ProductTransport) {
  return {
    scopes: () => io.request(`${base}/scopes`, followupScopesSchema),
    choices: (
      action: "read" | "export" | "events",
      kind: FollowupScope["kind"],
      cursor?: string,
    ) => {
      const p = new URLSearchParams({ action, kind, limit: "20" });
      if (cursor) p.set("cursor", id.parse(cursor));
      return io.request(
        `${base}/scope-choices?${p}`,
        followupChoicePage.refine((v) =>
          v.items.every((c) => c.scope.kind === kind),
        ),
      );
    },
    leads: (q: FollowupQuery) =>
      io.request(`${base}/leads?${query(q)}`, followupLeadPage),
    purchases: (q: FollowupQuery) =>
      io.request(`${base}/purchases?${query(q)}`, followupPurchasePage),
    events: (q: FollowupQuery) =>
      io.request(`${base}/events?${query(q)}`, staffEventPage),
    createExport: async (q: FollowupQuery, csrf: string, key: string) => {
      const original = followupQuerySchema.parse(q);
      const commandKey = id.parse(key);
      const receipt = await io.request(
        `${base}/contact-exports`,
        contactExportSchema,
        io.mutation(
          "POST",
          csrf,
          { query: original, expected_revision: 0 },
          commandKey,
        ),
      );
      if (
        receipt.id !== commandKey ||
        canonicalQuery(receipt.query) !== canonicalQuery(original)
      )
        throw new ApiError("invalid_response");
      return receipt;
    },
    export: async (key: string) =>
      io.request(
        `${base}/contact-exports/${id.parse(key)}`,
        contactExportSchema.refine((v) => v.id === key),
      ),
    download: async (key: string) =>
      io.request(
        `${base}/contact-exports/${id.parse(key)}/download`,
        contactDownloadSchema.refine(
          (v) => v.filename === `contacts-${key}.csv`,
        ),
      ),
    markRead: async (
      q: FollowupQuery,
      e: Pick<StaffEvent, "id" | "version" | "revision">,
      read: boolean,
      csrf: string,
      key: string,
    ) =>
      io.request(
        `${base}/events/read`,
        staffEventSchema.refine(
          (v) => v.id === e.id && v.version === e.version,
        ),
        io.mutation(
          "POST",
          csrf,
          {
            query: followupQuerySchema.parse(q),
            event_id: e.id,
            version: e.version,
            expected_revision: e.revision,
            read,
          },
          id.parse(key),
        ),
      ),
  };
}
export type FollowupClient = ReturnType<typeof createFollowupClient>;
