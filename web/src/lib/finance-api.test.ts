import { afterEach, expect, it, vi } from "vitest";
import { createApiClient } from "./api";
import { jsonReply } from "../../tests/session-fixture";
const id = "11111111-1111-4111-8111-111111111111";
const other = "22222222-2222-4222-8222-222222222222";
const receipt = {
  operation_id: id,
  status: "pending",
  resource_kind: "refund",
  resource_id: null,
  error_code: null,
};
const client = () => createApiClient("http://127.0.0.1:8080");
afterEach(() => vi.unstubAllGlobals());
it("sends refund requests once with current CSRF, original key and no-store credentials", async () => {
  const fetch = vi.fn(async () => jsonReply(receipt, 202));
  vi.stubGlobal("fetch", fetch);
  expect(
    await client().requestRefund(
      "csrf",
      other,
      { reason: "Review purchased policy" },
      id,
    ),
  ).toEqual(receipt);
  expect(fetch).toHaveBeenCalledTimes(1);
  const [url, init] = fetch.mock.calls[0] as unknown as [URL, RequestInit];
  expect(url.pathname).toBe(`/v1/orders/${other}/refunds`);
  expect(init).toMatchObject({
    method: "POST",
    cache: "no-store",
    credentials: "include",
  });
  expect(new Headers(init.headers).get("Idempotency-Key")).toBe(id);
  expect(new Headers(init.headers).get("X-CSRF-Token")).toBe("csrf");
});
it("rejects a different receipt key during reconciliation", async () => {
  vi.stubGlobal("fetch", async () => jsonReply(receipt));
  await expect(client().financeOperation(other)).rejects.toMatchObject({
    code: "invalid_response",
  });
});
it("does not retry a lost refund response", async () => {
  const fetch = vi.fn(async () => {
    throw new TypeError("lost");
  });
  vi.stubGlobal("fetch", fetch);
  await expect(
    client().requestRefund("csrf", other, { reason: "Review" }, id),
  ).rejects.toMatchObject({ code: "unreachable" });
  expect(fetch).toHaveBeenCalledTimes(1);
});
it("downloads a PDF only through the configured authenticated API", async () => {
  const grant = {
    download_id: id,
    content_path: `/v1/downloads/${id}`,
    expires_at: "2027-01-01T00:00:00Z",
  };
  const fetch = vi.fn(
    async () =>
      new Response("%PDF", { headers: { "Content-Type": "application/pdf" } }),
  );
  vi.stubGlobal("fetch", fetch);
  const result = await client().downloadContent(grant, "application/pdf");
  expect(result.type).toBe("application/pdf");
  const [url, init] = fetch.mock.calls[0] as unknown as [URL, RequestInit];
  expect(url.href).toBe(`http://127.0.0.1:8080/v1/downloads/${id}`);
  expect(init).toMatchObject({ credentials: "include", cache: "no-store" });
});
it("refuses HTML download responses and preserves JSON denial errors", async () => {
  const grant = {
    download_id: id,
    content_path: `/v1/downloads/${id}`,
    expires_at: "2027-01-01T00:00:00Z",
  };
  vi.stubGlobal(
    "fetch",
    async () =>
      new Response("html", { headers: { "Content-Type": "text/html" } }),
  );
  await expect(
    client().downloadContent(grant, "application/pdf"),
  ).rejects.toMatchObject({ code: "invalid_response" });
  vi.stubGlobal("fetch", async () =>
    jsonReply({ code: "forbidden", message: "Denied" }, 403),
  );
  await expect(
    client().downloadContent(grant, "application/pdf"),
  ).rejects.toMatchObject({ code: "forbidden", status: 403 });
});
