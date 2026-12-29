import { z } from "zod";
import { ApiError } from "./api";
import { canonicalIdSchema } from "./identifiers";
import { assessmentOrderInputSchema, assessmentOrderRecoveryInputSchema, assessmentStartSchema } from "./assessments-contract";

export const startRecoverySchema = z.object({ key: canonicalIdSchema, input: assessmentStartSchema });
export const orderRecoverySchema = z.object({ key: canonicalIdSchema, input: assessmentOrderInputSchema });
export const checkoutRecoverySchema = z.object({ key: canonicalIdSchema, input: assessmentOrderRecoveryInputSchema });
export const recentAttemptSchema = z.object({ id: canonicalIdSchema, offer_id: canonicalIdSchema });

export function readRecovery<T>(key: string, schema: z.ZodType<T>): T | null {
  try {
    const value = sessionStorage.getItem(`lb:assessment:v1:${key}`);
    return value === null ? null : schema.parse(JSON.parse(value));
  } catch {
    throw new ApiError("storage_unavailable");
  }
}

export function writeRecovery<T>(key: string, value: T) {
  try {
    const serialized = JSON.stringify(value);
    sessionStorage.setItem(`lb:assessment:v1:${key}`, serialized);
    if (sessionStorage.getItem(`lb:assessment:v1:${key}`) !== serialized) throw new Error("Storage rejected");
  } catch {
    throw new ApiError("storage_unavailable");
  }
}

export function clearRecovery(key: string) {
  try { sessionStorage.removeItem(`lb:assessment:v1:${key}`); } catch { /* Retaining a reference is safe; the server handles its replay. */ }
}
