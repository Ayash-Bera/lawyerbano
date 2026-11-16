import { expect, test, type Page } from "@playwright/test";
import { sessionFixture } from "./session-fixture";
import type { Me } from "../src/lib/identity-contract";

const apiOrigin = "http://127.0.0.1:8080";
const capabilities = {
  authentication: true,
  staff: true,
  callbacks: true,
  checkout: false,
  purchases: false,
  instructor_roster: false,
};
type ContractResult = { status?: number; data?: unknown; error?: unknown };
async function contract(
  page: Pick<Page, "route">,
  getMe: () => Me | null,
  handler?: (
    path: string,
    body: unknown,
    headers: Record<string, string>,
  ) => ContractResult | Promise<ContractResult>,
) {
  await page.route(`${apiOrigin}/**`, async (route) => {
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
    const me = getMe();
    const result = await (path === "/v1/capabilities"
      ? { data: capabilities }
      : path === "/v1/me"
        ? me
          ? { data: me }
          : {
              status: 401,
              error: { code: "authentication_required", message: "Sign in" },
            }
        : path === "/auth/activity"
          ? { data: { idle_expires_at: me?.session.idle_expires_at } }
          : (handler?.(
              path,
              request.postData() ? request.postDataJSON() : undefined,
              request.headers(),
            ) ?? {
              status: 503,
              error: {
                code: "unavailable",
                message: "Not part of this controlled contract test",
              },
            }));
    await route.fulfill({
      status: result.status ?? 200,
      headers,
      contentType: "application/json",
      json: {
        request_id: "controlled-browser-contract",
        ...(result.error ? { error: result.error } : { data: result.data }),
      },
    });
  });
}

test("real API keeps unconfigured managed sign-in unavailable", async ({
  page,
}) => {
  await page.goto("/login");
  await expect(
    page.getByRole("heading", { name: "Account access is not available yet." }),
  ).toBeVisible();
  await expect(
    page.getByRole("link", { name: "Continue to sign in" }),
  ).toHaveCount(0);
  await page.screenshot({
    path: "/tmp/lawyerbano-account-unavailable.png",
    animations: "disabled",
  });
});

test("controlled contract: two tabs recheck under the real Web Lock and rotate once", async ({
  context,
  page,
}) => {
  let me = sessionFixture("admin");
  me.session.refresh_after = new Date(Date.now() - 1000).toISOString();
  let rotations = 0;
  let lists = 0;
  await contract(
    context,
    () => me,
    async (path) => {
      if (path === "/auth/refresh") {
        rotations++;
        await new Promise((resolve) => setTimeout(resolve, 150));
        me = sessionFixture("admin");
        me.session.csrf_token = "controlled-rotated-csrf";
        return { data: me };
      }
      if (path === "/v1/staff/students") {
        lists++;
        return { data: { students: [], next_cursor: null } };
      }
      return {};
    },
  );
  const second = await context.newPage();
  await Promise.all([
    page.goto("/staff/students"),
    second.goto("/staff/students"),
  ]);
  await expect(
    page.getByText("No students found for this view."),
  ).toBeVisible();
  await expect(
    second.getByText("No students found for this view."),
  ).toBeVisible();
  expect(lists).toBe(2);
  expect(rotations).toBe(1);
});

test("account links retain Base UI anchor semantics without component warnings", async ({
  page,
}) => {
  const warnings: string[] = [];
  page.on("console", (message) => {
    if (message.text().includes("Base UI:")) warnings.push(message.text());
  });
  await page.goto("/account");
  await expect(
    page.getByRole("link", { name: "Account access", exact: true }),
  ).toBeVisible();
  await page.getByRole("link", { name: "Account access", exact: true }).click();
  await expect(page).toHaveURL("/login?return_to=%2Faccount");
  await expect(
    page.getByRole("heading", { name: "Account access is not available yet." }),
  ).toBeVisible();
  expect(warnings).toEqual([]);
});

test("controlled contract: incomplete profile submits current CSRF and revision without leaking into server markup", async ({
  page,
  request,
}) => {
  let me = sessionFixture();
  me = {
    ...me,
    account: {
      ...me.account,
      name: "Controlled local learner",
      phone: "",
      profile_complete: false,
    },
  };
  const submissions: { body: unknown; headers: Record<string, string> }[] = [];
  await contract(
    page,
    () => me,
    (path, body, headers) => {
      if (path === "/v1/me/profile") {
        submissions.push({ body, headers });
        me = {
          ...me,
          account: {
            ...me.account,
            phone: "+919876543211",
            profile_complete: true,
            revision: 4,
          },
        };
        return { data: me };
      }
      return {};
    },
  );
  const html = await (await request.get("/account/complete-profile")).text();
  expect(html).not.toContain("Controlled local learner");
  expect(html).not.toContain("test-csrf");
  await page.goto("/account/complete-profile");
  await page.getByLabel("Phone number").fill("98765 43211");
  await page.getByRole("button", { name: "Save profile" }).click();
  await expect(page.getByRole("main").getByRole("status")).toContainText(
    "Profile saved",
  );
  expect(submissions).toHaveLength(1);
  expect(submissions[0].body).toEqual({
    name: "Controlled local learner",
    phone: "9876543211",
    expected_revision: 3,
  });
  expect(submissions[0].headers["x-csrf-token"]).toBe("test-csrf");
  expect(submissions[0].headers["idempotency-key"]).toMatch(/^[a-f0-9-]{36}$/);
  expect(
    await page.evaluate(() => ({
      local: Object.keys(localStorage),
      session: Object.keys(sessionStorage),
    })),
  ).toEqual({ local: [], session: [] });
});

test("controlled contract: mobile admin stays view-only and logout removes private contacts", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  let me: Me | null = sessionFixture("admin");
  const paths: string[] = [];
  await contract(
    page,
    () => me,
    (path) => {
      paths.push(path);
      if (path === "/auth/logout") {
        me = null;
        return { data: { signed_out: true } };
      }
      if (path === "/v1/staff/students")
        return {
          data: {
            students: [
              {
                id: "controlled-student",
                name: "Controlled local student",
                email: "local@example.test",
                phone: "+919876543212",
                role: "student",
                blocked: false,
                profile_complete: true,
                created_at: "2026-11-16T12:00:00Z",
                revision: 1,
              },
            ],
            next_cursor: null,
          },
        };
      return {};
    },
  );
  await page.goto("/staff/students");
  await expect(page.getByText("Controlled local student")).toBeVisible();
  await expect(page.getByRole("button", { name: "Manage access" })).toHaveCount(
    0,
  );
  await expect(
    page.getByRole("link", { name: "Permissions", exact: true }),
  ).toHaveCount(0);
  await page.getByRole("button", { name: "Show contact details" }).click();
  await expect(
    page.getByText("local@example.test", { exact: true }),
  ).toBeVisible();
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= window.innerWidth,
    ),
  ).toBe(true);
  await page.getByRole("button", { name: "Sign out", exact: true }).click();
  await expect(
    page.getByRole("heading", { name: "Your account comes first." }),
  ).toBeVisible();
  await expect(page.getByText("Controlled local student")).toHaveCount(0);
  await expect(
    page.getByText("local@example.test", { exact: true }),
  ).toHaveCount(0);
  expect(paths.filter((path) => path === "/auth/logout")).toHaveLength(1);
});

for (const outcome of ["confirmed", "ambiguous"] as const) {
  test(`controlled contract: local logout ${outcome} after a provider lookup outage`, async ({
    page,
  }) => {
    const me = sessionFixture();
    const tokens: string[] = [];
    await contract(
      page,
      () => me,
      (path, _body, headers) => {
        if (path === "/auth/logout") {
          tokens.push(headers["x-csrf-token"]);
          return outcome === "confirmed"
            ? { data: { signed_out: true } }
            : {
                status: 503,
                error: {
                  code: "unavailable",
                  message: "Unknown logout outcome",
                },
              };
        }
        return {};
      },
    );
    await page.goto("/account");
    await expect(
      page.getByRole("heading", { name: me.account.name, exact: true }),
    ).toBeVisible();
    await page.route(`${apiOrigin}/v1/me`, async (route) => {
      await route.fulfill({
        status: 503,
        headers: {
          "Access-Control-Allow-Origin": "http://127.0.0.1:3104",
          "Access-Control-Allow-Credentials": "true",
        },
        json: {
          request_id: "controlled-lookup-outage",
          error: {
            code: "identity_unavailable",
            message: "Provider unavailable",
          },
        },
      });
    });
    await page.getByRole("button", { name: "Sign out", exact: true }).click();
    await expect(
      page.getByRole("heading", { name: "Your account comes first." }),
    ).toBeVisible();
    await expect(
      page.getByRole("heading", { name: me.account.name, exact: true }),
    ).toHaveCount(0);
    if (outcome === "ambiguous")
      await expect(
        page.getByText(/We could not confirm sign-out/),
      ).toBeVisible();
    else
      await expect(page.getByText(/We could not confirm sign-out/)).toHaveCount(
        0,
      );
    expect(tokens).toEqual([me.session.csrf_token]);
  });
}

test("controlled contract: pending grant needs explicit confirmation and cannot expose reserved actions", async ({
  page,
}) => {
  const me = sessionFixture("super_admin");
  const target = {
    id: "controlled-admin",
    name: "Controlled admin",
    email: "admin@example.test",
    phone: "",
    role: "admin",
    blocked: false,
    profile_complete: true,
    created_at: "2026-11-16T12:00:00Z",
    revision: 7,
  };
  let posts = 0;
  await contract(
    page,
    () => me,
    (path, body) => {
      if (path === "/v1/staff/accounts")
        return { data: { accounts: [target], next_cursor: null } };
      if (path === "/v1/staff/accounts/controlled-admin/permissions" && body) {
        posts++;
        return {
          status: 202,
          data: { operation_id: "controlled-operation", status: "pending" },
        };
      }
      if (path === "/v1/staff/accounts/controlled-admin/permissions")
        return {
          data: {
            account_id: target.id,
            role: "admin",
            revision: 7,
            grants: [],
          },
        };
      return {};
    },
  );
  await page.goto("/staff/permissions");
  await page
    .getByRole("button", { name: "Manage access for Controlled admin" })
    .click();
  const actions = page.getByLabel("Permission action");
  await expect(actions).not.toContainText("question.moderate");
  await expect(actions).not.toContainText("permissions.manage");
  await actions.selectOption("announcement.publish");
  await page
    .getByLabel("Reason for permission")
    .fill("Controlled contract permission test");
  await page
    .getByRole("button", { name: "Grant permission", exact: true })
    .click();
  await expect(page.getByRole("main").getByRole("status")).toContainText(
    "Pending confirmation",
  );
  await expect(
    page.getByRole("button", { name: "Grant permission", exact: true }),
  ).toBeDisabled();
  expect(posts).toBe(1);
});
