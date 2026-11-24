import { isCanonicalId } from "./identifiers";
import type { RecordingScope } from "./media-contract";

export type RecordingRoute =
  | { kind: "choose-batch" }
  | { kind: "list"; batchId?: string }
  | { kind: "detail"; recordingId: string };

export function recordingRoute(scope: RecordingScope, section: readonly string[]): RecordingRoute | null {
  if (section[0] !== "recordings") return null;
  if (section.length === 1) return scope === "learn" ? { kind: "choose-batch" } : { kind: "list" };
  if (section.length === 2 && isCanonicalId(section[1])) return { kind: "detail", recordingId: section[1] };
  if (scope === "learn" && section.length === 3 && section[1] === "batches" && isCanonicalId(section[2])) {
    return { kind: "list", batchId: section[2] };
  }
  return null;
}
