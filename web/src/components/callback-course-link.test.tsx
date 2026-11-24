// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, expect, it } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { CallbackCourseLink } from "./callback-course-link";

afterEach(cleanup);
const course = { course_id: "11111111-1111-1111-1111-111111111111", course_title: "Current staff course title" };

it("displays current staff linkage without constructing a public course URL", () => {
  render(<CallbackCourseLink linkage={{ status: "ready", course }} />);
  expect(screen.getByText(course.course_title)).toBeVisible();
  expect(screen.getByText(/Course reference:/)).toHaveTextContent(course.course_id);
  expect(screen.queryByRole("link")).not.toBeInTheDocument();
});
it("uses general enquiry only for an explicitly unlinked record", () => {
  render(<CallbackCourseLink linkage={{ status: "ready", course: { course_id: null, course_title: null } }} />);
  expect(screen.getByText("General enquiry")).toBeVisible();
});
it("retains linked identity when a course title is unavailable", () => {
  render(<CallbackCourseLink linkage={{ status: "ready", course: { ...course, course_title: null } }} />);
  expect(screen.getByText("Linked course unavailable")).toBeVisible();
  expect(screen.getByText(/Course reference:/)).toHaveTextContent(course.course_id);
  expect(screen.queryByText("General enquiry")).not.toBeInTheDocument();
});
it.each(["loading", "unavailable", "denied", "stale"] as const)("removes private course context when %s", (status) => {
  const { rerender } = render(<CallbackCourseLink linkage={{ status: "ready", course }} />);
  rerender(<CallbackCourseLink linkage={{ status }} />);
  expect(screen.queryByText(course.course_title)).not.toBeInTheDocument();
  expect(screen.queryByText(/Course reference:/)).not.toBeInTheDocument();
  expect(screen.queryByText("General enquiry")).not.toBeInTheDocument();
});
it("rejects a title without a linked course identity", () => {
  render(<CallbackCourseLink linkage={{ status: "ready", course: { ...course, course_id: null } }} />);
  expect(screen.getByRole("status")).toHaveTextContent("unavailable");
  expect(screen.queryByText(course.course_title)).not.toBeInTheDocument();
});
