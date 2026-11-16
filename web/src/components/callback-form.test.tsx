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
