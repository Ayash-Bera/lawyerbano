import Decimal from "decimal.js";

const Money = Decimal.clone({ precision: 40 });
export const MAX_PAISE = 9_000_000_000_000_000;

export function parseRupees(input: string): number {
  const text = input.trim();
  if (text.length > 20 || !/^\d+(?:\.\d{1,2})?$/.test(text))
    throw new Error("Enter rupees with at most two decimal places.");
  const paise = new Money(text).times(100);
  if (!paise.isInteger() || !paise.gt(0) || paise.gt(MAX_PAISE))
    throw new Error("Enter a positive price within the supported limit.");
  return paise.toNumber();
}

export function paiseToRupees(paise: number): string {
  if (!Number.isSafeInteger(paise) || paise < 0 || paise > MAX_PAISE)
    throw new Error("Invalid paise amount.");
  return new Money(paise).dividedBy(100).toFixed(2);
}
