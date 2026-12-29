// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, expect, it, vi } from "vitest";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import { SessionProvider } from "../session-provider";
import { AttemptRunner } from "./attempt";
import { AssessmentOfferPage } from "./offer";
import { AssessmentResultPage } from "./result";
import { AssessmentCheckoutPage } from "./checkout";
import { AssessmentAdmin } from "./admin";
import { assessmentAttemptFixture, assessmentChoiceFixture, assessmentIds, assessmentOfferFixture, assessmentOrderFixture } from "../../../tests/assessment-fixture";
import { jsonReply, sessionFixture } from "../../../tests/session-fixture";

const navigation = vi.hoisted(() => ({ push: vi.fn(), replace: vi.fn() }));
vi.mock("next/navigation", () => ({ useRouter: () => navigation, usePathname: () => "/" }));
afterEach(() => { cleanup(); sessionStorage.clear(); vi.unstubAllGlobals(); vi.clearAllMocks(); });
function setup(children: React.ReactNode, handle: (url: URL, init: RequestInit) => Response | Promise<Response> | undefined, signedIn = false, role: "student" | "super_admin" | "admin" = "student") {
  vi.stubGlobal("fetch", async (url: URL, init: RequestInit) => {
    if (url.pathname === "/v1/me") return signedIn ? jsonReply(sessionFixture(role)) : jsonReply({ code: "unauthorized", message: "Signed out" }, 401);
    if (url.pathname === "/v1/capabilities") return jsonReply({ authentication: false, staff: false, staff_catalogue: false, instructor_catalogue: false, checkout: false, callbacks: false });
    return handle(url, init) ?? jsonReply({ code: "not_found", message: "Unit route unavailable" }, 404);
  });
  const controller = createSessionController({ client: createApiClient("http://localhost:8080") });
  render(<SessionProvider controller={controller}>{children}</SessionProvider>);
  return controller;
}
it("serializes answer saves and reloads the authoritative state after a lost save response", async () => {
  const attempt = assessmentAttemptFixture();
  const saves: unknown[] = [];
  let failSave: ((reason: Error) => void) | undefined;
  setup(<AttemptRunner initial={{ attempt, receivedAt: performance.now() }} />, (url, init) => {
    if (url.pathname.endsWith("/answers")) { saves.push(JSON.parse(String(init.body))); return new Promise((_resolve, reject) => { failSave = reject; }); }
    if (url.pathname.endsWith(attempt.id)) return jsonReply({ attempt: { ...attempt, revision: 2, answers: [{ question_id: "q1", option_id: "a" }] } });
  });
  await userEvent.click(screen.getByRole("radio", { name: /Triangle/ }));
  expect(screen.getByRole("radio", { name: /Square/ })).toBeDisabled();
  expect(screen.getByRole("button", { name: "Next" })).toBeDisabled();
  expect(saves).toEqual([{ revision: 1, answers: [{ question_id: "q1", option_id: "a" }] }]);
  failSave?.(new Error("Lost response"));
  await userEvent.click(await screen.findByRole("button", { name: "Reload saved answers" }));
  await waitFor(() => expect(screen.getByRole("radio", { name: /Triangle/ })).toBeEnabled());
  expect(screen.getByRole("radio", { name: /Triangle/ })).toBeChecked();
  expect(screen.getByText("1 of 2 answers saved")).toBeVisible();
  expect(saves).toHaveLength(1);
});
it("keeps an uncertain assessment start identical after a retry", async () => {
  const posted: { body: string; key: string | null }[] = [];
  setup(<AssessmentOfferPage id={assessmentIds.offer} />, (url, init) => {
    if (url.pathname === `/v1/assessment-offers/${assessmentIds.offer}`) return jsonReply({ offer: assessmentOfferFixture() });
    if (url.pathname === "/v1/assessment-attempts") {
      posted.push({ body: String(init.body), key: new Headers(init.headers).get("Idempotency-Key") });
      if (posted.length === 1) return Promise.reject(new Error("Lost response"));
      return jsonReply({ attempt: assessmentAttemptFixture() });
    }
  });
  await userEvent.type(await screen.findByLabelText("Your full name"), "Practice Learner");
  await userEvent.click(screen.getByRole("button", { name: "Start assessment" }));
  const retry = await screen.findByRole("button", { name: "Recover my attempt" });
  await waitFor(() => expect(retry).toBeEnabled());
  expect(screen.getByLabelText("Your full name")).toBeDisabled();
  await userEvent.click(retry);
  await waitFor(() => expect(navigation.push).toHaveBeenCalledWith(`/assessments/attempts/${assessmentIds.attempt}`));
  expect(posted).toHaveLength(2);
  expect(posted[1]).toEqual(posted[0]);
});

it("locks an expired attempt and waits for the server result without scoring locally", async () => {
  const original = assessmentAttemptFixture();
  const attempt = { ...original, server_now: original.deadline_at };
  const methods: string[] = [];
  let finish: ((value: Response) => void) | undefined;
  setup(<AttemptRunner initial={{ attempt, receivedAt: performance.now() }} />, (url, init) => {
    if (url.pathname.endsWith(attempt.id)) {
      methods.push(init.method ?? "GET");
      return new Promise(resolve => { finish = resolve; });
    }
  });
  expect(screen.getByRole("radio", { name: /Triangle/ })).toBeDisabled();
  await waitFor(() => expect(methods).toEqual(["GET"]), { timeout: 2500 });
  expect(navigation.replace).not.toHaveBeenCalled();
  finish?.(jsonReply({ attempt: { ...attempt, revision: 2, status: "timed_out", result: { score: 0, total: 2, passed: false } } }));
  await waitFor(() => expect(navigation.replace).toHaveBeenCalledWith(`/assessments/attempts/${attempt.id}/result`));
  expect(methods).toEqual(["GET"]);
});
it("requires account binding, explicit choice and terms, then preserves an uncertain order", async () => {
  const attempt = { ...assessmentAttemptFixture(), status: "submitted", result: { score: 2, total: 2, passed: true } };
  const posted: { body: string; key: string | null }[] = [];
  setup(<AssessmentResultPage id={assessmentIds.attempt} />, (url, init) => {
    if (url.pathname.endsWith("/bind")) return jsonReply({ attempt: { ...attempt, bound: true } });
    if (url.pathname.endsWith(assessmentIds.attempt)) return jsonReply({ attempt });
    if (url.pathname.endsWith("/choices")) return jsonReply({ choices: [assessmentChoiceFixture()] });
    if (url.pathname === "/v1/assessment-orders") {
      posted.push({ body: String(init.body), key: new Headers(init.headers).get("Idempotency-Key") });
      if (posted.length === 1) return Promise.reject(new Error("Lost order response"));
      return jsonReply({ order: { ...assessmentOrderFixture(), id: posted[0].key } }, 202);
    }
  }, true);
  expect(await screen.findByRole("button", { name: "Connect result to this account" })).toBeEnabled();
  expect(screen.queryByRole("radio")).not.toBeInTheDocument();
  await userEvent.click(screen.getByRole("button", { name: "Connect result to this account" }));
  const option = await screen.findByRole("radio");
  expect(option).not.toBeChecked();
  const checkout = screen.getByRole("button", { name: "Continue to checkout" });
  expect(checkout).toBeDisabled();
  await userEvent.click(option);
  expect(checkout).toBeDisabled();
  await userEvent.click(screen.getByRole("checkbox"));
  await userEvent.click(checkout);
  const retry = await screen.findByRole("button", { name: "Recover existing checkout" });
  await waitFor(() => expect(retry).toBeEnabled());
  expect(option).toBeDisabled();
  await userEvent.click(retry);
  await waitFor(() => expect(navigation.push).toHaveBeenCalledWith(`/assessments/checkout/${posted[0].key}`));
  expect(posted).toHaveLength(2);
  expect(posted[1]).toEqual(posted[0]);
});

it("keeps unknown staff drafts locked and never publishes them as a side effect", async () => {
  const posted: { path: string; body: string; key: string | null }[] = [];
  setup(<AssessmentAdmin />, (url, init) => {
    if (url.pathname.startsWith("/v1/staff/assessment-")) {
      posted.push({ path: url.pathname, body: String(init.body), key: new Headers(init.headers).get("Idempotency-Key") });
      return posted.length === 1 ? Promise.reject(new Error("Lost draft response")) : jsonReply({ saved: true });
    }
  }, true, "super_admin");
  const editor = await screen.findByLabelText("Draft JSON");
  await userEvent.click(editor);
  await userEvent.paste(JSON.stringify({ offer: assessmentOfferFixture() }));
  await userEvent.click(screen.getByRole("button", { name: "Validate and save draft" }));
  const retry = await screen.findByRole("button", { name: "Recover original change" });
  await waitFor(() => expect(retry).toBeEnabled());
  expect(editor).toBeDisabled();
  await userEvent.click(retry);
  expect(await screen.findByText("The server accepted this draft. It is not published by saving.")).toBeVisible();
  expect(posted).toHaveLength(2);
  expect(posted[1]).toEqual(posted[0]);
  expect(posted[0].path).toBe("/v1/staff/assessment-drafts");
});

it("preserves the original payment lock until a status check completes", async () => {
  const order = assessmentOrderFixture();
  const openedKey = `lb:assessment:v1:opened:${sessionFixture().account.id}:${order.id}`;
  sessionStorage.setItem(openedKey, "true");
  let pending = true;
  setup(<AssessmentCheckoutPage id={order.id} />, url => {
    if (url.pathname.endsWith("/reconcile")) return jsonReply({ order }, pending ? 202 : 200);
    if (url.pathname.endsWith(order.id)) return jsonReply({ order });
  }, true);
  await userEvent.click(await screen.findByRole("button", { name: "Check payment status" }));
  expect(await screen.findByRole("alert")).toHaveTextContent("The order check is still pending");
  expect(sessionStorage.getItem(openedKey)).toBe("true");
  expect(screen.queryByText("Payment confirmed.")).not.toBeInTheDocument();
  pending = false;
  await userEvent.click(screen.getByRole("button", { name: "Check payment status" }));
  await waitFor(() => expect(sessionStorage.getItem(openedKey)).toBeNull());
  expect(screen.queryByRole("alert")).not.toBeInTheDocument();
});

it.each([
  ["held", "This order needs review."],
  ["revoked", "Access is no longer active."],
  ["paid", "Payment check still pending."],
])("shows a202 %s snapshot without confirming fresh access", async (status, heading) => {
  const order = { ...assessmentOrderFixture(), status: "paid" };
  const openedKey = `lb:assessment:v1:opened:${sessionFixture().account.id}:${order.id}`;
  sessionStorage.setItem(openedKey, "true");
  let checks = 0;
  let complete: ((response: Response) => void) | undefined;
  setup(<AssessmentCheckoutPage id={order.id} />, url => {
    if (url.pathname.endsWith("/reconcile")) {
      if (checks++ === 0) return jsonReply({ order: { ...order, status } }, 202);
      return new Promise(resolve => { complete = resolve; });
    }
    if (url.pathname.endsWith(order.id)) return jsonReply({ order });
  }, true);
  await userEvent.click(await screen.findByRole("button", { name: "Check payment status" }));
  expect(await screen.findByRole("heading", { name: heading })).toBeVisible();
  expect(screen.queryByRole("link", { name: "View my certificates" })).not.toBeInTheDocument();
  expect(sessionStorage.getItem(openedKey)).toBe("true");
  await userEvent.click(screen.getByRole("button", { name: "Check payment status" }));
  expect(screen.getByRole("heading", { name: heading })).toBeVisible();
  expect(screen.queryByRole("link", { name: "View my certificates" })).not.toBeInTheDocument();
  expect(sessionStorage.getItem(openedKey)).toBe("true");
  complete?.(jsonReply({ order: { ...order, status } }));
  await waitFor(() => expect(sessionStorage.getItem(openedKey)).toBeNull());
  if (status === "paid") expect(screen.getByRole("heading", { name: "Payment confirmed." })).toBeVisible();
});

it("denies assessment publication controls to an ordinary admin", async () => {
  const requests: string[] = [];
  setup(<AssessmentAdmin />, url => { requests.push(url.pathname); return undefined; }, true, "admin");
  expect(await screen.findByText("You do not have access to this workspace.")).toBeVisible();
  expect(screen.queryByLabelText("Draft JSON")).not.toBeInTheDocument();
  expect(requests).toEqual([]);
});
