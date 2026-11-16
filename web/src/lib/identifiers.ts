import { z } from "zod";

export const canonicalIdSchema = z
  .guid()
  .refine(
    (value) =>
      value === value.toLowerCase() &&
      value !== "00000000-0000-0000-0000-000000000000",
  );
export function isCanonicalId(value: unknown): value is string {
  return canonicalIdSchema.safeParse(value).success;
}
