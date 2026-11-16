import type { StaffCourse } from "../src/lib/catalogue-contract";
import type { Course } from "../src/lib/api";

export function publicCourseFixture(): Course {
  return {
    id: "public-course-test",
    slug: "controlled-public-law",
    title: "Controlled public contract fixture",
    summary: "Used only by automated tests.",
    description: "Explicit test data, never a runtime catalogue fallback.",
    image_url: "",
    batches: [
      {
        id: "public-batch-test",
        title: "Controlled offer fixture",
        starts_at: "2027-12-01T05:30:00Z",
        ends_at: null,
        sales_close_at: "2027-11-30T18:30:00Z",
        price_paise: 123400,
        currency: "INR",
        tax_inclusive: true,
        access_years: 5,
        instructor_names: ["Controlled instructor"],
        price_version_id: "price-test",
        policy_version_id: "policy-test",
        refund_terms: "Controlled approved refund terms.",
        schedule_disclosure: "Controlled approved class schedule.",
        timezone: "Asia/Kolkata",
        class_attendance_percent: 45,
        certificate_classes_percent: 45,
      },
    ],
  };
}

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
