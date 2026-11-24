import type { Lead } from "@/lib/identity-contract";
import { isCanonicalId } from "@/lib/identifiers";
import { Badge } from "./ui/badge";

export type CallbackCourseLinkState =
  | { status: "loading" | "unavailable" | "denied" | "stale" }
  | { status: "ready"; course: Pick<Lead, "course_id" | "course_title"> };

// Ready data must come from the current authorized staff response, never a public catalogue lookup.
export function CallbackCourseLink({ linkage }: { linkage: CallbackCourseLinkState }) {
  if (linkage.status !== "ready") {
    return <p role="status" className="text-sm text-muted-foreground">{linkage.status === "loading" ? "Checking enquiry course context..." : "Enquiry course context unavailable."}</p>;
  }
  const { course_id: id, course_title: title } = linkage.course;
  if (id === null && title === null) return <Badge variant="secondary">General enquiry</Badge>;
  if (!isCanonicalId(id)) return <p role="status" className="text-sm text-muted-foreground">Enquiry course context unavailable.</p>;
  return (
    <div className="space-y-2 text-sm">
      <p className="font-medium">{title?.trim() || "Linked course unavailable"}</p>
      <p className="break-all text-xs text-muted-foreground">Course reference: {id}</p>
      <p className="text-xs text-muted-foreground">Private enquiry context. This does not confirm that the course is open for purchase.</p>
    </div>
  );
}
