// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, expect, it } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { BatchPicker } from "./batch-picker";
import type { Batch } from "@/lib/api";
import { publicCourseFixture } from "../../tests/catalogue-fixture";
afterEach(cleanup);
const batches: Batch[] = [
  {
    ...publicCourseFixture().batches[0],
    id: "b1",
    title: "Morning batch",
    starts_at: "2027-02-01T05:30:00Z",
    ends_at: null,
    sales_close_at: "2027-01-30T00:00:00Z",
    price_paise: 123400,
    currency: "INR",
    tax_inclusive: true,
    access_years: 5,
    instructor_names: ["Test instructor"],
  },
  {
    ...publicCourseFixture().batches[0],
    id: "b2",
    title: "Evening batch",
    starts_at: "2027-03-01T12:30:00Z",
    ends_at: null,
    sales_close_at: "2027-02-28T00:00:00Z",
    price_paise: 246800,
    currency: "INR",
    tax_inclusive: true,
    access_years: 5,
    instructor_names: [],
  },
];
it("updates the selected inclusive price without pretending checkout is available", async () => {
  render(<BatchPicker batches={batches} courseSlug="test-course" />);
  expect(screen.getByTestId("selected-price")).toHaveTextContent("₹1,234");
  await userEvent.click(screen.getByRole("radio", { name: /Evening batch/ }));
  expect(screen.getByTestId("selected-price")).toHaveTextContent("₹2,468");
  expect(
    screen.getByRole("button", { name: "Enrollment unavailable" }),
  ).toBeDisabled();
});
it("does not invent a price or purchase action for a course without offers", () => {
  render(<BatchPicker batches={[]} courseSlug="test-course" />);
  expect(screen.getByText("No batch is open for enrollment.")).toBeVisible();
  expect(screen.queryByTestId("selected-price")).not.toBeInTheDocument();
});
it("links only the selected local batch when checkout capability is available", async () => {
  const ids = [
    "11111111-1111-1111-1111-111111111111",
    "22222222-2222-2222-2222-222222222222",
  ];
  render(
    <BatchPicker
      batches={batches.map((batch, index) => ({ ...batch, id: ids[index] }))}
      courseSlug="test-course"
      checkoutAvailable
    />,
  );
  expect(
    screen.getByRole("link", { name: "Review this batch" }),
  ).toHaveAttribute("href", `/checkout?batch=${ids[0]}`);
  await userEvent.click(screen.getByRole("radio", { name: /Evening batch/ }));
  expect(
    screen.getByRole("link", { name: "Review this batch" }),
  ).toHaveAttribute("href", `/checkout?batch=${ids[1]}`);
});
it("switches the selected batch schedule and refund terms together without enabling checkout", async () => {
  render(
    <BatchPicker
      courseSlug="test-course"
      batches={batches.map((batch, index) => ({
        ...batch,
        price_version_id: `price-${index}`,
        policy_version_id: `policy-${index}`,
        refund_terms: index ? "Evening refund terms" : "Morning refund terms",
        schedule_disclosure: index
          ? "Evening approved schedule"
          : "Morning approved schedule",
        timezone: "Asia/Kolkata",
        class_attendance_percent: 45,
        certificate_classes_percent: 45,
      }))}
    />,
  );
  expect(screen.getByText("Morning refund terms")).toBeVisible();
  expect(screen.getByText("Morning approved schedule")).toBeVisible();
  await userEvent.click(screen.getByRole("radio", { name: /Evening batch/ }));
  expect(screen.getByText("Evening refund terms")).toBeVisible();
  expect(screen.getByText("Evening approved schedule")).toBeVisible();
  expect(screen.queryByText("Morning refund terms")).not.toBeInTheDocument();
  expect(screen.getByText(/45% of classes/)).toBeVisible();
  expect(
    screen.getByRole("button", { name: "Enrollment unavailable" }),
  ).toBeDisabled();
});
