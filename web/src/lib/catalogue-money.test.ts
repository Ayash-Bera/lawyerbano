import { expect, it } from "vitest";
import { parseRupees, paiseToRupees } from "./catalogue-money";
import { formatMoney } from "./format";

it.each([
  ["0.01", 1, "0.01"],
  ["1999.9", 199990, "1999.90"],
  ["89999999999999.99", 8999999999999999, "89999999999999.99"],
  ["90000000000000.00", 9000000000000000, "90000000000000.00"],
])("converts %s exactly to paise and back", (input, paise, output) => {
  expect(parseRupees(input)).toBe(paise);
  expect(paiseToRupees(paise)).toBe(output);
});

it.each([
  "",
  "0",
  "-1",
  "+1",
  "1e3",
  "1.001",
  "1,000",
  "NaN",
  "Infinity",
  "0x10",
  "90000000000000.01",
  "90071992547409.92",
])("rejects invalid price %s", (input) => {
  expect(() => parseRupees(input)).toThrow();
});

it.each([-1, 1.5, 9000000000000001, Number.MAX_SAFE_INTEGER + 1, Infinity])(
  "rejects unsafe paise %s",
  (input) => {
    expect(() => paiseToRupees(input)).toThrow();
  },
);

it("formats the last paise below the upper limit without rounding it away", () => {
  expect(formatMoney(8999999999999999)).toBe("₹8,99,99,99,99,99,999.99");
});
