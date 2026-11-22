import "server-only";
import { createHash } from "node:crypto";
import { constants } from "node:fs";
import { open } from "node:fs/promises";
import { isAbsolute } from "node:path";
import { publicContentBundleSchema, type PublicContent, type PublicContentState } from "./public-policy";

export const MAX_PUBLIC_CONTENT_BYTES = 1024 * 1024;
export type PublicPolicyConfig = { file?: string; sha256?: string };

// Explicit field order makes version identity independent of JSON object key order.
export function publicContentVersion(content: PublicContent) {
  const operator = content.operator;
  const canonical = {
    kind: content.kind,
    title: content.title,
    effective_at: content.effective_at,
    sections: content.sections.map(({ id, heading, paragraphs }) => ({ id, heading, paragraphs })),
    ...(operator ? { operator: {
      legal_name: operator.legal_name, llpin: operator.llpin, gst_identifier: operator.gst_identifier,
      postal_address: operator.postal_address, phone: operator.phone,
      contact_email: operator.contact_email, support_email: operator.support_email,
    } } : {}),
  };
  return createHash("sha256").update(JSON.stringify(canonical), "utf8").digest("hex");
}

function freeze(value: object) {
  Object.freeze(value);
  for (const child of Object.values(value)) {
    if (child && typeof child === "object") freeze(child);
  }
}

export function parsePublicPolicyContent(bytes: Uint8Array, sha256: string, now = new Date()): PublicContentState {
  if (!Number.isFinite(now.getTime()) || bytes.length > MAX_PUBLIC_CONTENT_BYTES ||
    createHash("sha256").update(bytes).digest("hex") !== sha256) {
    return { status: "unavailable", reason: "invalid_content" };
  }
  try {
    const json = new TextDecoder("utf-8", { fatal: true }).decode(bytes);
    const parsed = publicContentBundleSchema.safeParse(JSON.parse(json));
    if (!parsed.success) return { status: "unavailable", reason: "invalid_content" };
    for (const document of parsed.data.documents) {
      if (publicContentVersion(document.content) !== document.version ||
        Date.parse(document.approval.approved_at) > now.getTime() ||
        Date.parse(document.approval.approved_at) > Date.parse(document.content.effective_at)) {
        return { status: "unavailable", reason: "invalid_content" };
      }
    }
    freeze(parsed.data);
    return { status: "available", bundle: parsed.data };
  } catch {
    return { status: "unavailable", reason: "invalid_content" };
  }
}

export async function readPublicPolicyContent(config: PublicPolicyConfig, now = new Date()): Promise<PublicContentState> {
  if (!config.file && !config.sha256) return { status: "unavailable", reason: "not_configured" };
  if (!config.file || !isAbsolute(config.file) || !config.sha256 || !/^[a-f0-9]{64}$/.test(config.sha256)) {
    return { status: "unavailable", reason: "invalid_configuration" };
  }
  try {
    const file = await open(config.file, constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK);
    try {
      const stat = await file.stat();
      if (!stat.isFile() || stat.size > MAX_PUBLIC_CONTENT_BYTES) return { status: "unavailable", reason: "invalid_content" };
      const bytes = Buffer.alloc(MAX_PUBLIC_CONTENT_BYTES + 1);
      let length = 0;
      while (length < bytes.length) {
        const result = await file.read(bytes, length, bytes.length - length, null);
        if (!result.bytesRead) break;
        length += result.bytesRead;
      }
      return parsePublicPolicyContent(bytes.subarray(0, length), config.sha256, now);
    } finally {
      await file.close();
    }
  } catch {
    return { status: "unavailable", reason: "unreadable" };
  }
}

export function loadPublicPolicyContent() {
  return readPublicPolicyContent({
    file: process.env.PUBLIC_POLICY_CONTENT_FILE,
    sha256: process.env.PUBLIC_POLICY_CONTENT_SHA256,
  });
}
