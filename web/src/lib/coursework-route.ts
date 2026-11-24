import type { Role } from "./identity-contract";
import { isCanonicalId } from "./identifiers";

export type CourseworkResourceRoute = {
  resource: "materials" | "assignments";
  batchId?: string;
};

export function courseworkRoute(section: readonly string[]): CourseworkResourceRoute | null {
  const [resource, batchId] = section;
  if ((resource !== "materials" && resource !== "assignments") ||
      section.length > 2 || (section.length === 2 && !isCanonicalId(batchId))) return null;
  return { resource, ...(batchId ? { batchId } : {}) };
}

export function courseworkRoles(space: "student" | "instructor" | "staff"): Role[] {
  return space === "student" ? ["student"] : space === "instructor" ? ["instructor"] : ["admin", "super_admin"];
}
