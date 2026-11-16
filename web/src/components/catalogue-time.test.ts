import { expect, it } from "vitest";
import { indiaInput, indiaTimestamp } from "./catalogue-controls";
import { batchInputSchema } from "@/lib/catalogue-contract";

it("converts India input to the same UTC instant and back", () => {
  expect(indiaTimestamp("2027-12-01T11:00")).toBe("2027-12-01T05:30:00.000Z");
  expect(indiaInput("2027-12-01T05:30:00Z")).toBe("2027-12-01T11:00");
  expect(indiaTimestamp("2028-02-29T00:15")).toBe("2028-02-28T18:45:00.000Z");
});
it.each([
  "",
  "2027-02-29T11:00",
  "2027-02-30T11:00",
  "2027-13-01T11:00",
  "2027-12-01T24:00",
  "2027-12-01T11:60",
  "2027-12-01",
  "2027-12-01T11:00Z",
])("rejects invalid local calendar value %s", (input) => {
  expect(() => indiaTimestamp(input)).toThrow();
});
it("enforces draft window ordering while deferring sale-after-start to publication", () => {
  const input = {
    title: "Controlled batch",
    starts_at: "2027-12-01T05:30:00Z",
    ends_at: null,
    sales_open_at: "2027-11-01T00:00:00Z",
    sales_close_at: "2027-11-30T00:00:00Z",
    schedule_disclosure: "",
    schedule_approval_ref: "",
    reason: "Operator edit",
  };
  expect(batchInputSchema.safeParse(input).success).toBe(true);
  expect(
    batchInputSchema.safeParse({
      ...input,
      sales_open_at: input.sales_close_at,
    }).success,
  ).toBe(false);
  expect(
    batchInputSchema.safeParse({
      ...input,
      sales_close_at: "2027-12-02T00:00:00Z",
    }).success,
  ).toBe(true);
  expect(
    batchInputSchema.safeParse({ ...input, ends_at: input.starts_at }).success,
  ).toBe(false);
});
