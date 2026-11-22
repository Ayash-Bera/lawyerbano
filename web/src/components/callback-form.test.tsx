// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { CallbackForm } from "./callback-form";
import { createApiClient } from "@/lib/api";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});
const client = createApiClient("http://localhost:8080");
it("keeps disabled guidance truthful when contact details are unavailable", async () => {
  const request = vi.fn();
  vi.stubGlobal("fetch", request);
  render(<CallbackForm client={client} disabled />);
  expect(screen.getByRole("status")).toHaveTextContent(
    "Callback requests are temporarily unavailable. Please try again later.",
  );
  expect(screen.getByLabelText("Your name")).toBeDisabled();
  const submit = screen.getByRole("button", { name: "Request a callback" });
  expect(submit).toBeDisabled();
  await userEvent.click(submit);
  expect(request).not.toHaveBeenCalled();
});
it("requires a usable phone and contact permission before sending", async () => {
  const request = vi.fn();
  vi.stubGlobal("fetch", request);
  render(<CallbackForm client={client} />);
  await userEvent.type(screen.getByLabelText("Your name"), "Test Learner");
  await userEvent.type(screen.getByLabelText("Phone number"), "123");
  await userEvent.click(
    screen.getByRole("button", { name: "Request a callback" }),
  );
  expect(await screen.findByText(/Enter a valid phone number/)).toBeVisible();
  expect(request).not.toHaveBeenCalled();
});
it("reports server rejection without showing a received confirmation", async () => {
  vi.stubGlobal(
    "fetch",
    async () =>
      new Response(
        JSON.stringify({
          request_id: "test",
          error: { code: "rate_limited", message: "Try later" },
        }),
        { status: 429 },
      ),
  );
  render(<CallbackForm client={client} />);
  await userEvent.type(screen.getByLabelText("Your name"), "Test Learner");
  await userEvent.type(screen.getByLabelText("Phone number"), "9876543210");
  await userEvent.click(screen.getByRole("checkbox"));
  await userEvent.click(
    screen.getByRole("button", { name: "Request a callback" }),
  );
  expect(await screen.findByRole("alert")).toHaveTextContent(
    /wait before trying again/i,
  );
  expect(
    screen.queryByText("Your request is received."),
  ).not.toBeInTheDocument();
});
it("shows received only for a durable server receipt", async () => {
  vi.stubGlobal(
    "fetch",
    async () =>
      new Response(
        JSON.stringify({
          request_id: "test",
          data: { id: "test-receipt", status: "received" },
        }),
        { status: 201 },
      ),
  );
  render(<CallbackForm client={client} />);
  await userEvent.type(screen.getByLabelText("Your name"), "Test Learner");
  await userEvent.type(screen.getByLabelText("Phone number"), "9876543210");
  await userEvent.click(screen.getByRole("checkbox"));
  await userEvent.click(
    screen.getByRole("button", { name: "Request a callback" }),
  );
  expect(await screen.findByRole("status")).toHaveTextContent(
    "Your request is received.",
  );
});

it("keeps withdrawn-course details until an explicit general-enquiry choice and a new submission", async () => {
  const payloads: unknown[] = [];
  vi.stubGlobal("fetch", async (_url: unknown, init?: RequestInit) => {
    payloads.push(JSON.parse(String(init?.body)));
    return new Response(
      JSON.stringify(
        payloads.length === 1
          ? {
              request_id: "withdrawn-course",
              error: {
                code: "validation",
                message: "Check the request",
                fields: { course_slug: "This course is unavailable." },
              },
            }
          : {
              request_id: "general-enquiry",
              data: { id: "general-receipt", status: "received" },
            },
      ),
      { status: payloads.length === 1 ? 422 : 201 },
    );
  });
  render(<CallbackForm client={client} courseSlug="withdrawn-course" />);
  await userEvent.type(screen.getByLabelText("Your name"), "Test Learner");
  await userEvent.type(screen.getByLabelText("Phone number"), "9876543210");
  await userEvent.type(
    screen.getByLabelText("Email (optional)"),
    "learner@example.test",
  );
  await userEvent.type(
    screen.getByLabelText("What would you like to know? (optional)"),
    "Please discuss my learning interests.",
  );
  await userEvent.click(screen.getByRole("checkbox"));
  await userEvent.click(
    screen.getByRole("button", { name: "Request a callback" }),
  );
  const recovery = await screen.findByRole("button", {
    name: "Continue as a general enquiry",
  });
  expect(await screen.findByRole("alert")).toHaveTextContent(
    /course.*unavailable/i,
  );
  expect(screen.getByLabelText("Your name")).toHaveValue("Test Learner");
  expect(screen.getByLabelText("Phone number")).toHaveValue("9876543210");
  expect(screen.getByLabelText("Email (optional)")).toHaveValue(
    "learner@example.test",
  );
  expect(
    screen.getByLabelText("What would you like to know? (optional)"),
  ).toHaveValue("Please discuss my learning interests.");
  expect(screen.getByRole("checkbox")).toBeChecked();
  expect(
    screen.getByRole("button", { name: "Request a callback" }),
  ).toBeDisabled();
  expect(payloads).toHaveLength(1);
  expect(payloads[0]).toMatchObject({ course_slug: "withdrawn-course" });
  await userEvent.click(recovery);
  expect(
    screen.getByText("General enquiry. No course is selected."),
  ).toBeVisible();
  expect(screen.queryByText(/Your enquiry is about/)).not.toBeInTheDocument();
  expect(screen.getByLabelText("Your name")).toHaveValue("Test Learner");
  expect(screen.getByLabelText("Phone number")).toHaveValue("9876543210");
  expect(payloads).toHaveLength(1);
  expect(
    screen.queryByText("Your request is received."),
  ).not.toBeInTheDocument();
  await userEvent.click(
    screen.getByRole("button", { name: "Request a callback" }),
  );
  expect(await screen.findByRole("status")).toHaveTextContent(
    "general-receipt",
  );
  expect(payloads).toEqual([
    {
      name: "Test Learner",
      phone: "9876543210",
      email: "learner@example.test",
      message: "Please discuss my learning interests.",
      course_slug: "withdrawn-course",
    },
    {
      name: "Test Learner",
      phone: "9876543210",
      email: "learner@example.test",
      message: "Please discuss my learning interests.",
    },
  ]);
});
