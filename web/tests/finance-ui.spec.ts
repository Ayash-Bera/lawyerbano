import { expect, test, type Page } from "@playwright/test";
import { sessionFixture } from "./session-fixture";
import {
  financeIds as ids,
  financeCapabilities,
  refundFixture,
  refundViewFixture,
  documentFixture,
  disputeFixture,
} from "./finance-fixture";
import type { Role } from "../src/lib/identity-contract";
type Reply = {
  data?: unknown;
  status?: number;
  error?: unknown;
  abort?: boolean;
  body?: string;
  mime?: string;
};
async function contract(
  page: Page,
  role: Role,
  handle: (
    url: URL,
    method: string,
    body: unknown,
    headers: Record<string, string>,
  ) => Reply | Promise<Reply>,
) {
  const me = sessionFixture(role);
  await page.route("http://127.0.0.1:8080/**", async (route) => {
    const request = route.request();
    const url = new URL(request.url());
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
    const reply =
      url.pathname === "/v1/me"
        ? { data: me }
        : url.pathname === "/v1/capabilities"
          ? { data: financeCapabilities }
          : url.pathname === "/auth/activity"
            ? { data: { idle_expires_at: me.session.idle_expires_at } }
            : await handle(
                url,
                request.method(),
                request.postData() ? request.postDataJSON() : undefined,
                request.headers(),
              );
    if (reply.abort) {
      await route.abort();
      return;
    }
    if (reply.body) {
      await route.fulfill({
        status: reply.status ?? 200,
        headers,
        contentType: reply.mime,
        body: reply.body,
      });
      return;
    }
    await route.fulfill({
      status: reply.status ?? 200,
      headers,
      contentType: "application/json",
      json: {
        request_id: "controlled-finance-contract",
        ...(reply.error ? { error: reply.error } : { data: reply.data }),
      },
    });
  });
}
test("real API keeps finance routes behind unavailable account gates", async ({
  page,
}) => {
  let financialPosts = 0;
  page.on("request", (request) => {
    if (
      request.method() === "POST" &&
      /refund|finance|document/.test(request.url())
    )
      financialPosts++;
  });
  for (const path of [
    `/orders/${ids.order}/refunds`,
    `/orders/${ids.order}/documents`,
    "/staff/finance",
    "/staff/exports",
  ]) {
    await page.goto(path);
    await expect(
      page.getByRole("heading", { name: "Your account comes first." }),
    ).toBeVisible();
  }
  expect(financialPosts).toBe(0);
  await page.screenshot({
    path: "/tmp/lawyerbano-t06-real-unavailable.png",
    fullPage: true,
  });
});
test("controlled contract: lost refund request survives reload through exact current association", async ({
  page,
}) => {
  let postedKey = "",
    posts = 0;
  await contract(page, "student", (url, method, _body, headers) => {
    if (url.pathname === `/v1/orders/${ids.order}/refunds`) {
      if (method === "POST") {
        posts++;
        postedKey = headers["idempotency-key"];
        return { abort: true };
      }
      return {
        data: {
          ...refundViewFixture(),
          current_request_id: postedKey ? ids.refund : null,
          allowed_actions: { request: !postedKey },
        },
      };
    }
    if (url.pathname === `/v1/refunds/${ids.refund}`)
      return {
        data: {
          refund: {
            ...refundFixture(),
            last_operation_id: postedKey,
            operation_status: "pending",
          },
        },
      };
    if (url.pathname === `/v1/finance/operations/${postedKey}`)
      return {
        status: 404,
        error: { code: "not_found", message: "Still unresolved" },
      };
    return { status: 503, error: { code: "unavailable", message: "Boundary" } };
  });
  await page.goto(`/orders/${ids.order}/refunds`);
  await page
    .getByLabel("Refund request reason")
    .fill("Controlled browser refund review");
  await page.getByRole("button", { name: "Send refund request" }).click();
  await expect(
    page.getByText("Request outcome is unconfirmed.", { exact: false }),
  ).toBeVisible();
  expect(posts).toBe(1);
  await page.reload();
  await expect(page.getByText(`Request reference: ${postedKey}`)).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Send refund request" }),
  ).toHaveCount(0);
  await page.getByRole("button", { name: "Check original request" }).click();
  await expect(page.getByText(`Request reference: ${postedKey}`)).toBeVisible();
  expect(posts).toBe(1);
});
test("controlled contract: explicit partial treatment leaves approval and processing separate on mobile", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  let key = "",
    approved = false;
  const bodies: unknown[] = [];
  await contract(page, "super_admin", (url, method, body, headers) => {
    if (url.pathname === `/v1/refunds/${ids.refund}`)
      return {
        data: {
          refund: {
            ...refundFixture(),
            ...(approved
              ? {
                  approval_status: "approved",
                  amount_paise: 5000,
                  access_treatment: "retain",
                }
              : {}),
            last_operation_id: key || null,
            operation_status: key && !approved ? "pending" : "confirmed",
            allowed_actions: {
              approve: !key,
              reject: !key,
              cancel: false,
              execute: false,
              reconcile: false,
            },
          },
        },
      };
    if (url.pathname === `/v1/orders/${ids.order}/refunds`)
      return {
        data: {
          ...refundViewFixture(),
          balance: {
            ...refundViewFixture().balance,
            reserved_paise: approved ? 5000 : 0,
            available_paise: approved ? 5000 : 10000,
          },
        },
      };
    if (url.pathname.endsWith("/decision") && method === "POST") {
      bodies.push(body);
      key = headers["idempotency-key"];
      return {
        status: 202,
        data: {
          operation_id: key,
          status: "pending",
          resource_kind: "refund",
          resource_id: ids.refund,
          error_code: null,
        },
      };
    }
    if (url.pathname === `/v1/finance/operations/${key}`) {
      approved = true;
      return {
        data: {
          operation_id: key,
          status: "confirmed",
          resource_kind: "refund",
          resource_id: ids.refund,
          error_code: null,
        },
      };
    }
    return { status: 503, error: { code: "unavailable", message: "Boundary" } };
  });
  await page.goto(`/staff/refunds/${ids.refund}`);
  await page.getByLabel("Approval amount (INR)").fill("50.00");
  await page.getByLabel("Decision reason").fill("Controlled partial approval");
  await expect(page.getByLabel("Access treatment")).toHaveValue("");
  await page.getByLabel("Access treatment").selectOption("retain");
  await page.getByRole("button", { name: "Approve refund" }).click();
  await expect(
    page.getByRole("button", { name: "Check original request" }),
  ).toBeVisible();
  expect(bodies).toEqual([
    {
      expected_revision: 1,
      decision: "approve",
      reason: "Controlled partial approval",
      amount_paise: 5000,
      access_treatment: "retain",
    },
  ]);
  await page.getByRole("button", { name: "Check original request" }).click();
  await expect(page.getByText("approved", { exact: true })).toBeVisible();
  await expect(page.getByText("not submitted", { exact: true })).toBeVisible();
  await expect(page.getByText("unchanged", { exact: true })).toBeVisible();
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= window.innerWidth,
    ),
  ).toBe(true);
  await page
    .getByRole("heading", { name: "Review refund", exact: true })
    .click();
  await page.screenshot({
    path: "/tmp/lawyerbano-t06-controlled-refund-mobile.png",
    fullPage: true,
  });
});
test("controlled contract: instructor export recovery never loads staff finance lists", async ({
  page,
}) => {
  const paths: string[] = [];
  let posts = 0;
  await contract(page, "instructor", (url, method) => {
    paths.push(url.pathname);
    if (method === "POST") posts++;
    if (url.pathname.endsWith("export-scopes"))
      return {
        data: {
          scopes: [{ kind: "batch", id: ids.order }],
          datasets: ["payments", "refunds"],
          max_rows: 10000,
          max_days: 31,
        },
      };
    if (url.pathname.endsWith("export-attempt"))
      return {
        data: {
          attempt: {
            operation_id: ids.operation,
            status: "pending",
            resource_kind: "export",
            resource_id: null,
            error_code: null,
          },
          allowed_actions: { create_new: false },
        },
      };
    if (url.pathname.endsWith("/exports"))
      return { data: { exports: [], next_cursor: null } };
    return {
      status: 503,
      error: { code: "recovery_unavailable", message: "Held" },
    };
  });
  await page.goto("/staff/exports");
  await page.getByLabel("Permitted scope").selectOption("0");
  await page.getByLabel("From date (included)").fill("2027-01-01");
  await page.getByLabel("To date (excluded)").fill("2027-01-10");
  await page.getByRole("button", { name: "Check export availability" }).click();
  await expect(
    page.getByText(`Request reference: ${ids.operation}`),
  ).toBeVisible();
  await expect(page.getByRole("button", { name: "Create export" })).toHaveCount(
    0,
  );
  expect(posts).toBe(0);
  expect(paths.some((path) => path.startsWith("/v1/staff/"))).toBe(false);
});
test("controlled contract: admin reporting retains exact aggregates without invented currency", async ({
  page,
}) => {
  await contract(page, "admin", (url) =>
    url.pathname.endsWith("reconciliation")
      ? {
          data: {
            id: null,
            revision: 0,
            date: url.searchParams.get("date"),
            timezone: "Asia/Kolkata",
            status: "held",
            observed_at: null,
            exceptions: [
              {
                code: "provider_window_unverified",
                order_id: null,
                provider_id: null,
              },
            ],
            allowed_actions: { reconcile: true },
            last_operation_id: null,
            operation_status: "confirmed",
          },
        }
      : {
          data: {
            settlements: [
              {
                id: ids.order,
                provider_settlement_id: "controlled_settlement",
                status: "created",
                currency: null,
                gross_paise: "9007199254740993",
                fees_paise: null,
                fee_tax_paise: null,
                net_paise: "-9223372036854775808",
                bank_reference: null,
                settled_at: null,
                observed_at: "2027-01-01T00:00:00Z",
                reconciliation_status: "pending",
              },
            ],
            next_cursor: null,
          },
        },
  );
  await page.goto("/staff/finance");
  await expect(
    page.getByText(
      "9,00,71,99,25,47,40,993 minor units (currency unavailable)",
    ),
  ).toBeVisible();
  await expect(page.getByText("Bank arrival not confirmed")).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Reconcile reporting date" }),
  ).toHaveCount(0);
  await page.screenshot({
    path: "/tmp/lawyerbano-t06-controlled-report.png",
    fullPage: true,
  });
});
test("controlled contract: exact original document lookup and actor-bound PDF download", async ({
  page,
}) => {
  let downloadPosts = 0;
  const original = ids.policy;
  await contract(page, "admin", (url, method, _body, headers) => {
    if (url.pathname === "/v1/staff/documents")
      return {
        data: {
          documents: [
            {
              ...documentFixture(),
              kind: "credit_note",
              original_document_id: original,
            },
          ],
          next_cursor: null,
        },
      };
    if (url.pathname === `/v1/documents/${original}`)
      return {
        data: {
          document: {
            ...documentFixture(),
            id: original,
            number: "CONTROLLED-INV-1",
            status: "ready",
            allowed_actions: { download: true, render: false },
          },
        },
      };
    if (url.pathname.endsWith("/download") && method === "POST") {
      downloadPosts++;
      expect(headers["x-csrf-token"]).toBeTruthy();
      expect(headers["idempotency-key"]).toBeTruthy();
      return {
        data: {
          download_id: ids.operation,
          expires_at: new Date(Date.now() + 120000).toISOString(),
          content_path: `/v1/downloads/${ids.operation}`,
        },
      };
    }
    if (url.pathname.startsWith("/v1/downloads/"))
      return {
        body: "%PDF-1.7\nControlled transport fixture only",
        mime: "application/pdf",
      };
    return { status: 503, error: { code: "unavailable", message: "Boundary" } };
  });
  await page.goto("/staff/documents");
  await page
    .getByRole("link", { name: `Original invoice: ${original}` })
    .click();
  await expect(page.getByText("CONTROLLED-INV-1")).toBeVisible();
  const download = page.waitForEvent("download");
  await page.getByRole("button", { name: "Download PDF" }).click();
  expect((await download).suggestedFilename()).toBe(`invoice-${original}.pdf`);
  expect(downloadPosts).toBe(1);
});
for (const [currency, amount] of [
  ["INR", "₹92,23,37,20,36,85,47,758.07"],
  ["USD", "92,23,37,20,36,85,47,75,807 minor units (USD)"],
] as const) {
  test(`controlled contract: locally reviewed ${currency} dispute preserves supplied currency and provider status`, async ({
    page,
  }) => {
    await contract(page, "admin", () => ({
      data: {
        dispute: {
          ...disputeFixture(),
          review_status: "reviewed",
          provider_status: "under_review",
          amount_paise: "9223372036854775807",
          currency,
        },
      },
    }));
    await page.goto(`/staff/disputes/${ids.dispute}`);
    await expect(page.getByText("under review", { exact: true })).toBeVisible();
    await expect(page.getByText("reviewed", { exact: true })).toBeVisible();
    await expect(page.getByText(amount)).toBeVisible();
    await expect(
      page.getByRole("button", { name: "Mark reviewed" }),
    ).toHaveCount(0);
    if (currency === "USD")
      await page.screenshot({
        path: "/tmp/lawyerbano-t06-controlled-dispute-currency.png",
        fullPage: true,
      });
  });
}
test("controlled contract: restored export hold survives failed tuple rechecks until original receipt resolution", async ({
  page,
}) => {
  let lookups = 0,
    settled = false;
  const posts: string[] = [];
  const operation = {
    operation_id: ids.operation,
    status: "pending",
    resource_kind: "export",
    resource_id: null,
    error_code: null,
  };
  await contract(page, "instructor", (url, method, _body, headers) => {
    if (url.pathname.endsWith("export-scopes"))
      return {
        data: {
          scopes: [{ kind: "batch", id: ids.order }],
          datasets: ["payments", "refunds"],
          max_rows: 10000,
          max_days: 31,
        },
      };
    if (url.pathname.endsWith("export-attempt")) {
      lookups++;
      if (settled)
        return {
          data: {
            attempt: {
              ...operation,
              status: "rejected",
              error_code: "generation_aborted",
            },
            allowed_actions: { create_new: true },
          },
        };
      if (lookups > 1)
        return {
          status: lookups === 2 ? 404 : 503,
          error: {
            code: "recovery_unavailable",
            message: "Inconclusive lookup",
          },
        };
      return {
        data: { attempt: operation, allowed_actions: { create_new: false } },
      };
    }
    if (url.pathname === `/v1/finance/operations/${ids.operation}`) {
      settled = true;
      return {
        data: {
          ...operation,
          status: "rejected",
          error_code: "generation_aborted",
        },
      };
    }
    if (url.pathname.endsWith("/exports")) {
      if (method === "POST") {
        posts.push(headers["idempotency-key"]);
        return {
          status: 202,
          data: { ...operation, operation_id: posts.at(-1) },
        };
      }
      return { data: { exports: [], next_cursor: null } };
    }
    return { status: 503, error: { code: "unavailable", message: "Boundary" } };
  });
  await page.goto("/staff/exports");
  await page.getByLabel("Permitted scope").selectOption("0");
  await page.getByLabel("From date (included)").fill("2027-01-01");
  await page.getByLabel("To date (excluded)").fill("2027-01-10");
  const availability = page.getByRole("button", {
    name: "Check export availability",
  });
  await availability.click();
  await expect(
    page.getByText(`Request reference: ${ids.operation}`),
  ).toBeVisible();
  for (const expected of [2, 3]) {
    await availability.click();
    await expect(availability).toBeEnabled();
    expect(lookups).toBe(expected);
    await expect(
      page.getByText(`Request reference: ${ids.operation}`),
    ).toBeVisible();
    await expect(page.getByLabel("From date (included)")).toBeDisabled();
    await expect(
      page.getByRole("button", { name: "Check original request" }),
    ).toBeEnabled();
    expect(posts).toHaveLength(0);
  }
  await page
    .getByRole("heading", { name: "Protected financial exports", exact: true })
    .click();
  await page.screenshot({
    path: "/tmp/lawyerbano-t06-controlled-export-recovery.png",
    fullPage: true,
  });
  await page.getByRole("button", { name: "Check original request" }).click();
  await expect(
    page.getByRole("button", { name: "Create export" }),
  ).toBeEnabled();
  expect(posts).toHaveLength(0);
  expect(lookups).toBe(4);
  await page.getByRole("button", { name: "Create export" }).click();
  await expect.poll(() => posts.length).toBe(1);
  expect(posts[0]).not.toBe(ids.operation);
  await expect(page.getByText(`Request reference: ${posts[0]}`)).toBeVisible();
});
test("controlled contract: server-expired grant renews only explicitly with a behind-clock browser", async ({
  page,
}) => {
  await page.clock.setFixedTime(new Date(Date.now() - 3600000));
  await page.setViewportSize({ width: 390, height: 844 });
  const keys: string[] = [];
  let reads = 0;
  await contract(page, "student", (url, method, _body, headers) => {
    if (url.pathname === `/v1/orders/${ids.order}/documents`)
      return {
        data: {
          documents: [
            {
              ...documentFixture(),
              number: "CONTROLLED-INV-EXPIRY",
              status: "ready",
              allowed_actions: { download: true, render: false },
            },
          ],
        },
      };
    if (
      url.pathname === `/v1/documents/${ids.document}/download` &&
      method === "POST"
    ) {
      keys.push(headers["idempotency-key"]);
      const id = keys.length === 1 ? ids.operation : ids.export;
      return {
        data: {
          download_id: id,
          expires_at: new Date(
            Date.now() + (keys.length === 1 ? -1000 : 120000),
          ).toISOString(),
          content_path: `/v1/downloads/${id}`,
        },
      };
    }
    if (url.pathname.startsWith("/v1/downloads/")) {
      reads++;
      return url.pathname.endsWith(ids.operation)
        ? {
            status: 410,
            error: { code: "download_expired", message: "Grant expired" },
          }
        : {
            body: "%PDF-1.7\nControlled transport fixture only",
            mime: "application/pdf",
          };
    }
    return { status: 503, error: { code: "unavailable", message: "Boundary" } };
  });
  await page.goto(`/orders/${ids.order}/documents`);
  await page.getByRole("button", { name: "Download PDF" }).click();
  const renew = page.getByRole("button", { name: "Request a new download" });
  await expect(renew).toBeEnabled();
  expect(keys).toHaveLength(1);
  expect(reads).toBe(1);
  await page.getByRole("button", { name: "Retry granted download" }).click();
  await expect(renew).toBeEnabled();
  expect(keys).toHaveLength(1);
  expect(reads).toBe(2);
  await page
    .getByRole("heading", { name: "Course tax invoice", exact: true })
    .click();
  await page.screenshot({
    path: "/tmp/lawyerbano-t06-controlled-grant-renewal-mobile.png",
    fullPage: true,
  });
  const download = page.waitForEvent("download");
  await renew.click();
  expect((await download).suggestedFilename()).toBe(
    `invoice-${ids.document}.pdf`,
  );
  await expect(
    page.getByText("Download prepared from the authorized stored file."),
  ).toBeVisible();
  expect(keys).toHaveLength(2);
  expect(keys[0]).not.toBe(keys[1]);
  expect(reads).toBe(3);
  await expect(renew).toHaveCount(0);
  const retry = page.waitForEvent("download");
  await page.getByRole("button", { name: "Download PDF" }).click();
  await retry;
  expect(keys).toHaveLength(2);
  expect(reads).toBe(4);
});
