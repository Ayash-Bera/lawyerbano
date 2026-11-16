import { expect, test, type Page } from "@playwright/test";
import { sessionFixture } from "./session-fixture";
import {
  checkoutIds as ids,
  orderFixture,
  quoteFixture,
} from "./checkout-fixture";
import { publicCourseFixture } from "./catalogue-fixture";

const apiOrigin = "http://127.0.0.1:8080";
type Reply = { data?: unknown; error?: unknown; status?: number };
async function contract(
  page: Page,
  handle: (
    path: string,
    body: unknown,
    headers: Record<string, string>,
  ) => Reply | Promise<Reply>,
) {
  await page.route(`${apiOrigin}/**`, async (route) => {
    const request = route.request();
    const headers = {
      "Access-Control-Allow-Origin": "http://127.0.0.1:3104",
      "Access-Control-Allow-Credentials": "true",
      "Access-Control-Allow-Headers":
        "Content-Type,X-CSRF-Token,Idempotency-Key",
      "Access-Control-Allow-Methods": "GET,POST,PATCH,OPTIONS",
    };
    if (request.method() === "OPTIONS") {
      await route.fulfill({ status: 204, headers });
      return;
    }
    const path = new URL(request.url()).pathname;
    const reply =
      path === "/v1/capabilities"
        ? {
            data: {
              authentication: true,
              checkout: true,
              purchases: true,
              callbacks: true,
            },
          }
        : await handle(
            path,
            request.postData() ? request.postDataJSON() : undefined,
            request.headers(),
          );
    await route.fulfill({
      status: reply.status ?? 200,
      headers,
      contentType: "application/json",
      json: {
        request_id: "controlled-checkout-contract",
        ...(reply.error ? { error: reply.error } : { data: reply.data }),
      },
    });
  });
}
test("real API keeps unconfigured checkout behind account and capability gates", async ({
  page,
}) => {
  let scripts = 0;
  page.on("request", (request) => {
    if (request.url().includes("checkout.razorpay.com")) scripts++;
  });
  await page.goto(`/checkout?batch=${ids.batch}`);
  await expect(
    page.getByRole("heading", { name: "Your account comes first." }),
  ).toBeVisible();
  await expect(page.getByRole("button", { name: "Open payment" })).toHaveCount(
    0,
  );
  await page.goto(`/orders/${ids.order}`);
  await expect(
    page.getByRole("heading", { name: "Your account comes first." }),
  ).toBeVisible();
  expect(scripts).toBe(0);
  await page.screenshot({
    path: "/tmp/lawyerbano-t05-real-unavailable.png",
    fullPage: true,
  });
});
test("controlled contract: elapsed companion lookup blocks the hosted script at the quote cutoff", async ({
  page,
}) => {
  const me = sessionFixture();
  me.account.id = ids.student;
  let scripts = 0;
  await page.route("https://checkout.razorpay.com/**", async (route) => {
    scripts++;
    await route.abort();
  });
  await contract(page, async (path) => {
    if (path === "/v1/me") return { data: me };
    if (path === "/auth/activity")
      return { data: { idle_expires_at: me.session.idle_expires_at } };
    if (path === `/v1/orders/${ids.order}`) {
      const order = orderFixture();
      order.quote.expires_at = new Date(
        Date.parse(order.quote.server_now) + 100,
      ).toISOString();
      order.checkout.expires_at = order.quote.expires_at;
      return { data: { order } };
    }
    if (path === `/v1/checkouts/${ids.order}`) {
      await new Promise((resolve) => setTimeout(resolve, 250));
      return {
        data: {
          operation_id: ids.order,
          status: "confirmed",
          order_id: ids.order,
          error_code: null,
        },
      };
    }
    return {
      status: 503,
      error: { code: "unavailable", message: "Outside controlled case" },
    };
  });
  await page.goto(`/orders/${ids.order}`);
  await page.getByRole("button", { name: "Open payment" }).click();
  await expect(
    page.getByText("The payment window for this quote has expired."),
  ).toBeVisible();
  expect(scripts).toBe(0);
  await expect(
    page.getByRole("button", { name: "Refresh order status" }),
  ).toBeEnabled();
});
test("controlled contract: terminal rejection exposes explicit current-attempt recovery without submitting", async ({
  page,
}) => {
  const me = sessionFixture();
  me.account.id = ids.student;
  const course = publicCourseFixture();
  let attempts = 0;
  let posts = 0;
  await contract(page, (path, body) => {
    if (path === "/v1/me") return { data: me };
    if (path === "/auth/activity")
      return { data: { idle_expires_at: me.session.idle_expires_at } };
    if (body) posts++;
    if (path === `/v1/batches/${ids.batch}`)
      return {
        data: {
          course: {
            id: ids.course,
            slug: course.slug,
              title: "Controlled purchase recovery",
          },
          batch: {
            ...course.batches[0],
            id: ids.batch,
            price_version_id: ids.price,
            policy_version_id: ids.policy,
          },
        },
      };
    if (path.includes("/purchase-attempts/")) {
      attempts++;
      return {
        data: {
          attempt: {
            operation_id: ids.order,
            status: attempts === 1 ? "pending" : "rejected",
            order_id: null,
            error_code: attempts === 1 ? null : "quote_expired",
          },
          allowed_actions: { create_new: attempts > 1 },
          review_reasons: [],
        },
      };
    }
    if (path === `/v1/checkouts/${ids.order}`)
      return {
        data: {
          operation_id: ids.order,
          status: "rejected",
          order_id: null,
          error_code: "quote_expired",
        },
      };
    return {
      status: 503,
      error: {
        code: "unavailable",
        message: "No mutations in this controlled case",
      },
    };
  });
  await page.goto(`/checkout?batch=${ids.batch}`);
  await page.getByRole("button", { name: "Check creation" }).click();
  await expect(
    page.getByText("This order request was rejected."),
  ).toBeVisible();
  expect(attempts).toBe(1);
  await expect(page.getByRole("button", { name: "Review quote" })).toHaveCount(
    0,
  );
  await page.getByRole("button", { name: "Check existing attempt" }).click();
  await expect(
    page.getByRole("button", { name: "Review quote" }),
  ).toBeEnabled();
  await expect(page.getByText(ids.order)).toBeVisible();
  expect(attempts).toBe(2);
  expect(posts).toBe(0);
  await page.screenshot({
    path: "/tmp/lawyerbano-t05-controlled-rejected-recovery.png",
    fullPage: true,
  });
});
test("controlled mobile contract: profile continuation and lost creation survive full reload", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  let me = sessionFixture();
  me.account.id = ids.student;
  me.account.profile_complete = false;
  me.account.phone = "";
  const offer = publicCourseFixture();
  let quote = quoteFixture();
  let originalKey = "";
  let creates = 0;
  await contract(page, (path, body, headers) => {
    if (path === "/v1/me") return { data: me };
    if (path === "/auth/activity")
      return { data: { idle_expires_at: me.session.idle_expires_at } };
    if (path === "/v1/me/profile") {
      me = {
        ...me,
        account: {
          ...me.account,
          phone: "+919876543219",
          profile_complete: true,
          revision: 4,
        },
      };
      return { data: me };
    }
    if (path === `/v1/batches/${ids.batch}`)
      return {
        data: {
          course: { id: ids.course, slug: offer.slug, title: offer.title },
          batch: {
            ...offer.batches[0],
            id: ids.batch,
            price_version_id: ids.price,
            policy_version_id: ids.policy,
          },
        },
      };
    if (path.includes("/purchase-attempts/"))
      return {
        data: {
          attempt: originalKey
            ? {
                operation_id: originalKey,
                status: "pending",
                order_id: originalKey,
                error_code: null,
              }
            : null,
          allowed_actions: { create_new: !originalKey },
          review_reasons: [],
        },
      };
    if (path === "/v1/checkout-quotes") {
      quote = { ...quote, id: headers["idempotency-key"] };
      return { data: { quote }, status: 201 };
    }
    if (path === "/v1/checkouts") {
      creates++;
      originalKey = headers["idempotency-key"];
      expect(body).toEqual({ quote_id: quote.id, accept_terms: true });
      return {
        status: 503,
        error: {
          code: "payment_unavailable",
          message: "Controlled lost response after reservation",
        },
      };
    }
    if (path === `/v1/checkouts/${originalKey}`)
      return {
        data: {
          operation_id: originalKey,
          status: "pending",
          order_id: originalKey,
          error_code: null,
        },
      };
    if (path === `/v1/orders/${originalKey}`)
      return {
        data: {
          order: {
            ...orderFixture(),
            id: originalKey,
            quote,
            checkout: null,
            reconciliation_state: "pending",
            allowed_actions: {
              open_checkout: false,
              verify: false,
              reconcile: false,
            },
          },
        },
      };
    return {
      status: 503,
      error: { code: "unavailable", message: "Outside this controlled case" },
    };
  });
  const destination = `/checkout?batch=${ids.batch}`;
  await page.goto(`/login?return_to=${encodeURIComponent(destination)}`);
  const continuation = page.getByRole("link", {
    name: /Continue to your account/,
  });
  await expect(continuation).toHaveAttribute(
    "href",
    `/account/complete-profile?return_to=${encodeURIComponent(destination)}`,
  );
  await continuation.click();
  await page.getByLabel("Phone number").fill("9876543219");
  await page.getByRole("button", { name: "Save profile" }).click();
  await page.getByRole("link", { name: "Continue to your purchase" }).click();
  await expect(page).toHaveURL(new RegExp(`/checkout\\?batch=${ids.batch}$`));
  await page.getByRole("button", { name: "Review quote" }).click();
  await page
    .getByRole("button", { name: "Accept terms and create order" })
    .click();
  await expect(page.getByText("Order creation is unconfirmed.")).toBeVisible();
  await page.reload();
  await expect(page.getByRole("button", { name: "Review quote" })).toHaveCount(
    0,
  );
  await page.getByRole("link", { name: "Recover this order" }).click();
  await expect(page.getByText("Order preparation is pending.")).toBeVisible();
  await expect(page.getByRole("button", { name: "Open payment" })).toHaveCount(
    0,
  );
  expect(creates).toBe(1);
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= window.innerWidth,
    ),
  ).toBe(true);
  await page.screenshot({
    path: "/tmp/lawyerbano-t05-controlled-mobile-recovery.png",
    fullPage: true,
  });
});
test("controlled contract: script load failure preserves order recovery without provider contact", async ({
  page,
}) => {
  const me = sessionFixture();
  me.account.id = ids.student;
  const order = orderFixture();
  let scripts = 0;
  let mutations = 0;
  await page.route("https://checkout.razorpay.com/**", async (route) => {
    scripts++;
    await route.abort();
  });
  await contract(page, (path) => {
    if (path === "/v1/me") return { data: me };
    if (path === "/auth/activity")
      return { data: { idle_expires_at: me.session.idle_expires_at } };
    if (path === `/v1/orders/${ids.order}`) return { data: { order } };
    if (path === `/v1/checkouts/${ids.order}`)
      return {
        data: {
          operation_id: ids.order,
          status: "confirmed",
          order_id: ids.order,
          error_code: null,
        },
      };
    mutations++;
    return {
      status: 503,
      error: { code: "unavailable", message: "No provider calls" },
    };
  });
  await page.goto(`/orders/${ids.order}`);
  const open = page.getByRole("button", { name: "Open payment" });
  await expect(open).toBeVisible();
  expect(scripts).toBe(0);
  await open.click();
  await expect(
    page.getByText(/Payment window could not be loaded/),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Refresh order status" }),
  ).toBeEnabled();
  expect(scripts).toBe(1);
  expect(mutations).toBe(0);
});
