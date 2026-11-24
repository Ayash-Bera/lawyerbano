// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { SessionSnapshot } from "@/lib/session";
import { meSchema } from "@/lib/identity-contract";
import {
  AccountRecoveryPanel,
  CurrentSessionPanel,
  PasswordChangePanel,
  currentSessionView,
  type IdentityRequestResult,
} from "./identity-security";
import {
  currentSessionFixture,
  currentSessionFixtures,
  identityRequestFixtures,
  passwordChangeFixtures,
  recoveryFixtures,
} from "./identity-security.fixtures";

afterEach(cleanup);

it("keeps the current-session fixture compatible with the existing wire schema", () => {
  expect(meSchema.parse(currentSessionFixture)).toEqual(currentSessionFixture);
});

it.each([
  [{ status: "loading" }, "loading"],
  [{ status: "signing_out" }, "loading"],
  [{ status: "signed_out" }, "empty"],
  [{ status: "reauthentication_required" }, "stale"],
  [{ status: "unavailable", code: "forbidden" }, "denied"],
  [{ status: "unavailable", code: "logout_unconfirmed" }, "unavailable"],
] satisfies [SessionSnapshot, string][])("maps controller state %j without private data", (snapshot, status) => {
  expect(currentSessionView(snapshot)).toEqual({ status });
});

it("maps authenticated data without inventing session or cookie evidence", () => {
  expect(currentSessionView({ status: "authenticated", me: currentSessionFixture })).toEqual(currentSessionFixtures.ready);
  render(<CurrentSessionPanel state={currentSessionFixtures.ready} />);
  expect(screen.getByText("learner@example.test")).toBeVisible();
  expect(screen.getByText(/No additional scoped permissions/)).toBeVisible();
  expect(screen.getByText("2030-01-01T12:15:00Z")).toHaveAttribute("datetime", currentSessionFixture.session.expires_at);
  expect(document.body).not.toHaveTextContent(currentSessionFixture.session.csrf_token);
  expect(document.body).not.toHaveTextContent(/cookie|HttpOnly/);
});

it.each(["loading", "empty", "denied", "stale", "unavailable", "error"] as const)("hides previously visible account data in the %s state", (status) => {
  const view = render(<CurrentSessionPanel state={currentSessionFixtures.ready} />);
  view.rerender(<CurrentSessionPanel state={currentSessionFixtures[status]} />);
  expect(screen.queryByText("learner@example.test")).not.toBeInTheDocument();
  expect(screen.queryByText("Example Learner")).not.toBeInTheDocument();
  expect(screen.getByRole(status === "loading" || status === "empty" ? "status" : "alert")).toBeVisible();
});

it.each(["loading", "empty", "denied", "stale", "unavailable", "error"] as const)("offers no security mutation in the %s state", (status) => {
  const request = vi.fn();
  render(<><PasswordChangePanel state={passwordChangeFixtures[status]} onRequest={request} /><AccountRecoveryPanel state={recoveryFixtures[status]} onRequest={request} /></>);
  expect(screen.queryByRole("button", { name: /Request/ })).not.toBeInTheDocument();
  expect(screen.queryByLabelText("Account email")).not.toBeInTheDocument();
  expect(request).not.toHaveBeenCalled();
});

it("keeps actions unavailable when no real adapter has been supplied", () => {
  render(<><PasswordChangePanel state={passwordChangeFixtures.ready} /><AccountRecoveryPanel state={recoveryFixtures.ready} /></>);
  expect(screen.getAllByRole("alert")).toHaveLength(2);
  expect(screen.queryByRole("button")).not.toBeInTheDocument();
});

it("runs the explicit status check callback", async () => {
  const reload = vi.fn();
  render(<CurrentSessionPanel state={currentSessionFixtures.error} onReload={reload} />);
  await userEvent.click(screen.getByRole("button", { name: "Check account status" }));
  expect(reload).toHaveBeenCalledOnce();
});

it("requests a managed password change without collecting passwords or claiming completion", async () => {
  const request = vi.fn().mockResolvedValue(identityRequestFixtures.accepted);
  render(<PasswordChangePanel state={passwordChangeFixtures.ready} onRequest={request} />);
  expect(document.querySelector('input[type="password"]')).toBeNull();
  await userEvent.click(screen.getByRole("button", { name: "Request password change" }));
  expect(request).toHaveBeenCalledExactlyOnceWith();
  expect(screen.getByRole("status")).toHaveTextContent("Your password has not been confirmed changed here.");
  expect(screen.getByRole("button", { name: "Request password change" })).toBeDisabled();
});

it("blocks duplicate submissions while a password request is unresolved", async () => {
  let finish!: (result: IdentityRequestResult) => void;
  const request = vi.fn(() => new Promise<IdentityRequestResult>((resolve) => { finish = resolve; }));
  render(<PasswordChangePanel state={passwordChangeFixtures.ready} onRequest={request} />);
  const form = screen.getByRole("button", { name: "Request password change" }).closest("form")!;
  fireEvent.submit(form);
  fireEvent.submit(form);
  expect(request).toHaveBeenCalledOnce();
  expect(screen.getByRole("button", { name: "Submitting request..." })).toBeDisabled();
  await act(async () => finish(identityRequestFixtures.pending));
  expect(screen.getByRole("status")).toHaveTextContent("pending confirmation");
  expect(screen.getByRole("button", { name: "Request password change" })).toBeDisabled();
});

it.each(["id", "revision"] as const)("discards old account outcomes when the %s changes", async (field) => {
  let finish!: (result: IdentityRequestResult) => void;
  const request = vi.fn(() => new Promise<IdentityRequestResult>((resolve) => { finish = resolve; }));
  const view = render(<PasswordChangePanel state={passwordChangeFixtures.ready} onRequest={request} />);
  await userEvent.click(screen.getByRole("button", { name: "Request password change" }));
  const data = { ...passwordChangeFixtures.ready.data, [field]: field === "id" ? "another-account" : 4 };
  view.rerender(<PasswordChangePanel state={{ status: "ready", data }} onRequest={request} />);
  await act(async () => finish(identityRequestFixtures.accepted));
  expect(screen.queryByText(/request accepted/)).not.toBeInTheDocument();
  expect(screen.getByRole("button", { name: "Request password change" })).toBeEnabled();
});

it("drops recovery input and late outcomes when availability is revoked", async () => {
  let finish!: (result: IdentityRequestResult) => void;
  const request = vi.fn(() => new Promise<IdentityRequestResult>((resolve) => { finish = resolve; }));
  const view = render(<AccountRecoveryPanel state={recoveryFixtures.ready} onRequest={request} />);
  await userEvent.type(screen.getByLabelText("Account email"), "learner@example.test");
  await userEvent.click(screen.getByRole("button", { name: "Request account recovery" }));
  view.rerender(<AccountRecoveryPanel state={recoveryFixtures.denied} onRequest={request} />);
  await act(async () => finish(identityRequestFixtures.accepted));
  expect(screen.getByRole("alert")).toHaveTextContent(/does not have permission/);
  expect(screen.queryByRole("status")).not.toBeInTheDocument();
  view.rerender(<AccountRecoveryPanel state={recoveryFixtures.ready} onRequest={request} />);
  expect(screen.getByLabelText("Account email")).toHaveValue("");
});

it("validates recovery input before requesting and uses a non-enumerating receipt", async () => {
  const request = vi.fn().mockResolvedValue(identityRequestFixtures.accepted);
  render(<AccountRecoveryPanel state={recoveryFixtures.ready} onRequest={request} />);
  const input = screen.getByLabelText("Account email");
  const button = screen.getByRole("button", { name: "Request account recovery" });
  await userEvent.click(button);
  await userEvent.type(input, "invalid-email");
  await userEvent.click(button);
  expect(request).not.toHaveBeenCalled();
  await userEvent.clear(input);
  await userEvent.type(input, "learner@example.test");
  await userEvent.click(button);
  expect(request).toHaveBeenCalledExactlyOnceWith({ email: "learner@example.test" });
  expect(screen.getByRole("status")).toHaveTextContent("If recovery is available for this account");
  expect(document.body).not.toHaveTextContent(/learner@example.test|email sent|message sent/i);
  expect(screen.queryByLabelText("Account email")).not.toBeInTheDocument();
});

it.each(["denied", "stale", "unavailable"] as const)("preserves the server's %s password outcome", async (status) => {
  const request = vi.fn().mockResolvedValue(identityRequestFixtures[status]);
  render(<PasswordChangePanel state={passwordChangeFixtures.ready} onRequest={request} />);
  await userEvent.click(screen.getByRole("button", { name: "Request password change" }));
  expect(screen.getByRole("alert")).toBeVisible();
  expect(screen.queryByRole("status")).not.toBeInTheDocument();
});

it("hides thrown provider details and prevents blind retry after an ambiguous recovery error", async () => {
  const request = vi.fn().mockRejectedValue(new Error("provider-private-contact-and-token"));
  render(<AccountRecoveryPanel state={recoveryFixtures.ready} onRequest={request} />);
  await userEvent.type(screen.getByLabelText("Account email"), "learner@example.test");
  await userEvent.click(screen.getByRole("button", { name: "Request account recovery" }));
  expect(screen.getByRole("alert")).toHaveTextContent("could not confirm this request");
  expect(document.body).not.toHaveTextContent(/provider-private|learner@example.test/);
  expect(screen.getByRole("button", { name: "Request account recovery" })).toBeDisabled();
  expect(request).toHaveBeenCalledOnce();
});
