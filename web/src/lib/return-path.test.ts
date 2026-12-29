import { expect, it } from "vitest";
import { safeReturnPath, completeProfilePath } from "./return-path";

it.each([
  "/account",
  "/account/complete-profile",
  "/notifications",
  "/notifications/preferences",
  "/learn/batch-1/classes/class-2",
  "/staff/permissions",
  "/teach/batch-1/materials",
])("preserves the local destination %s", (path) => {
  expect(safeReturnPath(path)).toBe(path);
});

it.each([
  undefined,
  ["/account", "/staff"],
  { path: "/account" },
  "https://outside.example/learn",
  "//outside.example/learn",
  "/\\outside.example",
  "/%2f%2foutside.example",
  "/learn/../../auth/logout",
  "/learn/%2e%2e/auth/logout",
  "/learn\n/unsafe",
  "/login",
  "/auth/callback",
  "/unknown",
  "/account/unknown",
  "/notifications/other",
  "/notifications/preferences/other",
  "/courses",
])("falls back for unsafe or unsupported return path %s", (path) => {
  expect(safeReturnPath(path)).toBe("/account");
});

it("drops arbitrary query values and fragments from the return destination", () => {
  expect(
    safeReturnPath("/learn/batch-1?token=secret#access_token=secret"),
  ).toBe("/learn/batch-1");
});

const batch = "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb";
const order = "11111111-2222-3333-4444-555555555555";
it.each([`/assessments/${order}`, `/assessments/attempts/${order}`, `/assessments/attempts/${order}/result`, `/assessments/checkout/${order}`, "/assessments/certificates"])("preserves exact assessment continuation %s through profile completion", path => {
  expect(safeReturnPath(path)).toBe(path);
  expect(safeReturnPath(completeProfilePath(path))).toBe(completeProfilePath(path));
  expect(safeReturnPath(path + "?return_to=https://outside.example")).toBe("/account");
  expect(safeReturnPath(path + "#token=private")).toBe("/account");
  expect(safeReturnPath(path + "/other")).toBe("/account");
});
it.each(["/assessments/checkout/invalid", "/assessments/attempts/invalid", "/assessments/verify", `/assessments/verify/${order}`, `/assessments/${batch.toUpperCase()}`, `/assessments/%31${order.slice(1)}`, "/assessments/00000000-0000-0000-0000-000000000000", "/assessments/checkout/00000000-0000-0000-0000-000000000000"])("rejects unsupported assessment continuation %s", path => { expect(safeReturnPath(path)).toBe("/account"); });
it.each(["refunds", "documents"])(
  "preserves the owned %s continuation without extra query or nesting",
  (section) => {
    const path = `/orders/${order}/${section}`;
    expect(safeReturnPath(path)).toBe(path);
    expect(safeReturnPath(completeProfilePath(path))).toBe(
      completeProfilePath(path),
    );
    expect(safeReturnPath(path + "?token=x")).toBe("/account");
    expect(safeReturnPath(path + "/other")).toBe("/account");
  },
);
it("keeps an already wrapped one-level profile return during managed sign-in", () => {
  const target = `/account/complete-profile?return_to=${encodeURIComponent(`/orders/${order}`)}`;
  expect(completeProfilePath(target)).toBe(target);
});
it.each([
  `/checkout?batch=${batch}`,
  `/orders/${order}`,
  `/account/complete-profile?return_to=${encodeURIComponent(`/checkout?batch=${batch}`)}`,
  `/account/complete-profile?return_to=${encodeURIComponent(`/orders/${order}`)}`,
])("preserves the narrow payment destination %s", (path) => {
  expect(safeReturnPath(path)).toBe(path);
});
it.each([
  "/checkout",
  "/checkout?batch=00000000-0000-0000-0000-000000000000",
  `/checkout?batch=${batch.toUpperCase()}`,
  `/checkout?batch=${batch}&batch=${order}`,
  `/checkout?batch=${batch}&amount=1`,
  `/checkout?batch=${batch}#payment=secret`,
  `/checkout?batch=%62${batch.slice(1)}`,
  `/orders/${order}?payment_id=secret`,
  `/orders/${order}#signature=secret`,
  `/orders/${order}/unknown`,
  "/account/complete-profile?return_to=https%3A%2F%2Foutside.example",
  "/account/complete-profile?return_to=%252Forders%252F" + order,
  "/account/complete-profile?return_to=" +
    encodeURIComponent(
      `/account/complete-profile?return_to=${encodeURIComponent(`/orders/${order}`)}`,
    ),
])("rejects noncanonical or expanded payment return %s", (path) => {
  expect(safeReturnPath(path)).toBe("/account");
});
