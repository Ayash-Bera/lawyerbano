import { expect, it } from "vitest";
import {
  financeOperationSchema,
  downloadGrantSchema,
  refundDecisionSchema,
  exportInputSchema,
  formatSettlementMoney,
  settlementSchema,
  disputeSchema,
} from "./finance-contract";
import {
  disputeFixture,
  documentFixture,
  refundFixture,
} from "../../tests/finance-fixture";
import {
  documentSchema,
  refundSchema,
  exportAttemptSchema,
} from "./finance-contract";
const id = "11111111-1111-4111-8111-111111111111";
it("requires a narrow finance receipt and terminal rejection reason", () => {
  const receipt = {
    operation_id: id,
    status: "pending",
    resource_kind: "refund",
    resource_id: null,
    error_code: null,
  };
  expect(financeOperationSchema.safeParse(receipt).success).toBe(true);
  expect(
    financeOperationSchema.safeParse({ ...receipt, status: "rejected" })
      .success,
  ).toBe(false);
  expect(
    financeOperationSchema.safeParse({ ...receipt, resource_kind: "account" })
      .success,
  ).toBe(false);
});
it.each([
  "https://other.test/v1/downloads/" + id,
  "//other.test/file",
  "/v1/downloads/" + id + "?token=x",
  "/v1/downloads/../../me",
])("rejects unsafe download path %s", (path) => {
  expect(
    downloadGrantSchema.safeParse({
      download_id: id,
      expires_at: "2027-01-01T00:00:00Z",
      content_path: path,
    }).success,
  ).toBe(false);
});
it("binds the download path to its grant ID", () => {
  expect(
    downloadGrantSchema.safeParse({
      download_id: id,
      expires_at: "2027-01-01T00:00:00Z",
      content_path: "/v1/downloads/" + id,
    }).success,
  ).toBe(true);
  expect(
    downloadGrantSchema.safeParse({
      download_id: id,
      expires_at: "2027-01-01T00:00:00Z",
      content_path: "/v1/downloads/22222222-2222-4222-8222-222222222222",
    }).success,
  ).toBe(false);
});
it("requires explicit refund access treatment and the refund minimum", () => {
  const input = {
    expected_revision: 1,
    decision: "approve",
    reason: "Course request",
    amount_paise: 100,
  };
  expect(refundDecisionSchema.safeParse(input).success).toBe(false);
  expect(
    refundDecisionSchema.safeParse({ ...input, access_treatment: "retain" })
      .success,
  ).toBe(true);
  expect(
    refundDecisionSchema.safeParse({
      ...input,
      amount_paise: 99,
      access_treatment: "retain",
    }).success,
  ).toBe(false);
  expect(
    refundDecisionSchema.safeParse({ ...input, decision: "reject" }).success,
  ).toBe(false);
});
it("accepts supplementary prose at the code-point limit and rejects NUL", () => {
  const input = {
    expected_revision: 1,
    decision: "reject",
    reason: "𐐀".repeat(2000),
  };
  expect(refundDecisionSchema.safeParse(input).success).toBe(true);
  expect(
    refundDecisionSchema.safeParse({ ...input, reason: input.reason + "a" })
      .success,
  ).toBe(false);
  expect(
    refundDecisionSchema.safeParse({ ...input, reason: "a\0b" }).success,
  ).toBe(false);
});
it("validates inclusive/exclusive report dates without browser timezone arithmetic", () => {
  const input = {
    dataset: "payments",
    scope: { kind: "platform", id: "" },
    from: "2027-01-01",
    to: "2027-02-01",
  };
  expect(exportInputSchema.safeParse(input).success).toBe(true);
  for (const change of [
    { to: "2027-02-02" },
    { to: "2027-01-01" },
    { from: "2027-02-30" },
  ])
    expect(exportInputSchema.safeParse({ ...input, ...change }).success).toBe(
      false,
    );
});
it("preserves signed settlement paise exactly at the upper boundary", () => {
  expect(formatSettlementMoney("-8999999999999999", "INR")).toBe(
    "-₹8,99,99,99,99,99,999.99",
  );
  expect(formatSettlementMoney(null, "INR")).toBe("Not reported");
});

it("formats int64 aggregate strings without rounding or inventing currency", () => {
  expect(formatSettlementMoney("9223372036854775807", "INR")).toBe(
    "₹92,23,37,20,36,85,47,758.07",
  );
  expect(formatSettlementMoney("-9223372036854775807", "INR")).toBe(
    "-₹92,23,37,20,36,85,47,758.07",
  );
  expect(formatSettlementMoney("100", null)).toBe(
    "100 minor units (currency unavailable)",
  );
  expect(formatSettlementMoney("9007199254740993", "INR")).toBe(
    "₹9,00,71,99,25,47,409.93",
  );
});
const settlement = {
  id,
  provider_settlement_id: "test",
  status: "observed",
  currency: null,
  gross_paise: null,
  fees_paise: null,
  fee_tax_paise: null,
  net_paise: null,
  bank_reference: null,
  settled_at: null,
  observed_at: "2027-01-01T00:00:00Z",
  reconciliation_status: "pending",
};
it.each([
  "+1",
  "1e3",
  "01",
  "-0",
  " 1",
  "1.0",
  "9223372036854775808",
  "-9223372036854775809",
  9007199254740993,
])("rejects noncanonical report amount %s", (value) => {
  expect(
    settlementSchema.safeParse({ ...settlement, net_paise: value }).success,
  ).toBe(false);
});
it("allows only derived net to be negative and retains all null provider fields", () => {
  expect(settlementSchema.parse(settlement)).toEqual(settlement);
  expect(
    settlementSchema.safeParse({
      ...settlement,
      net_paise: "-9223372036854775808",
    }).success,
  ).toBe(true);
  for (const field of ["gross_paise", "fees_paise", "fee_tax_paise"])
    expect(
      settlementSchema.safeParse({ ...settlement, [field]: "-1" }).success,
    ).toBe(false);
  expect(
    disputeSchema.safeParse({ ...disputeFixture(), amount_paise: "-1" })
      .success,
  ).toBe(false);
});
it("rejects pending resource records with no recoverable original operation", () => {
  expect(
    documentSchema.safeParse({
      ...documentFixture(),
      operation_status: "pending",
      last_operation_id: null,
    }).success,
  ).toBe(false);
  expect(
    refundSchema.safeParse({
      ...refundFixture(),
      operation_status: "pending",
      last_operation_id: null,
    }).success,
  ).toBe(false);
  expect(
    disputeSchema.safeParse({
      ...disputeFixture(),
      operation_status: "pending",
      last_operation_id: null,
    }).success,
  ).toBe(false);
});
it.each(["USD", "JPY"])(
  "preserves a supplied %s dispute currency without changing refund currency",
  (currency) => {
    expect(
      disputeSchema.parse({ ...disputeFixture(), currency }).currency,
    ).toBe(currency);
    expect(
      refundSchema.safeParse({ ...refundFixture(), currency }).success,
    ).toBe(false);
  },
);
it.each(["usd", "US", "USDD", "U1D", " USD", "USD\n", null])(
  "rejects malformed dispute currency %j",
  (currency) => {
    expect(
      disputeSchema.safeParse({ ...disputeFixture(), currency }).success,
    ).toBe(false);
  },
);
it("does not allow a replacement export while its current operation is pending", () => {
  expect(
    exportAttemptSchema.safeParse({
      attempt: {
        operation_id: id,
        status: "pending",
        resource_kind: "export",
        resource_id: null,
        error_code: null,
      },
      allowed_actions: { create_new: true },
    }).success,
  ).toBe(false);
});
