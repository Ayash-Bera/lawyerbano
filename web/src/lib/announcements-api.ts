import { canonicalIdSchema as id } from "./identifiers";
import { productPage, revisionSchema } from "./discussions-contract";
import {
  productQuery,
  type ProductQuery,
  type ProductTransport,
} from "./discussions-api";
import {
  announcementScopeSchema,
  announcementTextSchema,
  announcementSchema,
  announcementReceiptSchema,
  noticeSchema,
  publicationCategorySchema,
  announcementScopeChoiceSchema,
  announcementScopeKindSchema,
  type PublicationCategory,
  type AnnouncementScope,
  type AnnouncementText,
} from "./announcements-contract";
export function createAnnouncementClient(io: ProductTransport) {
  const scopeBody = (value: AnnouncementScope) => {
    const s = announcementScopeSchema.parse(value);
    return { scope_kind: s.kind, scope_id: s.id };
  };
  const base = "/v1/staff/announcements";
  const change = (
    path: string,
    method: string,
    body: unknown,
    csrf: string,
    key: string,
  ) =>
    io.request(
      path,
      announcementReceiptSchema,
      io.mutation(method, csrf, body, id.parse(key)),
    );
  return {
    scopes: (kind: AnnouncementScope["kind"], q: ProductQuery = {}) => {
      const params = productQuery(q);
      params.set("kind", announcementScopeKindSchema.parse(kind));
      return io.request(
        `/v1/staff/announcement-scopes?${params}`,
        productPage(
          announcementScopeChoiceSchema.refine((v) => v.scope.kind === kind),
        ),
      );
    },
    list: (scope: AnnouncementScope, q: ProductQuery = {}) => {
      const params = productQuery(q);
      const s = scopeBody(scope);
      params.set("scope_kind", s.scope_kind);
      params.set("scope_id", s.scope_id);
      return io.request(`${base}?${params}`, productPage(announcementSchema));
    },
    history: (item: string, q: ProductQuery = {}) =>
      io.request(
        `${base}/${id.parse(item)}/history?${productQuery(q)}`,
        productPage(announcementSchema.refine((v) => v.id === item)),
      ),
    notices: (q: ProductQuery = {}) =>
      io.request(
        `/v1/announcements?${productQuery(q)}`,
        productPage(noticeSchema),
      ),
    notice: (event: string) =>
      io.request(
        `/v1/announcements/${id.parse(event)}`,
        noticeSchema.refine((v) => v.event_id === event),
      ),
    create: async (
      scope: AnnouncementScope,
      value: AnnouncementText,
      csrf: string,
      key: string,
    ) =>
      change(
        base,
        "POST",
        { ...scopeBody(scope), ...announcementTextSchema.parse(value) },
        csrf,
        key,
      ),
    edit: async (
      item: string,
      scope: AnnouncementScope,
      revision: number,
      value: AnnouncementText,
      csrf: string,
      key: string,
    ) =>
      change(
        `${base}/${id.parse(item)}`,
        "PATCH",
        {
          ...scopeBody(scope),
          expected_revision: revisionSchema.parse(revision),
          ...announcementTextSchema.parse(value),
        },
        csrf,
        key,
      ),
    publish: async (
      item: string,
      scope: AnnouncementScope,
      revision: number,
      category: PublicationCategory,
      csrf: string,
      key: string,
    ) =>
      change(
        `${base}/${id.parse(item)}/publish`,
        "POST",
        {
          ...scopeBody(scope),
          expected_revision: revisionSchema.parse(revision),
          category: publicationCategorySchema.parse(category),
        },
        csrf,
        key,
      ),
  };
}
export type AnnouncementClient = ReturnType<typeof createAnnouncementClient>;
