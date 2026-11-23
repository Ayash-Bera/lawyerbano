import { expect, it } from "vitest";
import { createApiClient } from "./api";

it("builds only the fixed managed security route from the central origin", () => {
  const client = createApiClient("https://api.example/base?return_to=foreign#fragment");
  expect(client.managedSecurityUrl()).toBe("https://api.example/auth/security");
});

for (const origin of ["", "file:///tmp/account", "https://user:password@api.example"]) {
  it(`refuses an unavailable or invalid security origin ${origin}`, () => {
    expect(() => createApiClient(origin).managedSecurityUrl()).toThrow();
  });
}
