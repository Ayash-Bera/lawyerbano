// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, expect, it } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { AssessmentAudienceGuide, assessmentAudienceRoutes, type AssessmentAudienceRoutes, type WorkbookAudience } from "./audience-guide";
import { assessmentOfferFixture, assessmentQuizOfferFixture } from "../../../tests/assessment-fixture";
import type { AssessmentQuiz } from "@/lib/assessments-contract";

afterEach(cleanup);
const destinations = [
  ["Advocate - Civil", "Civil", "/assessments/civil"],
  ["Advocate - Criminal", "Criminal", "/assessments/criminal"],
  ["Advocate - Corporate", "Corporate", "/assessments/corporate"],
  ["Advocate - Cyber Crime", "Cyber Crime", "/assessments/cyber"],
  ["Advocate - Income Tax", "Income Tax", "/assessments/tax"],
] as const;
const routes: AssessmentAudienceRoutes = Object.fromEntries(destinations.map(([audience, title, href]) => [audience, { title, href }]));
routes["Law student and Other"] = { title: "Legal fundamentals", href: "/assessments/fundamentals" };
routes["HR professional"] = { title: "HR", href: "/assessments/hr" };
routes["Business owner/ Entrepreneur"] = { title: "Business", href: "/assessments/business" };

it.each(destinations)("routes %s only after an explicit practice-field choice", async (_audience, field, href) => {
  const user = userEvent.setup();
  render(<AssessmentAudienceGuide routes={routes} />);
  await user.click(screen.getByRole("radio", { name: "Advocate" }));
  expect(screen.queryByRole("link")).not.toBeInTheDocument();
  await user.click(screen.getByRole("radio", { name: field }));
  expect(screen.getByRole("link", { name: "View this assessment" })).toHaveAttribute("href", href);
});

it.each([
  ["Law student", "Law student and Other"], ["Other", "Law student and Other"],
  ["HR professional", "HR professional"], ["Business owner", "Business owner/ Entrepreneur"],
] as const)("routes %s to its available quiz without an advocate field", async (audience, target: WorkbookAudience) => {
  render(<AssessmentAudienceGuide routes={routes} />);
  await userEvent.click(screen.getByRole("radio", { name: audience }));
  expect(screen.getByRole("link", { name: "View this assessment" })).toHaveAttribute("href", routes[target]!.href);
  expect(screen.queryByRole("group", { name: "Which field do you mainly practise in?" })).not.toBeInTheDocument();
});

it("clears the old field when changing audience and never links to an unavailable quiz", async () => {
  const user = userEvent.setup();
  render(<AssessmentAudienceGuide routes={{ "Law student and Other": routes["Law student and Other"] }} />);
  await user.click(screen.getByRole("radio", { name: "Advocate" }));
  await user.click(screen.getByRole("radio", { name: "Civil" }));
  expect(screen.getByRole("status")).toHaveTextContent("This quiz is not open yet.");
  expect(screen.queryByRole("link")).not.toBeInTheDocument();
  await user.click(screen.getByRole("radio", { name: "Other" }));
  expect(screen.getByRole("link")).toHaveAttribute("href", "/assessments/fundamentals");
  await user.click(screen.getByRole("radio", { name: "Advocate" }));
  expect(screen.getByRole("radio", { name: "Civil" })).not.toBeChecked();
  expect(screen.queryByRole("link")).not.toBeInTheDocument();
});

it("supports keyboard selection through the native radio group", async () => {
  const user = userEvent.setup();
  render(<AssessmentAudienceGuide routes={routes} />);
  await user.tab();
  expect(screen.getByRole("radio", { name: "Advocate" })).toHaveFocus();
  await user.keyboard("{ArrowRight}");
  expect(screen.getByRole("radio", { name: "Law student" })).toBeChecked();
  await user.tab();
  expect(screen.getByRole("link", { name: "View this assessment" })).toHaveFocus();
});

it("maps all eight server categories by metadata without guessing from titles or exposing legacy offers", () => {
  const definitions: [AssessmentQuiz["audience"], AssessmentQuiz["advocate_field"], WorkbookAudience][] = [
    ["advocate", "civil", "Advocate - Civil"], ["advocate", "criminal", "Advocate - Criminal"],
    ["advocate", "corporate", "Advocate - Corporate"], ["advocate", "cyber_crime", "Advocate - Cyber Crime"],
    ["advocate", "income_tax", "Advocate - Income Tax"], ["student", undefined, "Law student and Other"],
    ["hr", undefined, "HR professional"], ["business", undefined, "Business owner/ Entrepreneur"],
  ];
  const offers = definitions.map(([audience, advocate_field], index) => ({ ...assessmentQuizOfferFixture(), id: `0000000${index + 1}-1111-4111-8111-111111111111`, title: `Server quiz ${index + 1}`, quiz: { ...assessmentQuizOfferFixture().quiz!, audience, advocate_field } }));
  const result = assessmentAudienceRoutes([assessmentOfferFixture(), ...offers]);
  expect(Object.keys(result)).toHaveLength(8);
  definitions.forEach(([, , audience], index) => expect(result[audience]).toEqual({ title: offers[index].title, href: `/assessments/${offers[index].id}` }));
});
