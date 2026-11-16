import type { StaffCourse } from "../src/lib/catalogue-contract";

export function catalogueFixture(): StaffCourse {
  return {
    id: "course-local",
    slug: "controlled-law",
    title: "Controlled local course",
    summary: "Explicit test contract",
    description: "Only used by automated tests.",
    image_url: "",
    content_approval_ref: "",
    published: false,
    ever_published: false,
    revision: 3,
    publication_blockers: [
      { code: "approval_required", field: "content_approval_ref" },
    ],
    policies: [],
    assignments: [],
    batches: [
      {
        id: "batch-local",
        course_id: "course-local",
        title: "Controlled local batch",
        starts_at: "2027-12-01T05:30:00Z",
        ends_at: "2027-12-31T05:30:00Z",
        sales_open_at: "2027-11-01T00:00:00Z",
        sales_close_at: "2027-11-30T18:30:00Z",
        schedule_disclosure: "Future schedule awaiting approval.",
        schedule_approval_ref: "",
        price_version_id: null,
        policy_version_id: null,
        published: false,
        revision: 4,
        sales_state: "unavailable",
        publication_blockers: [
          { code: "approval_required", field: "schedule_approval_ref" },
        ],
        prices: [],
      },
    ],
  };
}
