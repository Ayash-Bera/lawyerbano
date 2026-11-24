import { expect, it } from "vitest";
import { courseworkRoles, courseworkRoute } from "./coursework-route";

const batch = "11111111-1111-4111-8111-111111111111";
it.each(["materials", "assignments"])("resolves %s chooser and batch routes", resource => {
  expect(courseworkRoute([resource])).toEqual({ resource });
  expect(courseworkRoute([resource, batch])).toEqual({ resource, batchId: batch });
});
it.each([[], ["questions"], ["materials", ""], ["materials", "not-a-batch"], ["assignments", "00000000-0000-0000-0000-000000000000"], ["materials", batch, "extra"], ["assignments", "AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA"]].map(section => ({ section })))("rejects unsupported shape $section", ({ section }) => {
  expect(courseworkRoute(section)).toBeNull();
});
it("keeps coursework roles separate from roster and platform authority", () => {
  expect(courseworkRoles("student")).toEqual(["student"]);
  expect(courseworkRoles("instructor")).toEqual(["instructor"]);
  expect(courseworkRoles("staff")).toEqual(["admin", "super_admin"]);
});
