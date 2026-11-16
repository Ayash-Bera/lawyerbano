import { expect, it } from "vitest";
import {
  courseInputSchema,
  batchInputSchema,
  reasonSchema,
} from "./catalogue-contract";

const letter = "𐐀";
const course = {
  slug: "controlled-law",
  title: "Controlled course",
  summary: "",
  description: "",
  image_url: "",
  content_approval_ref: "",
  reason: "Operator review",
};
it.each([
  ["title", 200],
  ["summary", 1000],
  ["description", 20000],
  ["content_approval_ref", 500],
] as const)("validates %s by Unicode code points", (field, limit) => {
  expect(
    courseInputSchema.safeParse({ ...course, [field]: letter.repeat(limit) })
      .success,
  ).toBe(true);
  expect(
    courseInputSchema.safeParse({
      ...course,
      [field]: letter.repeat(limit + 1),
    }).success,
  ).toBe(false);
});
it("counts reason limits in code points at both ends", () => {
  expect(reasonSchema.safeParse(letter.repeat(3)).success).toBe(true);
  expect(reasonSchema.safeParse(letter.repeat(2)).success).toBe(false);
  expect(reasonSchema.safeParse(letter.repeat(500)).success).toBe(true);
  expect(reasonSchema.safeParse(letter.repeat(501)).success).toBe(false);
});
it.each([
  ["title", 200],
  ["schedule_disclosure", 4000],
  ["schedule_approval_ref", 500],
] as const)("validates batch %s without a UTF-16 limit", (field, limit) => {
  const batch = {
    title: "Controlled batch",
    starts_at: "2027-12-01T05:30:00Z",
    ends_at: null,
    sales_open_at: "2027-11-01T00:00:00Z",
    sales_close_at: "2027-11-30T00:00:00Z",
    schedule_disclosure: "",
    schedule_approval_ref: "",
    reason: "Operator review",
  };
  expect(
    batchInputSchema.safeParse({ ...batch, [field]: letter.repeat(limit) })
      .success,
  ).toBe(true);
  expect(
    batchInputSchema.safeParse({ ...batch, [field]: letter.repeat(limit + 1) })
      .success,
  ).toBe(false);
});
