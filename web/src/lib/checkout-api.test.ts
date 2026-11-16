import { afterEach, expect, it, vi } from "vitest";
import { createApiClient } from "./api";
import {
  checkoutIds as ids,
  quoteFixture,
  orderFixture,
} from "../../tests/checkout-fixture";
import { jsonReply } from "../../tests/session-fixture";

afterEach(() => vi.unstubAllGlobals());
const client = () => createApiClient("http://localhost:8080");
it("creates a server quote with versions and no browser price, preserving the original UUID", async () => {
  let request: RequestInit | undefined;
  let path = "";
  vi.stubGlobal("fetch", async (url: URL, init: RequestInit) => {
    request = init;
    path = url.pathname;
    return jsonReply({ quote: quoteFixture() }, 201);
  });
  const body = {
    batch_id: ids.batch,
    price_version_id: ids.price,
    policy_version_id: ids.policy,
  };
  expect(
    (await client().createQuote("csrf", body, ids.quote)).quote.total_paise,
  ).toBe(118001);
  expect(path).toBe("/v1/checkout-quotes");
  expect(JSON.parse(String(request?.body))).toEqual(body);
  expect(request).toMatchObject({
    method: "POST",
    credentials: "include",
    cache: "no-store",
  });
  expect(new Headers(request?.headers).get("X-CSRF-Token")).toBe("csrf");
  expect(new Headers(request?.headers).get("Idempotency-Key")).toBe(ids.quote);
});
it.each([201, 202])(
  "accepts a typed order at HTTP%s without treating it as enrolment",
  async (status) => {
    vi.stubGlobal("fetch", async () =>
      jsonReply({ order: orderFixture() }, status),
    );
    const result = await client().createCheckout("csrf", ids.quote, ids.order);
    expect(result.order.enrollment_state).toBeNull();
    expect(result.pending).toBe(status === 202);
  },
);
it("does not relax the existing profile202 receipt guard", async () => {
  vi.stubGlobal("fetch", async () => jsonReply({ order: orderFixture() }, 202));
  await expect(
    client().updateProfile(
      "csrf",
      { name: "Person", phone: "9876543211", expected_revision: 1 },
      ids.quote,
    ),
  ).rejects.toMatchObject({ code: "invalid_response" });
});
it.each(["unreachable", "invalid_response"])(
  "keeps ambiguous order creation unretried: %s",
  async (failure) => {
    const fetch = vi.fn(async () => {
      if (failure === "unreachable") throw new TypeError("Connection lost");
      return new Response("invalid", { status: 502 });
    });
    vi.stubGlobal("fetch", fetch);
    await expect(
      client().createCheckout("csrf", ids.quote, ids.order),
    ).rejects.toMatchObject({ code: failure });
    expect(fetch).toHaveBeenCalledTimes(1);
  },
);
it.each(["quote", "order", "operation"])(
  "rejects another %s identity during recovery",
  async (kind) => {
    vi.stubGlobal("fetch", async () =>
      jsonReply(
        kind === "quote"
          ? { quote: quoteFixture() }
          : kind === "order"
            ? { order: orderFixture() }
            : {
                operation_id: ids.order,
                status: "confirmed",
                order_id: ids.order,
                error_code: null,
              },
      ),
    );
    await expect(
      kind === "quote"
        ? client().quote(ids.batch)
        : kind === "order"
          ? client().order(ids.batch)
          : client().checkoutOperation(ids.batch),
    ).rejects.toMatchObject({ code: "invalid_response" });
  },
);
it.each([
  "tax_breakdown",
  "refund_terms",
  "server_now",
  "price_version_id",
  "expires_at",
])("rejects a quote missing %s", async (field) => {
  const quote: Record<string, unknown> = quoteFixture();
  delete quote[field];
  vi.stubGlobal("fetch", async () => jsonReply({ quote }));
  await expect(client().quote(ids.quote)).rejects.toMatchObject({
    code: "invalid_response",
  });
});
it("rejects mismatched provider amount instead of opening a different total", async () => {
  const order = orderFixture();
  order.checkout.amount_paise++;
  vi.stubGlobal("fetch", async () => jsonReply({ order }));
  await expect(client().order(ids.order)).rejects.toMatchObject({
    code: "invalid_response",
  });
});
it("rejects permission to replace an unresolved current attempt", async () => {
  vi.stubGlobal("fetch", async () =>
    jsonReply({
      attempt: {
        operation_id: ids.order,
        order_id: ids.order,
        status: "pending",
        error_code: null,
      },
      allowed_actions: { create_new: true },
      review_reasons: [],
    }),
  );
  await expect(client().purchaseAttempt(ids.batch)).rejects.toMatchObject({
    code: "invalid_response",
  });
});
it("preserves a known expired order for recovery even when creation is forbidden", async () => {
  const data = {
    attempt: {
      operation_id: ids.order,
      order_id: ids.order,
      status: "confirmed",
      error_code: null,
    },
    allowed_actions: { create_new: false },
    review_reasons: ["expired_order_review"],
  };
  vi.stubGlobal("fetch", async () => jsonReply(data));
  await expect(client().purchaseAttempt(ids.batch)).resolves.toEqual(data);
});
