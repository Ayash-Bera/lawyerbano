import { afterEach, expect, it, vi } from "vitest";
import { createApiClient } from "./api";
import { publicCourseFixture } from "../../tests/catalogue-fixture";
import { jsonReply } from "../../tests/session-fixture";

afterEach(() => vi.unstubAllGlobals());
const client = createApiClient("http://localhost:8080");
function serve(course: unknown) {
  vi.stubGlobal("fetch", async (url: URL) =>
    jsonReply(
      url.pathname === "/v1/courses"
        ? { courses: [course], next_cursor: null }
        : { course },
    ),
  );
}
it("accepts a complete approved offer contract on both list and detail", async () => {
  const course = publicCourseFixture();
  serve(course);
  expect((await client.courses()).courses).toEqual([course]);
  expect((await client.course(course.slug)).course).toEqual(course);
});
it("accepts an unavailable offer as an empty batch list without inventing disclosures", async () => {
  const course = { ...publicCourseFixture(), batches: [] };
  serve(course);
  expect((await client.courses()).courses[0].batches).toEqual([]);
  expect((await client.course(course.slug)).course.batches).toEqual([]);
});
it.each([
  "price_version_id",
  "policy_version_id",
  "refund_terms",
  "schedule_disclosure",
  "timezone",
  "class_attendance_percent",
  "certificate_classes_percent",
])("rejects an offer missing %s on list and detail", async (field) => {
  const course = publicCourseFixture();
  const batch: Record<string, unknown> = { ...course.batches[0] };
  delete batch[field];
  serve({ ...course, batches: [batch] });
  await expect(client.courses()).rejects.toMatchObject({
    code: "invalid_response",
  });
  await expect(client.course(course.slug)).rejects.toMatchObject({
    code: "invalid_response",
  });
});
it.each([
  ["price_version_id", " "],
  ["policy_version_id", ""],
  ["refund_terms", ""],
  ["refund_terms", " \n\t"],
  ["refund_terms", null],
  ["schedule_disclosure", ""],
  ["schedule_disclosure", " \n\t"],
  ["timezone", "America/Los_Angeles"],
  ["class_attendance_percent", 44],
  ["certificate_classes_percent", 46],
])(
  "rejects invalid %s disclosure %j without substituting defaults",
  async (field, value) => {
    const course = publicCourseFixture();
    serve({ ...course, batches: [{ ...course.batches[0], [field]: value }] });
    await expect(client.courses()).rejects.toMatchObject({
      code: "invalid_response",
    });
  },
);
