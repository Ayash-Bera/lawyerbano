// @vitest-environment jsdom
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import "@testing-library/jest-dom/vitest";
import { MainHomepage } from "./homepage";

beforeEach(() => {
  vi.stubGlobal("matchMedia", (query: string) => ({
    matches: query.includes("reduced-motion"),
    addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {},
  }));
  vi.stubGlobal("ResizeObserver", class { observe() {} disconnect() {} unobserve() {} });
  vi.stubGlobal("IntersectionObserver", class { observe() {} disconnect() {} unobserve() {} });
});
afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

it("presents eight exact quiz titles without implying open enrolment", () => {
  render(<MainHomepage />);
  const categories = within(screen.getByRole("list", { name: "Eight quiz categories" }));
  expect(categories.getAllByRole("heading").map(node => node.textContent)).toEqual([
    "Certified Civil Lawyer Certification Assesment",
    "Certified Criminal Lawyer Certification Assesment",
    "Certified Corporate Lawyer Certification Assesment",
    "Certified Cyber Crime Lawyer Certification Assesment",
    "Certified Income Tax Lawyer Certification Assesment",
    "Certified in Legal Fundamentals Assesment",
    "Certified HR Assesment",
    "Certified Law-Smart Entrepreneur Assesment",
  ]);
  expect(screen.getByText(/Quiz enrolment is not open yet/)).toBeInTheDocument();
  expect(screen.getAllByRole("main")).toHaveLength(1);
  expect(screen.getAllByRole("heading", { level: 1 })).toHaveLength(1);
});

it("keeps the three legacy courses on their existing detail routes without importing prices", () => {
  render(<MainHomepage />);
  const courses = screen.getByRole("region", { name: /The work behind\s*the argument\./ });
  const links = within(courses).getAllByRole("link").map(link => link.getAttribute("href"));
  expect(links).toEqual([
    "https://lawyerbano.com/courses/beginners-guide-to-law/",
    "https://lawyerbano.com/courses/module-1-court-filing-basics/",
    "https://lawyerbano.com/courses/practical-law-for-junior-advocates-drafting-filing-court-procedures/",
    "https://lawyerbano.com/courses/",
  ]);
  expect(courses.textContent).not.toContain("₹");
  expect(within(courses).getByText(/Review each course page/)).toBeInTheDocument();
});

it("limits the reference price to the materials option and keeps eligibility explicit", () => {
  const { container } = render(<MainHomepage />);
  const certificate = container.querySelector('[data-tier="certificate-only"]')!;
  const materials = container.querySelector('[data-tier="certificate-materials"]')!;
  expect(certificate.textContent).toContain("₹299");
  expect(certificate.querySelector("del")).toBeNull();
  expect(materials.querySelector("del")?.textContent).toBe("₹16,549");
  expect(materials.textContent).toContain("₹399");
  for (const text of ["Legal bundles", "Legal dictionary", "Bare acts"]) expect(materials.textContent).toContain(text);
  expect(container.querySelectorAll("del")).toHaveLength(1);
  expect(screen.getByText(/Payment alone does not qualify you/)).toBeInTheDocument();
  expect(container.querySelector("form")).toBeNull();
  expect(container.textContent).not.toMatch(/operator review|reference-price basis|GST included|₹999|50K|top 1%/i);
});

it("preserves public assessment, legacy account and policy destinations", () => {
  const { container } = render(<MainHomepage />);
  for (const link of screen.getAllByRole("link", { name: "Explore assessments" })) expect(link).toHaveAttribute("href", "https://bundles.lawyerbano.com/");
  const hrefs = Array.from(container.querySelectorAll("a")).map(link => link.getAttribute("href"));
  for (const path of ["courses", "about", "contact", "dashboard", "my-account", "student-registration", "cart-2", "website-details", "certificate-and-assessment"]) expect(hrefs).toContain(`https://lawyerbano.com/${path}/`);
  expect(within(screen.getByRole("navigation", { name: "Policies and website information", hidden: true })).getAllByRole("link", { hidden: true })).toHaveLength(16);
  expect(container.textContent).toContain("Lawyerbano is a unit of Doctem Infra LLP.");
  expect(hrefs).not.toContain("https://bundles.lawyerbano.com/account");
  expect(container.querySelector("#assessments #subjects")).not.toBeNull();
  expect(container.querySelector("#pricing #learning-options")).not.toBeNull();
});

it("opens the mobile menu by keyboard and closes with Escape, restoring focus", async () => {
  const user = userEvent.setup();
  render(<MainHomepage />);
  const button = screen.getByRole("button", { name: "Open menu" });
  button.focus();
  await user.keyboard("{Enter}");
  expect(button).toHaveAttribute("aria-expanded", "true");
  const mobile = await screen.findByRole("navigation", { name: "Mobile navigation" });
  const firstLink = within(mobile).getByRole("link", { name: "Courses" });
  firstLink.focus();
  await user.keyboard("{Escape}");
  await waitFor(() => expect(screen.queryByRole("navigation", { name: "Mobile navigation" })).toBeNull());
  expect(button).toHaveFocus();
  expect(button).toHaveAttribute("aria-expanded", "false");
});
