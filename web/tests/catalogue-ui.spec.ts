import { expect, test, type Page } from "@playwright/test";
import { catalogueFixture } from "./catalogue-fixture";
import { sessionFixture } from "./session-fixture";
import type { Role } from "../src/lib/identity-contract";

const origin = "http://127.0.0.1:8080";
type Result = { data?: unknown; error?: unknown; status?: number };
async function controlledCatalogue(
  page: Page,
  role: Role,
  handle?: (
    path: string,
    method: string,
    body: Record<string, unknown> | undefined,
    headers: Record<string, string>,
  ) => Result | undefined,
) {
  const paths: string[] = [];
  await page.route(`${origin}/**`, async (route) => {
    const request = route.request();
    const path = new URL(request.url()).pathname;
    const headers = {
      "Access-Control-Allow-Origin": "http://127.0.0.1:3104",
      "Access-Control-Allow-Credentials": "true",
      "Access-Control-Allow-Headers":
        "Content-Type,X-CSRF-Token,Idempotency-Key",
      "Access-Control-Allow-Methods": "GET,POST,PATCH,DELETE,OPTIONS",
    };
    if (request.method() === "OPTIONS") {
      await route.fulfill({ status: 204, headers });
      return;
    }
    paths.push(path);
    const me = sessionFixture(role);
    let result = handle?.(
      path,
      request.method(),
      request.postData() ? request.postDataJSON() : undefined,
      request.headers(),
    );
    result ??=
      path === "/v1/me"
        ? { data: me }
        : path === "/v1/capabilities"
          ? {
              data: {
                authentication: true,
                staff: true,
                staff_catalogue: true,
                instructor_catalogue: true,
                callbacks: true,
                checkout: false,
              },
            }
          : path === "/auth/activity"
            ? { data: { idle_expires_at: me.session.idle_expires_at } }
            : path === "/v1/staff/instructors"
              ? {
                  data: {
                    instructors: [
                      {
                        id: "instructor-local",
                        display_name: "Controlled instructor",
                      },
                    ],
                    next_cursor: null,
                  },
                }
              : path === "/v1/staff/courses/course-local"
                ? { data: { course: catalogueFixture() } }
                : path === "/v1/staff/batches/batch-local"
                  ? { data: { batch: catalogueFixture().batches[0] } }
                  : ["/v1/staff/courses", "/v1/instructor/courses"].includes(
                        path,
                      )
                    ? {
                        data: {
                          courses: [catalogueFixture()],
                          next_cursor: null,
                        },
                      }
                    : {
                        status: 503,
                        error: {
                          code: "unavailable",
                          message: "Outside controlled catalogue contract",
                        },
                      };
    await route.fulfill({
      status: result.status ?? 200,
      headers,
      contentType: "application/json",
      json: {
        request_id: "controlled-catalogue-contract",
        ...(result.error ? { error: result.error } : { data: result.data }),
      },
    });
  });
  return paths;
}

test("real API keeps catalogue private while managed identity is unavailable", async ({
  page,
}) => {
  await page.goto("/staff/courses");
  await expect(
    page.getByRole("heading", { name: "Your account comes first." }),
  ).toBeVisible();
  await expect(page.getByRole("form", { name: "Create course" })).toHaveCount(
    0,
  );
  await expect(page.getByRole("table")).toHaveCount(0);
});

test("controlled contract: creating a draft preserves the approved image boundary and opens the confirmed record", async ({
  page,
}) => {
  let submitted: Record<string, unknown> | undefined;
  await controlledCatalogue(
    page,
    "super_admin",
    (path, method, body, headers) => {
      if (path === "/v1/staff/courses" && method === "POST") {
        submitted = body;
        expect(headers["x-csrf-token"]).toBe("test-csrf");
        expect(headers["idempotency-key"]).toMatch(/^[a-f0-9-]{36}$/);
        return {
          status: 201,
          data: {
            operation_id: "create-course",
            status: "confirmed",
            resource_type: "course",
            resource_id: "course-local",
            revision: 1,
          },
        };
      }
    },
  );
  await page.goto("/staff/courses");
  const form = page.getByRole("form", { name: "Create course" });
  await form.getByLabel("Course title").fill("Controlled course creation");
  await form.getByLabel("Course slug").fill("controlled-course-creation");
  await form
    .getByLabel("Reason", { exact: true })
    .fill("Create operator draft");
  await form.getByRole("button", { name: "Create course" }).click();
  await expect(page.getByText("Change confirmed.")).toBeVisible();
  expect(submitted).toEqual({
    title: "Controlled course creation",
    slug: "controlled-course-creation",
    summary: "",
    description: "",
    image_url: "",
    content_approval_ref: "",
    reason: "Create operator draft",
  });
  await page.getByRole("link", { name: "Open confirmed course" }).click();
  await expect(page).toHaveURL(/\/staff\/courses\/course-local$/);
  await expect(page.getByText("Operator approval is required.")).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Publish course", exact: true }),
  ).toBeDisabled();
});

test.describe("controlled contract: timezone-independent batch administration", () => {
  test.use({ timezoneId: "America/Los_Angeles" });
  test("keeps exact prices pending, then selects confirmed versions and sends India schedule as UTC", async ({
    page,
  }) => {
    const course = catalogueFixture();
    const batch = course.batches[0];
    const posts: Record<string, unknown>[] = [];
    let edited: Record<string, unknown> | undefined;
    let checks = 0;
    course.policies = [
      {
        id: "policy-local",
        course_id: course.id,
        terms: "Controlled approved terms",
        approval_ref: "Controlled memo",
        created_at: "2026-11-16T12:00:00Z",
      },
    ];
    await controlledCatalogue(page, "super_admin", (path, method, body) => {
      if (path === "/v1/staff/courses/course-local")
        return { data: { course } };
      if (path.endsWith("/prices") && method === "POST") {
        posts.push(body!);
        return {
          status: 202,
          data: { operation_id: "pending-price", status: "pending" },
        };
      }
      if (path === "/v1/operations/pending-price") {
        checks++;
        batch.revision = 5;
        batch.prices = [
          {
            id: "price-local",
            batch_id: batch.id,
            total_paise: 8999999999999999,
            currency: "INR",
            tax_inclusive: true,
            tax_approval_ref: "Controlled tax memo",
            created_at: "2026-11-16T12:00:00Z",
          },
        ];
        return {
          data: {
            operation_id: "pending-price",
            status: "confirmed",
            resource_type: "price",
            resource_id: "price-local",
            revision: 5,
          },
        };
      }
      if (path === "/v1/staff/batches/batch-local") {
        if (method === "PATCH") {
          edited = body;
          batch.revision = 6;
          return {
            data: {
              operation_id: "batch-edit",
              status: "confirmed",
              resource_type: "batch",
              resource_id: batch.id,
              revision: 6,
            },
          };
        }
        return { data: { batch } };
      }
    });
    await page.goto("/staff/batches/batch-local");
    expect(
      await page.evaluate(
        () => Intl.DateTimeFormat().resolvedOptions().timeZone,
      ),
    ).toBe("America/Los_Angeles");
    const price = page.getByRole("form", { name: "Add price version" });
    await price.getByLabel("Inclusive price (INR)").fill("89999999999999.99");
    await price
      .getByLabel("Tax approval reference")
      .fill("Controlled tax memo");
    await price
      .getByLabel("Reason", { exact: true })
      .fill("Create controlled price version");
    await price.getByRole("button", { name: "Add price version" }).click();
    await expect(page.getByText(/Pending confirmation/)).toBeVisible();
    expect(posts).toHaveLength(1);
    expect(posts[0].total_paise).toBe(8999999999999999);
    expect(checks).toBe(0);
    await expect(
      price.getByRole("button", { name: "Add price version" }),
    ).toBeDisabled();
    await page.getByRole("button", { name: "Check confirmation" }).click();
    await expect(page.getByText("Revision 5")).toBeVisible();
    const form = page.getByRole("form", { name: "Update batch" });
    await expect(form.getByLabel("First class (IST)")).toHaveValue(
      "2027-12-01T11:00",
    );
    await form.getByLabel("First class (IST)").fill("2027-12-02T11:00");
    await form.getByLabel("Selected price version").selectOption("price-local");
    await form
      .getByLabel("Selected refund policy")
      .selectOption("policy-local");
    await form
      .getByLabel("Reason", { exact: true })
      .fill("Select approved versions");
    await form.getByRole("button", { name: "Update batch" }).click();
    await expect(page.getByText("Revision 6")).toBeVisible();
    expect(edited).toMatchObject({
      expected_revision: 5,
      starts_at: "2027-12-02T05:30:00.000Z",
      price_version_id: "price-local",
      policy_version_id: "policy-local",
    });
    expect(posts).toHaveLength(1);
    expect(checks).toBe(1);
  });
});

test("controlled contract: super admin assigns and revokes only course or batch scopes", async ({
  page,
}) => {
  const course = catalogueFixture();
  const submitted: Record<string, unknown>[] = [];
  await controlledCatalogue(page, "super_admin", (path, method, body) => {
    if (path === "/v1/staff/courses/course-local") return { data: { course } };
    if (path.endsWith("/assignments") && method === "POST") {
      submitted.push(body!);
      course.revision = 4;
      course.assignments = [
        {
          id: "assignment-local",
          account_id: "instructor-local",
          display_name: "Controlled instructor",
          scope: { kind: "batch", id: "batch-local" },
          starts_at: String(body!.starts_at),
          expires_at: null,
          revoked_at: null,
        },
      ];
      return {
        status: 201,
        data: {
          operation_id: "assign",
          status: "confirmed",
          resource_type: "assignment",
          resource_id: "assignment-local",
          revision: 4,
        },
      };
    }
    if (path.endsWith("/revoke")) {
      submitted.push(body!);
      course.revision = 5;
      course.assignments[0].revoked_at = "2026-11-16T12:00:00Z";
      return {
        data: {
          operation_id: "revoke",
          status: "confirmed",
          resource_type: "assignment",
          resource_id: "assignment-local",
          revision: 5,
        },
      };
    }
  });
  await page.goto("/staff/courses/course-local");
  const form = page.getByRole("form", {
    name: "Assign instructor",
    exact: true,
  });
  await form
    .getByLabel("Instructor", { exact: true })
    .selectOption("instructor-local");
  await form.getByLabel("Assignment scope").selectOption("batch-local");
  await form.getByLabel("Assignment starts (IST)").fill("2027-11-01T09:00");
  await form.getByLabel("Reason", { exact: true }).fill("Assign this batch");
  await form
    .getByRole("button", { name: "Assign instructor", exact: true })
    .click();
  const revoke = page.getByRole("form", {
    name: "Revoke assignment for Controlled instructor",
  });
  await expect(revoke).toBeVisible();
  expect(submitted[0]).toMatchObject({
    account_id: "instructor-local",
    scope: { kind: "batch", id: "batch-local" },
    expected_revision: 3,
    starts_at: "2027-11-01T03:30:00.000Z",
    expires_at: null,
  });
  await revoke
    .getByLabel("Reason", { exact: true })
    .fill("End this assignment");
  await revoke
    .getByRole("button", {
      name: "Revoke assignment for Controlled instructor",
    })
    .click();
  await expect(page.getByText("Revision 5")).toBeVisible();
  await expect(revoke).toHaveCount(0);
  expect(submitted[1]).toEqual({
    expected_revision: 4,
    reason: "End this assignment",
  });
});

test("controlled contract: a lost price response stays held through ordinary reload and a missing receipt", async ({
  page,
}) => {
  const course = catalogueFixture();
  const batch = course.batches[0];
  let postedKey = "";
  let posts = 0;
  let checks = 0;
  await controlledCatalogue(
    page,
    "super_admin",
    (path, method, body, headers) => {
      if (path === "/v1/staff/courses/course-local")
        return { data: { course } };
      if (path === "/v1/staff/batches/batch-local") return { data: { batch } };
      if (path.endsWith("/prices") && method === "POST") {
        posts++;
        postedKey = headers["idempotency-key"];
        batch.revision = 5;
        batch.prices = [
          {
            id: "committed-price",
            batch_id: batch.id,
            total_paise: Number(body!.total_paise),
            currency: "INR",
            tax_inclusive: true,
            tax_approval_ref: "Controlled review",
            created_at: "2026-11-16T12:00:00Z",
          },
        ];
        return {
          status: 503,
          error: {
            code: "recovery_unavailable",
            message: "Controlled lost response after commit",
          },
        };
      }
      if (path.startsWith("/v1/operations/")) {
        checks++;
        expect(path).toBe(`/v1/operations/${postedKey}`);
        return checks === 1
          ? {
              status: 404,
              error: { code: "not_found", message: "Not yet visible" },
            }
          : {
              data: {
                operation_id: postedKey,
                status: "confirmed",
                resource_type: "price",
                resource_id: "committed-price",
                revision: 5,
              },
            };
      }
    },
  );
  await page.goto("/staff/batches/batch-local");
  const form = page.getByRole("form", { name: "Add price version" });
  await form.getByLabel("Inclusive price (INR)").fill("1999.99");
  await form
    .getByLabel("Reason", { exact: true })
    .fill("Controlled price change");
  await form.getByRole("button", { name: "Add price version" }).click();
  await expect(page.getByText(/Outcome unconfirmed/)).toBeVisible();
  await expect(page.getByText(`Request reference: ${postedKey}`)).toBeVisible();
  await page.getByRole("button", { name: "Reload current record" }).click();
  await expect(page.getByText("Revision 5")).toBeVisible();
  await expect(
    form.getByRole("button", { name: "Add price version" }),
  ).toBeDisabled();
  expect(posts).toBe(1);
  expect(checks).toBe(0);
  await page.getByRole("button", { name: "Check confirmation" }).click();
  await expect(page.getByText(/Outcome unconfirmed/)).toBeVisible();
  await expect(
    form.getByRole("button", { name: "Add price version" }),
  ).toBeDisabled();
  expect(posts).toBe(1);
  await page.getByRole("button", { name: "Check confirmation" }).click();
  await expect(page.getByText("Change confirmed.")).toBeVisible();
  await expect(
    form.getByRole("button", { name: "Add price version" }),
  ).toBeEnabled();
  expect(posts).toBe(1);
  expect(checks).toBe(2);
});

test("controlled contract: admin has read-only drafts, mobile instructor uses only the assigned endpoint", async ({
  browser,
}) => {
  for (const role of ["admin", "instructor"] as const) {
    const context = await browser.newContext({
      baseURL: "http://127.0.0.1:3104",
      viewport: { width: 390, height: 844 },
    });
    const page = await context.newPage();
    const paths = await controlledCatalogue(page, role);
    await page.goto(role === "admin" ? "/staff/courses" : "/teach/batches");
    await expect(
      page.getByRole("table").first().getByText("Controlled local course"),
    ).toBeVisible();
    await expect(
      page.getByRole("button", {
        name: /Create course|Assign instructor|Publish course/,
      }),
    ).toHaveCount(0);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= window.innerWidth,
      ),
    ).toBe(true);
    if (role === "instructor")
      expect(paths.some((path) => path.startsWith("/v1/staff/"))).toBe(false);
    await page.screenshot({
      path: `/tmp/lawyerbano-controlled-catalogue-${role}.png`,
      fullPage: true,
      animations: "disabled",
    });
    await context.close();
  }
});
