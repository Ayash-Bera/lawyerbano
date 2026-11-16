import { expect, it } from "vitest";
import { safeReturnPath } from "./return-path";

it.each([
  "/account",
  "/account/complete-profile",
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
  "/courses",
])("falls back for unsafe or unsupported return path %s", (path) => {
  expect(safeReturnPath(path)).toBe("/account");
});

it("drops arbitrary query values and fragments from the return destination", () => {
  expect(
    safeReturnPath("/learn/batch-1?token=secret#access_token=secret"),
  ).toBe("/learn/batch-1");
});
