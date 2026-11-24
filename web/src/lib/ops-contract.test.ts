import { describe, expect, it } from "vitest";
import { opsEventPageSchema, opsOperationID, opsProjection, opsReceiptSchema, opsRightsPageSchema } from "./ops-contract";
import { opsEventFixture, opsFixtureID, opsRightsFixture } from "../../tests/ops-fixtures";

describe("redacted view projections", () => {
  it("accepts explicit fixture projections", () => {
    expect(opsEventPageSchema.safeParse(opsEventFixture.data).success).toBe(true);
    expect(opsRightsPageSchema.safeParse(opsRightsFixture.data).success).toBe(true);
  });

  it.each(["account_id", "id", "email", "payload", "token", "url", "message"])("rejects %s in an event", (key) => {
    const page = { ...opsEventFixture.data, items: [{ ...opsEventFixture.data.items[0], [key]: "private-value" }] };
    expect(opsEventPageSchema.safeParse(page).success).toBe(false);
  });

  it("rejects wire identifiers until the adapter selects redacted fields", () => {
    expect(opsRightsPageSchema.safeParse({ ...opsRightsFixture.data, items: [{ ...opsRightsFixture.data.items[0], account_id: opsFixtureID }] }).success).toBe(false);
  });

  it("does not accept released processing or completed deletion", () => {
    expect(opsRightsPageSchema.safeParse({ ...opsRightsFixture.data, processing: "complete" }).success).toBe(false);
    expect(opsRightsPageSchema.safeParse({ ...opsRightsFixture.data, items: [{ ...opsRightsFixture.data.items[0], state: "deleted" }] }).success).toBe(false);
  });

  it("retains null inventory counts separately from zero", () => {
    const parsed = opsRightsPageSchema.parse(opsRightsFixture.data);
    expect(parsed.items[0].categories?.map((entry) => entry.item_count)).toEqual([null, 0]);
  });

  it("bounds records and refuses unknown vocabulary", () => {
    expect(opsEventPageSchema.safeParse({ ...opsEventFixture.data, items: Array(101).fill(opsEventFixture.data.items[0]) }).success).toBe(false);
    expect(opsEventPageSchema.safeParse({ ...opsEventFixture.data, items: [{ ...opsEventFixture.data.items[0], outcome: "deleted" }] }).success).toBe(false);
  });

  it.each(["garbage", "javascript:alert(1)", "https://example.test/private", undefined])("does not display an invalid operation reference %s", (value) => {
    expect(opsOperationID(value)).toBeUndefined();
  });

  it("rejects malformed status records rather than inventing a terminal result", () => {
    expect(opsReceiptSchema.safeParse({ operation_id: opsFixtureID, status: "complete" }).success).toBe(false);
    expect(opsProjection({ status: "ready", source: "server", data: { operation_id: "invalid", status: "confirmed" } }, opsReceiptSchema)).toEqual({ status: "unknown" });
  });
});
