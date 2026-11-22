import { z } from "zod";

export const policyDefinitions = {
  terms: {
    title: "Terms & course access",
    sections: {
      "enrollment-access": "Selected batch and access",
      payments: "Course payments",
      certificates: "Attendance and certificates",
      "acceptable-use": "Account and acceptable use",
      "intellectual-property": "Content and intellectual property",
      "instructors-third-parties": "Instructors and external services",
      "education-disclaimer": "Educational scope",
    },
  },
  privacy: {
    title: "Privacy information",
    sections: {
      contact: "Contact enquiries",
      purposes: "Information and purposes",
      rights: "Privacy requests",
      retention: "Retention and deletion",
      providers: "Providers and regions",
      age: "Age and consent",
      recordings: "Participant privacy and recordings",
    },
  },
  refunds: {
    title: "Refund information",
    sections: { "course-policy": "Course-specific policy", requests: "Refund requests" },
  },
  "digital-delivery": {
    title: "Digital course delivery",
    sections: { delivery: "Online learning", access: "Access and availability", remedies: "Unavailable content" },
  },
  recordings: {
    title: "Recording information",
    sections: { recordings: "Class recordings", notice: "Recording notices", rights: "Rights and permissions" },
  },
  support: {
    title: "Help & support",
    sections: { "accessibility-technical-support": "Technical & accessibility support", devices: "Supported devices", scope: "Support scope" },
  },
  grievance: {
    title: "Grievance support",
    sections: { owner: "Grievance owner and contact", process: "Grievance process" },
  },
  operator: {
    title: "Operator and contact details",
    sections: { operator: "Operator details" },
  },
} as const;

export type PublicContentKind = keyof typeof policyDefinitions;
export type PolicySlug = Exclude<PublicContentKind, "support" | "grievance" | "operator">;
export const policySlugs: readonly PolicySlug[] = ["terms", "privacy", "refunds", "digital-delivery", "recordings"];
export function isPolicySlug(value: string): value is PolicySlug {
  return policySlugs.some((slug) => slug === value);
}

const kind = z.enum(["terms", "privacy", "refunds", "digital-delivery", "recordings", "support", "grievance", "operator"]);
const digest = z.string().regex(/^[a-f0-9]{64}$/);
const text = z.string().min(1).max(8000).refine((value) =>
  value.trim().length > 0 && !/[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f]/u.test(value) &&
  !/\[[^\]]*\]|\b(?:TODO|TBD|PLACEHOLDER)\b/iu.test(value), "Content must be complete plain text.");
const shortText = text.max(300);
const timestamp = z.iso.datetime({ offset: true });
const operatorSchema = z.strictObject({
  legal_name: shortText,
  llpin: shortText,
  gst_identifier: shortText,
  postal_address: text.max(2000),
  phone: z.string().regex(/^\+[0-9][0-9 ()-]{5,30}$/),
  contact_email: z.email().max(254),
  support_email: z.email().max(254),
});
export const publicContentSchema = z.strictObject({
  kind,
  title: shortText,
  effective_at: timestamp,
  sections: z.array(z.strictObject({
    id: z.string().regex(/^[a-z][a-z0-9-]{0,79}$/),
    heading: shortText,
    paragraphs: z.array(text).min(1).max(30),
  })).min(1).max(40),
  operator: operatorSchema.optional(),
}).superRefine((value, ctx) => {
  const ids = value.sections.map((section) => section.id);
  if (new Set(ids).size !== ids.length) ctx.addIssue({ code: "custom", message: "Duplicate section." });
  for (const id of Object.keys(policyDefinitions[value.kind].sections)) {
    if (!ids.includes(id)) ctx.addIssue({ code: "custom", message: "Required subject missing." });
  }
  if ((value.kind === "operator") !== Boolean(value.operator)) {
    ctx.addIssue({ code: "custom", message: "Operator details must belong to operator content." });
  }
});

export const publicDocumentSchema = z.strictObject({
  version: digest,
  content: publicContentSchema,
  approval: z.strictObject({
    operator_reference: shortText,
    review_reference: shortText,
    approved_at: timestamp,
  }),
});

export const publicContentBundleSchema = z.strictObject({
  schema_version: z.literal(1),
  current: z.partialRecord(kind, digest),
  documents: z.array(publicDocumentSchema).min(1).max(128),
}).superRefine((value, ctx) => {
  const keys = value.documents.map((document) => `${document.content.kind}/${document.version}`);
  if (new Set(keys).size !== keys.length) ctx.addIssue({ code: "custom", message: "Duplicate document version." });
  for (const [kind, version] of Object.entries(value.current)) {
    if (!keys.includes(`${kind}/${version}`)) ctx.addIssue({ code: "custom", message: "Current version missing." });
  }
});

export type PublicContent = z.infer<typeof publicContentSchema>;
export type PublicDocument = z.infer<typeof publicDocumentSchema>;
export type PublicContentBundle = z.infer<typeof publicContentBundleSchema>;
export type PublicContentState =
  | { status: "available"; bundle: PublicContentBundle }
  | { status: "unavailable"; reason: "not_configured" | "invalid_configuration" | "invalid_content" | "unreadable" };

export function findPublicDocument(state: PublicContentState, kind: PublicContentKind, version?: string, now = new Date()): PublicDocument | undefined {
  if (state.status !== "available") return;
  const selected = version ?? state.bundle.current[kind];
  if (!selected) return;
  return state.bundle.documents.find((document) =>
    document.content.kind === kind && document.version === selected && Date.parse(document.content.effective_at) <= now.getTime());
}

export function publicVersionPath(kind: PolicySlug, version: string) {
  return `/policies/${kind}/versions/${encodeURIComponent(version)}`;
}
