// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, expect, it, vi } from "vitest";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { SessionProvider } from "./session-provider";
import { createSessionController } from "@/lib/session";
import { createApiClient } from "@/lib/api";
import { Checkout, OrderDetails, OrderHistory } from "./checkout";
import { sessionFixture, jsonReply } from "../../tests/session-fixture";
import {
  checkoutIds as ids,
  quoteFixture,
  orderFixture,
} from "../../tests/checkout-fixture";
import { publicCourseFixture } from "../../tests/catalogue-fixture";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});
const caps = {
  authentication: true,
  checkout: true,
  purchases: true,
  callbacks: true,
};
function setup(
  handler?: (url: URL, init: RequestInit) => Promise<Response> | Response,
  capability = caps,
) {
  const me = sessionFixture();
  me.account.id = ids.student;
  const offer = publicCourseFixture();
  vi.stubGlobal("fetch", async (url: URL, init: RequestInit) => {
    if (url.pathname === "/v1/me") return jsonReply(me);
    if (url.pathname === "/v1/capabilities") return jsonReply(capability);
    if (url.pathname === `/v1/me/purchase-attempts/${ids.batch}`)
      return (
        handler?.(url, init) ??
        jsonReply({
          attempt: null,
          allowed_actions: { create_new: true },
          review_reasons: [],
        })
      );
    if (url.pathname === `/v1/batches/${ids.batch}`)
      return jsonReply({
        course: { id: ids.course, slug: offer.slug, title: offer.title },
        batch: {
          ...offer.batches[0],
          id: ids.batch,
          price_version_id: ids.price,
          policy_version_id: ids.policy,
        },
      });
    return (
      handler?.(url, init) ??
      jsonReply(
        { code: "unavailable", message: "Controlled test boundary" },
        503,
      )
    );
  });
  const controller = createSessionController({
    client: createApiClient("http://localhost:8080"),
  });
  return {
    controller,
    wrap: (children: React.ReactNode) =>
      render(
        <SessionProvider controller={controller}>{children}</SessionProvider>,
      ),
  };
}
it("keeps unavailable checkout inert and never loads the hosted script", async () => {
  let posts = 0;
  const { wrap } = setup(
    (_url, init) => {
      if (init.method === "POST") posts++;
      return jsonReply({});
    },
    { ...caps, checkout: false },
  );
  wrap(<Checkout batchId={ids.batch} />);
  expect(
    await screen.findByText("Online enrollment is not available yet."),
  ).toBeVisible();
  expect(
    screen.queryByRole("button", { name: "Review quote" }),
  ).not.toBeInTheDocument();
  expect(document.querySelector('script[src*="razorpay"]')).toBeNull();
  expect(posts).toBe(0);
});
it("holds the original lost creation through quote reload and404 until explicit status confirmation", async () => {
  let quote = quoteFixture();
  let creates = 0;
  let requestKey = "";
  let lookups = 0;
  const { wrap } = setup((url, init) => {
    if (url.pathname.includes("/purchase-attempts/"))
      return jsonReply({
        attempt: null,
        allowed_actions: { create_new: true },
        review_reasons: [],
      });
    if (url.pathname === "/v1/checkout-quotes") {
      quote = {
        ...quote,
        id: new Headers(init.headers).get("Idempotency-Key")!,
      };
      return jsonReply({ quote }, 201);
    }
    if (url.pathname === `/v1/checkout-quotes/${quote.id}`)
      return jsonReply({ quote });
    if (url.pathname === "/v1/checkouts") {
      creates++;
      requestKey = new Headers(init.headers).get("Idempotency-Key")!;
      return jsonReply(
        { code: "payment_unavailable", message: "Response lost after commit" },
        503,
      );
    }
    if (url.pathname === `/v1/checkouts/${requestKey}`) {
      lookups++;
      return lookups === 1
        ? jsonReply({ code: "not_found", message: "Not visible yet" }, 404)
        : jsonReply({
            operation_id: requestKey,
            status: "confirmed",
            order_id: requestKey,
            error_code: null,
          });
    }
    return jsonReply({});
  });
  wrap(<Checkout batchId={ids.batch} />);
  await userEvent.click(
    await screen.findByRole("button", { name: "Review quote" }),
  );
  const create = await screen.findByRole("button", {
    name: "Accept terms and create order",
  });
  fireEvent.click(create);
  fireEvent.click(create);
  expect(
    await screen.findByText("Order creation is unconfirmed."),
  ).toBeVisible();
  await userEvent.click(screen.getByRole("button", { name: "Refresh quote" }));
  expect(create).toBeDisabled();
  await userEvent.click(screen.getByRole("button", { name: "Check creation" }));
  await waitFor(() => expect(lookups).toBe(1));
  expect(create).toBeDisabled();
  expect(creates).toBe(1);
  await userEvent.click(screen.getByRole("button", { name: "Check creation" }));
  expect(
    await screen.findByRole("link", { name: "Continue to your order" }),
  ).toHaveAttribute("href", `/orders/${requestKey}`);
  expect(creates).toBe(1);
});
it("does not permit quote acceptance after the server cutoff", async () => {
  const { wrap } = setup((url, init) => {
    if (url.pathname.includes("/purchase-attempts/"))
      return jsonReply({
        attempt: null,
        allowed_actions: { create_new: true },
        review_reasons: [],
      });
    const quote = quoteFixture();
    quote.id = new Headers(init.headers).get("Idempotency-Key")!;
    quote.expires_at = new Date(
      Date.parse(quote.server_now) - 1000,
    ).toISOString();
    return jsonReply({ quote }, 201);
  });
  wrap(<Checkout batchId={ids.batch} />);
  await userEvent.click(
    await screen.findByRole("button", { name: "Review quote" }),
  );
  expect(
    await screen.findByRole("button", {
      name: "Accept terms and create order",
    }),
  ).toBeDisabled();
  expect(screen.getByText(/This quote has expired/)).toBeVisible();
});
it("requires a fresh reviewed quote after a consumed-quote conflict, even when creation is allowed", async () => {
  let quote = quoteFixture();
  const quotes: string[] = [];
  const creates: { quote_id: string; key: string }[] = [];
  const { wrap } = setup((url, init) => {
    if (url.pathname.includes("/purchase-attempts/"))
      return jsonReply({
        attempt: null,
        allowed_actions: { create_new: true },
        review_reasons: [],
      });
    if (url.pathname === "/v1/checkout-quotes") {
      quote = {
        ...quote,
        id: new Headers(init.headers).get("Idempotency-Key")!,
      };
      quotes.push(quote.id);
      return jsonReply({ quote }, 201);
    }
    if (url.pathname === `/v1/checkout-quotes/${quote.id}`)
      return jsonReply({ quote });
    if (url.pathname === "/v1/checkouts") {
      const key = new Headers(init.headers).get("Idempotency-Key")!;
      creates.push({ quote_id: JSON.parse(String(init.body)).quote_id, key });
      return creates.length === 1
        ? jsonReply(
            { code: "operation_conflict", message: "Quote already bound" },
            409,
          )
        : jsonReply(
            { order: { ...orderFixture(), id: key, quote, checkout: null } },
            201,
          );
    }
    return jsonReply({});
  });
  wrap(<Checkout batchId={ids.batch} />);
  await userEvent.click(
    await screen.findByRole("button", { name: "Review quote" }),
  );
  await userEvent.click(
    await screen.findByRole("button", {
      name: "Accept terms and create order",
    }),
  );
  expect(
    await screen.findByText(
      /Recover the original order or review a fresh quote/,
    ),
  ).toBeVisible();
  await userEvent.click(screen.getByRole("button", { name: "Refresh quote" }));
  expect(
    screen.getByRole("button", { name: "Accept terms and create order" }),
  ).toBeDisabled();
  expect(creates).toHaveLength(1);
  await userEvent.click(
    screen.getByRole("button", { name: "Request a new quote" }),
  );
  await waitFor(() =>
    expect(
      screen.getByRole("button", { name: "Accept terms and create order" }),
    ).toBeEnabled(),
  );
  expect(quotes).toHaveLength(2);
  expect(quotes[1]).not.toBe(quotes[0]);
  expect(creates).toHaveLength(1);
  await userEvent.click(
    screen.getByRole("button", { name: "Accept terms and create order" }),
  );
  expect(
    await screen.findByRole("link", { name: "Continue to your order" }),
  ).toBeVisible();
  expect(creates.map((value) => value.quote_id)).toEqual(quotes);
  expect(creates[1].key).not.toBe(creates[0].key);
});
it("recovers a durable attempt on a fresh page without a replacement quote or order", async () => {
  let posts = 0;
  const { wrap } = setup((url, init) => {
    if (init.method === "POST") posts++;
    if (url.pathname.includes("/purchase-attempts/"))
      return jsonReply({
        attempt: {
          operation_id: ids.order,
          status: "pending",
          order_id: null,
          error_code: null,
        },
        allowed_actions: { create_new: false },
        review_reasons: [],
      });
    return jsonReply({});
  });
  wrap(<Checkout batchId={ids.batch} />);
  expect(
    await screen.findByRole("link", { name: "Recover this order" }),
  ).toHaveAttribute("href", `/orders/${ids.order}`);
  expect(
    screen.queryByRole("button", { name: "Review quote" }),
  ).not.toBeInTheDocument();
  expect(posts).toBe(0);
});
it.each([true, false])(
  "uses explicit server create_new=%s after a terminal rejection",
  async (allowed) => {
    const { wrap } = setup(() =>
      jsonReply({
        attempt: {
          operation_id: ids.order,
          status: "rejected",
          order_id: null,
          error_code: "quote_expired",
        },
        allowed_actions: { create_new: allowed },
        review_reasons: [],
      }),
    );
    wrap(<Checkout batchId={ids.batch} />);
    await screen.findByText("This order request was rejected.");
    if (allowed)
      expect(
        await screen.findByRole("button", { name: "Review quote" }),
      ).toBeEnabled();
    else
      expect(
        screen.queryByRole("button", { name: "Review quote" }),
      ).not.toBeInTheDocument();
  },
);
it("does not infer replacement permission from a null current attempt", async () => {
  const { wrap } = setup(() =>
    jsonReply({
      attempt: null,
      allowed_actions: { create_new: false },
      review_reasons: [],
    }),
  );
  wrap(<Checkout batchId={ids.batch} />);
  expect(
    await screen.findByText("A new order is not available for this batch."),
  ).toBeVisible();
  expect(
    screen.queryByRole("button", { name: "Review quote" }),
  ).not.toBeInTheDocument();
});
it.each([401, 403, 404, 503])(
  "blocks fresh creation after inconclusive current-attempt HTTP%s",
  async (status) => {
    const { wrap } = setup(() =>
      jsonReply({ code: "unavailable", message: "Unknown attempt" }, status),
    );
    wrap(<Checkout batchId={ids.batch} />);
    if (status === 401)
      await screen.findByRole("link", { name: /Account access/ });
    else await screen.findByRole("button", { name: "Check existing attempt" });
    expect(
      screen.queryByRole("button", { name: "Review quote" }),
    ).not.toBeInTheDocument();
  },
);
it.each(["authorized", "captured"])(
  "keeps %s payment separate from admission",
  async (payment) => {
    const order = {
      ...orderFixture(),
      payment_status: payment,
      status: "paid",
      enrollment_state: payment === "captured" ? "pending_admission" : null,
      checkout: null,
      allowed_actions: { open_checkout: false, verify: false, reconcile: true },
    };
    const { wrap } = setup((url) =>
      url.pathname.startsWith("/v1/orders/")
        ? jsonReply({ order })
        : jsonReply({
            operation_id: ids.order,
            status: "confirmed",
            order_id: ids.order,
            error_code: null,
          }),
    );
    wrap(<OrderDetails id={ids.order} />);
    expect(
      await screen.findByText(
        payment === "captured"
          ? "Money received. Admission is under review."
          : "Payment is authorized, awaiting capture.",
      ),
    ).toBeVisible();
    expect(
      screen.queryByRole("link", { name: "Go to learning" }),
    ).not.toBeInTheDocument();
  },
);
it("keeps owned history available when new checkout is disabled", async () => {
  const { wrap } = setup(
    () => jsonReply({ orders: [orderFixture()], next_cursor: null }),
    { ...caps, checkout: false },
  );
  wrap(<OrderHistory />);
  expect(
    await screen.findByRole("link", { name: "View order" }),
  ).toHaveAttribute("href", `/orders/${ids.order}`);
});
