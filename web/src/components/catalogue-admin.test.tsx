// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, expect, it, vi } from "vitest";
import {
  cleanup,
  render,
  screen,
  within,
  waitFor,
} from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import { SessionProvider } from "./session-provider";
import { CatalogueAdmin } from "./catalogue-admin";
import { catalogueFixture } from "../../tests/catalogue-fixture";
import { jsonReply, sessionFixture } from "../../tests/session-fixture";
import type { Role } from "@/lib/identity-contract";
import type { StaffCourse } from "@/lib/catalogue-contract";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});
function setup(
  role: Role,
  props: React.ComponentProps<typeof CatalogueAdmin> = {},
  course = catalogueFixture(),
  handle?: (
    url: URL,
    init: RequestInit,
  ) => Response | Promise<Response> | undefined,
) {
  const paths: string[] = [];
  vi.stubGlobal("fetch", async (url: URL, init: RequestInit) => {
    paths.push(url.pathname);
    if (url.pathname === "/v1/me") return jsonReply(sessionFixture(role));
    if (url.pathname === "/v1/capabilities")
      return jsonReply({
        authentication: true,
        staff: true,
        staff_catalogue: true,
        instructor_catalogue: true,
        checkout: false,
        callbacks: true,
      });
    const custom = handle?.(url, init);
    if (custom) return custom;
    if (url.pathname === "/v1/staff/instructors")
      return jsonReply({ instructors: [], next_cursor: null });
    if (url.pathname === "/v1/staff/batches/batch-local")
      return jsonReply({ batch: course.batches[0] });
    if (url.pathname === "/v1/staff/courses/course-local")
      return jsonReply({ course });
    return jsonReply({ courses: [course], next_cursor: null });
  });
  const controller = createSessionController({
    client: createApiClient("http://localhost:8080"),
  });
  render(
    <SessionProvider controller={controller}>
      <CatalogueAdmin {...props} />
    </SessionProvider>,
  );
  return paths;
}
it("shows drafts to admins without course mutation controls", async () => {
  setup("admin");
  expect(await screen.findByText("Controlled local course")).toBeVisible();
  expect(
    within(screen.getByRole("table")).getByText("Unpublished", { exact: true }),
  ).toBeVisible();
  expect(
    screen.queryByRole("button", { name: /Create course|Publish course/ }),
  ).not.toBeInTheDocument();
});
it("uses the assigned course endpoint for instructors without loading platform instructors", async () => {
  const paths = setup("instructor", { instructor: true });
  await screen.findByText("Controlled local course");
  expect(paths).toContain("/v1/instructor/courses");
  expect(paths.some((path) => path.startsWith("/v1/staff/"))).toBe(false);
  expect(
    screen.queryByRole("button", { name: /Create|Publish|Assign/ }),
  ).not.toBeInTheDocument();
});
it("locks published course content and explains withdrawal without claiming entitlement revocation", async () => {
  const course = {
    ...catalogueFixture(),
    published: true,
    ever_published: true,
    publication_blockers: [],
  };
  setup("super_admin", { courseId: course.id }, course);
  expect(await screen.findByLabelText("Course title")).toBeDisabled();
  expect(screen.getByLabelText("Course slug")).toHaveAttribute("readonly");
  expect(
    screen.getByText(/Purchased learning access is unchanged/),
  ).toBeVisible();
  expect(screen.getByRole("button", { name: "Withdraw course" })).toBeEnabled();
});
it("submits an exact price version and keeps pending confirmation separate from saved", async () => {
  const posted: { body: unknown; headers: Headers }[] = [];
  setup(
    "super_admin",
    { batchId: "batch-local" },
    catalogueFixture(),
    (url, init) => {
      if (url.pathname.endsWith("/prices")) {
        posted.push({
          body: JSON.parse(String(init.body)),
          headers: new Headers(init.headers),
        });
        return jsonReply({ operation_id: "price-op", status: "pending" }, 202);
      }
    },
  );
  const price = await screen.findByRole("form", { name: "Add price version" });
  await userEvent.type(
    within(price).getByLabelText("Inclusive price (INR)"),
    "89999999999999.99",
  );
  await userEvent.type(
    within(price).getByLabelText("Tax approval reference"),
    "Approved tax memo",
  );
  await userEvent.type(
    within(price).getByLabelText("Reason"),
    "New approved price",
  );
  await userEvent.click(
    within(price).getByRole("button", { name: "Add price version" }),
  );
  expect(await screen.findByText(/Pending confirmation/)).toBeVisible();
  expect(posted[0].body).toEqual({
    total_paise: 8999999999999999,
    currency: "INR",
    tax_inclusive: true,
    tax_approval_ref: "Approved tax memo",
    expected_revision: 4,
    reason: "New approved price",
  });
  expect(posted[0].headers.get("X-CSRF-Token")).toBe("test-csrf");
  expect(posted[0].headers.get("Idempotency-Key")).toMatch(/^[a-f0-9-]{36}$/);
  expect(posted).toHaveLength(1);
  expect(
    within(price).getByRole("button", { name: "Add price version" }),
  ).toBeDisabled();
  expect(screen.queryByText(/Change confirmed/)).not.toBeInTheDocument();
});
it("shows publication blockers without providing a client approval override", async () => {
  setup("super_admin", { courseId: "course-local" });
  expect(
    await screen.findByText("Operator approval is required."),
  ).toBeVisible();
  expect(screen.getByRole("button", { name: "Publish course" })).toBeDisabled();
  expect(screen.queryByRole("checkbox")).not.toBeInTheDocument();
});
it("keeps policy history immutable while permitting a new version", async () => {
  const course: StaffCourse = {
    ...catalogueFixture(),
    policies: [
      {
        id: "policy-old",
        course_id: "course-local",
        terms: "Existing approved refund terms",
        approval_ref: "Operator memo",
        created_at: "2026-11-16T12:00:00Z",
      },
    ],
  };
  setup("super_admin", { courseId: course.id }, course);
  expect(
    await screen.findByText("Existing approved refund terms"),
  ).toBeVisible();
  expect(
    screen.getByRole("form", { name: "Add refund policy version" }),
  ).toBeVisible();
  expect(
    screen.queryByRole("button", { name: /Edit policy|Delete policy/ }),
  ).not.toBeInTheDocument();
});

it("accepts a supplementary-letter title at the code-point limit without browser truncation", async () => {
  const posts: unknown[] = [];
  setup(
    "super_admin",
    { courseId: "course-local" },
    catalogueFixture(),
    (url, init) => {
      if (
        url.pathname === "/v1/staff/courses/course-local" &&
        init.method === "PATCH"
      ) {
        posts.push(JSON.parse(String(init.body)));
        return jsonReply(
          { operation_id: "unicode-course", status: "pending" },
          202,
        );
      }
    },
  );
  const title = await screen.findByLabelText("Course title");
  expect(title).not.toHaveAttribute("maxlength");
  await userEvent.clear(title);
  await userEvent.type(title, "𐐀".repeat(200));
  const form = screen.getByRole("form", { name: "Update course" });
  await userEvent.type(
    within(form).getByLabelText("Reason"),
    "Preserve supplementary letters",
  );
  await userEvent.click(
    within(form).getByRole("button", { name: "Update course" }),
  );
  await screen.findByText(/Pending confirmation/);
  expect(posts).toEqual([expect.objectContaining({ title: "𐐀".repeat(200) })]);
});

it("saves a draft whose sales window blocks publication", async () => {
  const course = catalogueFixture();
  course.batches[0].sales_close_at = "2027-12-02T05:30:00Z";
  course.batches[0].publication_blockers = [
    { code: "sale_after_start", field: "batch.sales_close_at" },
  ];
  const posts: unknown[] = [];
  setup("super_admin", { batchId: "batch-local" }, course, (url, init) => {
    if (
      url.pathname === "/v1/staff/batches/batch-local" &&
      init.method === "PATCH"
    ) {
      posts.push(JSON.parse(String(init.body)));
      return jsonReply(
        { operation_id: "draft-update", status: "pending" },
        202,
      );
    }
  });
  await screen.findByText("Sales must close before classes start.");
  expect(screen.getByRole("button", { name: "Publish batch" })).toBeDisabled();
  const form = screen.getByRole("form", { name: "Update batch" });
  await userEvent.type(
    within(form).getByLabelText("Reason"),
    "Update draft independently",
  );
  await userEvent.click(
    within(form).getByRole("button", { name: "Update batch" }),
  );
  await screen.findByText(/Pending confirmation/);
  expect(posts).toEqual([
    expect.objectContaining({
      sales_close_at: "2027-12-02T05:30:00.000Z",
      expected_revision: 4,
    }),
  ]);
});
it("checks a pending receipt explicitly and reloads before enabling further writes", async () => {
  let posts = 0;
  let checks = 0;
  let reads = 0;
  setup(
    "super_admin",
    { courseId: "course-local" },
    catalogueFixture(),
    (url, init) => {
      if (url.pathname.endsWith("/policies")) {
        posts++;
        return jsonReply(
          { operation_id: "pending-policy", status: "pending" },
          202,
        );
      }
      if (url.pathname === "/v1/operations/pending-policy") {
        checks++;
        return jsonReply({
          operation_id: "pending-policy",
          status: "confirmed",
          resource_type: "policy",
          resource_id: "new-policy",
          revision: 4,
        });
      }
      if (
        url.pathname === "/v1/staff/courses/course-local" &&
        init.method !== "POST"
      ) {
        reads++;
        return jsonReply({
          course: { ...catalogueFixture(), revision: reads > 1 ? 4 : 3 },
        });
      }
    },
  );
  const form = await screen.findByRole("form", {
    name: "Add refund policy version",
  });
  await userEvent.type(
    within(form).getByLabelText("Refund terms"),
    "Operator reviewed terms",
  );
  await userEvent.type(
    within(form).getByLabelText("Reason"),
    "Add approved version",
  );
  await userEvent.click(
    within(form).getByRole("button", { name: "Add refund policy version" }),
  );
  await screen.findByText(/Pending confirmation/);
  expect(checks).toBe(0);
  expect(posts).toBe(1);
  await userEvent.click(
    screen.getByRole("button", { name: "Check confirmation" }),
  );
  await screen.findByText("Change confirmed.");
  await screen.findByText("Revision 4");
  expect(checks).toBe(1);
  expect(posts).toBe(1);
  await waitFor(() =>
    expect(
      within(form).getByRole("button", { name: "Add refund policy version" }),
    ).toBeEnabled(),
  );
});
it("reloads changed publication blockers after a server rejection without retrying", async () => {
  let posts = 0;
  let reads = 0;
  setup(
    "super_admin",
    { courseId: "course-local" },
    catalogueFixture(),
    (url, init) => {
      if (url.pathname.endsWith("/publication")) {
        posts++;
        return new Response(
          JSON.stringify({
            request_id: "block",
            error: {
              code: "publication_blocked",
              message: "Approval revoked",
              fields: { content_approval_ref: "Needs review" },
            },
          }),
          { status: 409 },
        );
      }
      if (url.pathname === "/v1/staff/courses/course-local" && !init.method) {
        reads++;
        return jsonReply({
          course: {
            ...catalogueFixture(),
            publication_blockers:
              reads === 1
                ? []
                : [
                    {
                      code: "approval_required",
                      field: "content_approval_ref",
                    },
                  ],
          },
        });
      }
    },
  );
  const form = await screen.findByRole("form", { name: "Publish course" });
  await userEvent.type(
    within(form).getByLabelText("Reason"),
    "Publish approved course",
  );
  await userEvent.click(
    within(form).getByRole("button", { name: "Publish course" }),
  );
  await screen.findByText("Operator approval is required.");
  expect(
    within(form).getByRole("button", { name: "Publish course" }),
  ).toBeDisabled();
  expect(posts).toBe(1);
  expect(screen.queryByText("Change confirmed.")).not.toBeInTheDocument();
});
