// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, expect, it, vi } from "vitest";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import { SessionProvider } from "../session-provider";
import { AttemptRunner, AssessmentAttemptPage } from "./attempt";
import { AssessmentOfferPage } from "./offer";
import { AssessmentResultPage } from "./result";
import { AssessmentCheckoutPage } from "./checkout";
import { AssessmentCertificatesPage } from "./certificates";
import { AssessmentAdmin } from "./admin";
import { assessmentAttemptFixture, assessmentChoiceFixture, assessmentIds, assessmentOfferFixture, assessmentOrderFixture, assessmentEntitlementFixture } from "../../../tests/assessment-fixture";
import { jsonReply, sessionFixture } from "../../../tests/session-fixture";

const navigation = vi.hoisted(() => ({ push: vi.fn(), replace: vi.fn() }));
vi.mock("next/navigation", () => ({ useRouter: () => navigation, usePathname: () => "/" }));
afterEach(() => { cleanup(); sessionStorage.clear(); vi.unstubAllGlobals(); vi.unstubAllEnvs(); vi.clearAllMocks(); });
function setup(children: React.ReactNode, handle: (url: URL, init: RequestInit) => Response | Promise<Response> | undefined, signedIn = false, role: "student" | "super_admin" | "admin" = "student") {
  vi.stubGlobal("fetch", async (url: URL, init: RequestInit) => {
    if (url.pathname === "/v1/me") return signedIn ? jsonReply(sessionFixture(role)) : jsonReply({ code: "unauthorized", message: "Signed out" }, 401);
    if (url.pathname === "/v1/capabilities") return jsonReply({ authentication: false, staff: false, staff_catalogue: false, instructor_catalogue: false, checkout: false, callbacks: false });
    const response = handle(url, init);
    if (response !== undefined) return response;
    if (url.pathname.endsWith("/resources")) return jsonReply({ resources: [] });
    if (url.pathname.endsWith("/invoices")) return jsonReply({ invoices: [] });
    if (url.pathname === `/v1/assessment-orders/${assessmentIds.order}/refund`) return jsonReply({ refund: { order_id: assessmentIds.order, state: "none", eligible: false, reason: "not_paid" } });
    if (url.pathname.startsWith("/v1/me/assessment-offers/")) return jsonReply({ code: "assessment_access_denied", message: "No active paid version" }, 403);
    return jsonReply({ code: "not_found", message: "Unit route unavailable" }, 404);
  });
  const controller = createSessionController({ client: createApiClient("http://localhost:8080") });
  render(<SessionProvider controller={controller}>{children}</SessionProvider>);
  return controller;
}
it("keeps a large question map accessible without saving answers when navigating", async () => {
  const attempt = assessmentAttemptFixture();
  attempt.questions = Array.from({ length: 15 }, (_, index) => ({ ...attempt.questions[0], id: `q${index + 1}`, prompt: `Practice question ${index + 1}` }));
  const mutations: string[] = [];
  setup(<AttemptRunner initial={{ attempt, receivedAt: performance.now() }} />, (_url, init) => { if (init.method && init.method !== "GET") mutations.push(init.method); return undefined; });
  const disclosure = screen.getByText("Jump to a question");
  expect(disclosure.closest("details")).not.toHaveAttribute("open");
  await userEvent.click(disclosure);
  expect(disclosure.closest("details")).toHaveAttribute("open");
  await userEvent.click(screen.getByRole("button", { name: "Question 15, unanswered" }));
  expect(screen.getByRole("heading", { name: "Practice question 15" })).toBeVisible();
  expect(screen.getByText("0 of 15 answers saved")).toBeVisible();
  expect(mutations).toEqual([]);
});
it("serializes answer saves and reloads the authoritative state after a lost save response", async () => {
  const attempt = assessmentAttemptFixture();
  const saves: unknown[] = [];
  let failSave: ((reason: Error) => void) | undefined;
  const controller = setup(<AttemptRunner initial={{ attempt, receivedAt: performance.now() }} />, (url, init) => {
    if (url.pathname.endsWith("/answers")) { saves.push(JSON.parse(String(init.body))); return new Promise((_resolve, reject) => { failSave = reject; }); }
    if (url.pathname.endsWith(attempt.id)) return jsonReply({ attempt: { ...attempt, revision: 2, answers: [{ question_id: "q1", option_id: "a" }] } });
  }, true);
  await controller.bootstrap();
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
    if (url.pathname.endsWith("/choices")) return jsonReply({ choices: [assessmentChoiceFixture()] });
    if (url.pathname === "/v1/me/assessment-entitlements") return jsonReply({ entitlements: [assessmentEntitlementFixture()] });
    if (url.pathname === "/v1/me/assessment-orders") return jsonReply({ orders: [{ ...assessmentOrderFixture(), status: "paid", payment_state: "paid" }] });
    if (url.pathname === "/v1/assessment-attempts") {
      posted.push({ body: String(init.body), key: new Headers(init.headers).get("Idempotency-Key") });
      if (posted.length === 1) return Promise.reject(new Error("Lost response"));
      return jsonReply({ attempt: assessmentAttemptFixture() });
    }
  }, true);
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

it("opens an owned withdrawn version using private metadata without a public offer lookup", async () => {
  const publicOffer = vi.fn();
  setup(<AssessmentOfferPage id={assessmentIds.offer} />, (url) => {
    if (url.pathname === `/v1/me/assessment-offers/${assessmentIds.offer}`) return jsonReply({ offer: assessmentOfferFixture() });
    if (url.pathname === `/v1/assessment-offers/${assessmentIds.offer}`) { publicOffer(); return jsonReply({ code: "not_found", message: "Withdrawn" }, 404); }
    if (url.pathname.endsWith("/choices")) return jsonReply({ choices: [] });
    if (url.pathname === "/v1/me/assessment-entitlements") return jsonReply({ entitlements: [assessmentEntitlementFixture()] });
    if (url.pathname === "/v1/me/assessment-orders") return jsonReply({ orders: [{ ...assessmentOrderFixture(), status: "paid", payment_state: "paid" }] });
  }, true);
  expect(await screen.findByRole("button", { name: "Start assessment" })).toBeEnabled();
  expect(publicOffer).not.toHaveBeenCalled();
});

it("closes the start form after a confirmed attempt limit without retrying a rejected start", async () => {
  const starts = vi.fn();
  setup(<AssessmentOfferPage id={assessmentIds.offer} />, (url) => {
    if (url.pathname === `/v1/me/assessment-offers/${assessmentIds.offer}`) return jsonReply({ offer: assessmentOfferFixture() });
    if (url.pathname.endsWith("/choices")) return jsonReply({ choices: [] });
    if (url.pathname === "/v1/me/assessment-entitlements") return jsonReply({ entitlements: [assessmentEntitlementFixture()] });
    if (url.pathname === "/v1/me/assessment-orders") return jsonReply({ orders: [{ ...assessmentOrderFixture(), status: "paid", payment_state: "paid" }] });
    if (url.pathname === "/v1/assessment-attempts") { starts(); return jsonReply({ code: "attempt_limit", message: "Included attempts used" }, 409); }
  }, true);
  await userEvent.type(await screen.findByLabelText("Your full name"), "Practice Learner");
  await userEvent.click(screen.getByRole("button", { name: "Start assessment" }));
  expect(await screen.findByRole("heading", { name: "Your included attempts are used." })).toBeVisible();
  expect(screen.queryByText(/Start only when you are ready/)).not.toBeInTheDocument();
  expect(screen.queryByRole("button", { name: /Recover my attempt|Start assessment/ })).not.toBeInTheDocument();
  expect(starts).toHaveBeenCalledTimes(1);
  expect(sessionStorage.getItem(`lb:assessment:v1:start-account:${sessionFixture().account.id}:${assessmentIds.offer}`)).toBeNull();
});

it("does not fall back to public metadata when the private paid lookup is unavailable", async () => {
  const publicOffer = vi.fn();
  setup(<AssessmentOfferPage id={assessmentIds.offer} />, url => {
    if (url.pathname === `/v1/me/assessment-offers/${assessmentIds.offer}`) return jsonReply({ code: "dependency_unavailable", message: "Unavailable" }, 503);
    if (url.pathname === `/v1/assessment-offers/${assessmentIds.offer}`) { publicOffer(); return jsonReply({ offer: assessmentOfferFixture() }); }
  }, true);
  await screen.findByRole("button", { name: "Try again" });
  expect(publicOffer).not.toHaveBeenCalled();
  expect(screen.queryByRole("button", { name: "Start assessment" })).not.toBeInTheDocument();
});

it("offers sign-in for a withdrawn link without exposing private metadata", async () => {
  const privateOffer = vi.fn();
  setup(<AssessmentOfferPage id={assessmentIds.offer} />, url => {
    if (url.pathname.startsWith("/v1/me/assessment-offers/")) privateOffer();
    if (url.pathname === `/v1/assessment-offers/${assessmentIds.offer}`) return jsonReply({ code: "not_found", message: "Withdrawn" }, 404);
  });
  expect(await screen.findByRole("heading", { name: "Your account comes first." })).toBeVisible();
  expect(privateOffer).not.toHaveBeenCalled();
  expect(screen.queryByLabelText("Your full name")).not.toBeInTheDocument();
});

it("offers the included certificate for an eligible older paid pass without a new attempt", async () => {
  const requests: string[] = [];
  setup(<AssessmentOfferPage id={assessmentIds.offer} />, (url, init) => {
    requests.push(`${init.method ?? "GET"} ${url.pathname}`);
    if (url.pathname === `/v1/me/assessment-offers/${assessmentIds.offer}`) return jsonReply({ offer: assessmentOfferFixture() });
    if (url.pathname.endsWith("/choices")) return jsonReply({ choices: [] });
    if (url.pathname === "/v1/me/assessment-entitlements") return jsonReply({ entitlements: [{ ...assessmentEntitlementFixture(), passed: true, attempt_id: null }] });
    if (url.pathname === "/v1/me/assessment-orders") return jsonReply({ orders: [{ ...assessmentOrderFixture(), status: "paid", payment_state: "paid" }] });
  }, true);
  expect(await screen.findByRole("link", { name: "View my included certificate" })).toHaveAttribute("href", "/assessments/certificates");
  expect(screen.queryByText(/Start only when you are ready/)).not.toBeInTheDocument();
  expect(screen.queryByRole("button", { name: /Start assessment|Continue to checkout/ })).not.toBeInTheDocument();
  expect(screen.queryByLabelText("Your full name")).not.toBeInTheDocument();
  expect(requests.some(request => request.includes("assessment-attempts") || request.startsWith("POST"))).toBe(false);
});

it("requests an included certificate for an eligible legacy pass without reading a guest attempt", async () => {
  vi.stubEnv("NEXT_PUBLIC_APP_PROFILE", "local");
  vi.stubEnv("NEXT_PUBLIC_PLATFORM_URL", "http://localhost:3000");
  const requests: string[] = [];
  const certificate = { id: "88888888-8888-4888-8888-888888888888", offer_id: assessmentIds.offer, title: "Disposable assessment", name: "Practice Learner", issued_at: "2026-12-01T12:00:00Z", status: "valid", verification_path: "/assessments/verify/88888888-8888-4888-8888-888888888888" };
  let issued = false;
  setup(<AssessmentCertificatesPage />, (url, init) => {
    requests.push(`${init.method ?? "GET"} ${url.pathname}`);
    if (url.pathname === "/v1/me/assessment-entitlements") return jsonReply({ entitlements: [{ ...assessmentEntitlementFixture(), passed: true, attempt_id: null, certificate_id: issued ? certificate.id : null }] });
    if (url.pathname === "/v1/me/assessment-certificates") return jsonReply({ certificates: issued ? [certificate] : [] });
    if (url.pathname === `/v1/assessment-offers/${assessmentIds.offer}/certificate`) { issued = true; return jsonReply({ certificate }); }
  }, true);
  await userEvent.click(await screen.findByRole("button", { name: "Request certificate" }));
  expect(await screen.findByRole("button", { name: "Download certificate" })).toBeEnabled();
  expect(screen.queryByRole("link", { name: "Take assessment" })).not.toBeInTheDocument();
  expect(requests.filter(request => request.startsWith("POST"))).toEqual([`POST /v1/assessment-offers/${assessmentIds.offer}/certificate`]);
  expect(requests.some(request => request.includes("assessment-attempts") || request.includes("assessment-orders"))).toBe(false);
});

it("locks an expired attempt and waits for the server result without scoring locally", async () => {
  const original = assessmentAttemptFixture();
  const attempt = { ...original, server_now: original.deadline_at };
  const methods: string[] = [];
  let finish: ((value: Response) => void) | undefined;
  const controller = setup(<AttemptRunner initial={{ attempt, receivedAt: performance.now() }} />, (url, init) => {
    if (url.pathname.endsWith(attempt.id)) {
      methods.push(init.method ?? "GET");
      return new Promise(resolve => { finish = resolve; });
    }
  }, true);
  await controller.bootstrap();
  expect(screen.getByRole("radio", { name: /Triangle/ })).toBeDisabled();
  await waitFor(() => expect(methods).toEqual(["GET"]), { timeout: 2500 });
  expect(navigation.replace).not.toHaveBeenCalled();
  finish?.(jsonReply({ attempt: { ...attempt, revision: 2, status: "timed_out", result: { score: 0, total: 2, passed: false } } }));
  await waitFor(() => expect(navigation.replace).toHaveBeenCalledWith(`/assessments/attempts/${attempt.id}/result`));
  expect(methods).toEqual(["GET"]);
});
it("shows an included certificate after passing without binding or another purchase", async () => {
  const attempt = { ...assessmentAttemptFixture(), status: "submitted", result: { score: 2, total: 2, passed: true } };
  const requests: string[] = [];
  setup(<AssessmentResultPage id={assessmentIds.attempt} />, (url, init) => {
    requests.push(`${init.method ?? "GET"} ${url.pathname}`);
    if (url.pathname.endsWith(assessmentIds.attempt)) return jsonReply({ attempt });
  }, true);
  expect(await screen.findByRole("link", { name: "View my included certificate" })).toHaveAttribute("href", "/assessments/certificates");
  expect(screen.queryByRole("button", { name: /checkout|Connect result/ })).not.toBeInTheDocument();
  expect(screen.queryByRole("radio")).not.toBeInTheDocument();
  expect(requests).toEqual([`GET /v1/assessment-attempts/${attempt.id}`]);
});

it("requires a purchase choice and terms before an assessment, then preserves an uncertain order", async () => {
  const posted: { body: string; key: string | null }[] = [];
  setup(<AssessmentOfferPage id={assessmentIds.offer} />, (url, init) => {
    if (url.pathname === `/v1/assessment-offers/${assessmentIds.offer}`) return jsonReply({ offer: assessmentOfferFixture() });
    if (url.pathname.endsWith("/choices")) return jsonReply({ choices: [assessmentChoiceFixture()] });
    if (url.pathname === "/v1/me/assessment-entitlements") return jsonReply({ entitlements: [] });
    if (url.pathname === "/v1/me/assessment-orders") return jsonReply({ orders: [] });
    if (url.pathname === "/v1/assessment-orders") {
      posted.push({ body: String(init.body), key: new Headers(init.headers).get("Idempotency-Key") });
      if (posted.length === 1) return Promise.reject(new Error("Lost order response"));
      return jsonReply({ order: { ...assessmentOrderFixture(), id: posted[0].key } }, 202);
    }
  }, true);
  const option = await screen.findByRole("radio");
  expect(screen.getByRole("link", { name: "refund policy" })).toHaveAttribute("href", "/assessments/policies#refunds");
  expect(option).not.toBeChecked();
  expect(screen.queryByRole("button", { name: "Start assessment" })).not.toBeInTheDocument();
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
  expect(JSON.parse(posted[0].body)).toEqual({ choice_id: assessmentIds.choice, accept_terms: true });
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

it.each([false, true])("recovers a saved checkout with its original request body and key (legacy=%s)", async legacy => {
  const order = assessmentOrderFixture();
  const request = { key: legacy ? order.id : assessmentIds.second, input: { choice_id: order.choice.id, ...(legacy ? { attempt_id: assessmentIds.attempt } : {}), accept_terms: true } };
  const storageKey = `lb:assessment:v1:order:${sessionFixture().account.id}:${order.id}`;
  sessionStorage.setItem(storageKey, JSON.stringify(request));
  const posted: { body: unknown; key: string | null }[] = [];
  setup(<AssessmentCheckoutPage id={order.id} />, (url, init) => {
    if (url.pathname === "/v1/assessment-orders" && init.method === "POST") {
      posted.push({ body: JSON.parse(String(init.body)), key: new Headers(init.headers).get("Idempotency-Key") });
      if (posted.length === 1) return Promise.reject(new Error("Lost recovery response"));
      return jsonReply({ order });
    }
    if (url.pathname.endsWith(order.id)) return jsonReply({ order: { ...order, checkout: null } });
  }, true);
  await userEvent.click(await screen.findByRole("button", { name: "Recover original request" }));
  await screen.findByRole("alert");
  expect(JSON.parse(sessionStorage.getItem(storageKey)!)).toEqual(request);
  const retry = screen.getByRole("button", { name: "Recover original request" });
  await waitFor(() => expect(retry).toBeEnabled());
  await userEvent.click(retry);
  expect(await screen.findByText("The original order request was checked. No new checkout request was created.")).toBeVisible();
  expect(posted).toEqual([{ body: request.input, key: request.key }, { body: request.input, key: request.key }]);
  expect(JSON.parse(sessionStorage.getItem(storageKey)!)).toEqual(request);
});

it.each(["choice", "key", "attempt", "unknown", "account"])("does not replay saved checkout data with a different or invalid %s", async field => {
  const order = assessmentOrderFixture();
  const request = { key: field === "key" ? assessmentIds.second : order.id, input: {
    choice_id: field === "choice" ? assessmentIds.second : order.choice.id,
    attempt_id: field === "attempt" ? "invalid" : assessmentIds.attempt, accept_terms: true,
    ...(field === "unknown" ? { total_paise: 1 } : {}),
  } };
  const account = field === "account" ? assessmentIds.second : sessionFixture().account.id;
  sessionStorage.setItem(`lb:assessment:v1:order:${account}:${order.id}`, JSON.stringify(request));
  const posted = vi.fn();
  setup(<AssessmentCheckoutPage id={order.id} />, (url, init) => {
    if (init.method === "POST") { posted(); return jsonReply({ order }); }
    if (url.pathname.endsWith(order.id)) return jsonReply({ order: { ...order, checkout: null } });
  }, true);
  await screen.findByRole("button", { name: "Check payment status" });
  if (field !== "account") await screen.findByRole("alert");
  expect(screen.queryByRole("button", { name: "Recover original request" })).not.toBeInTheDocument();
  expect(posted).not.toHaveBeenCalled();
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
  const order = { ...assessmentOrderFixture(), status: "paid", payment_state: "paid" };
  const openedKey = `lb:assessment:v1:opened:${sessionFixture().account.id}:${order.id}`;
  sessionStorage.setItem(openedKey, "true");
  let checks = 0;
  let complete: ((response: Response) => void) | undefined;
  setup(<AssessmentCheckoutPage id={order.id} />, url => {
    if (url.pathname.endsWith("/reconcile")) {
      if (checks++ === 0) return jsonReply({ order: { ...order, status, payment_state: status } }, 202);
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
  complete?.(jsonReply({ order: { ...order, status, payment_state: status } }));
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

it.each(["attempt", "result"])("does not request private %s content while signed out", async page => {
  const requested: string[] = [];
  setup(page === "attempt" ? <AssessmentAttemptPage id={assessmentIds.attempt} /> : <AssessmentResultPage id={assessmentIds.attempt} />, url => { requested.push(url.pathname); return undefined; });
  const login = await screen.findByRole("link", { name: "Account access" });
  const destination = `/assessments/attempts/${assessmentIds.attempt}${page === "result" ? "/result" : ""}`;
  expect(login).toHaveAttribute("href", `/login?return_to=${encodeURIComponent(destination)}`);
  expect(screen.queryByText("Choose a shape.")).not.toBeInTheDocument();
  expect(requested).toEqual([]);
});

it("shows no questions when a direct attempt request has no paid access", async () => {
  setup(<AssessmentAttemptPage id={assessmentIds.attempt} />, url => {
    if (url.pathname.endsWith(assessmentIds.attempt)) return jsonReply({ code: "assessment_access_denied", message: "Purchase required" }, 403);
  }, true);
  expect(await screen.findByRole("alert")).toHaveTextContent("active purchased access");
  expect(screen.queryByText("Choose a shape.")).not.toBeInTheDocument();
  expect(screen.queryByRole("radio")).not.toBeInTheDocument();
});

it("removes questions when access is denied during an answer save", async () => {
  const attempt = assessmentAttemptFixture();
  const controller = setup(<AttemptRunner initial={{ attempt, receivedAt: performance.now() }} />, url => {
    if (url.pathname.endsWith("/answers")) return jsonReply({ code: "assessment_access_denied", message: "Purchase refunded" }, 403);
  }, true);
  await controller.bootstrap();
  await userEvent.click(screen.getByRole("radio", { name: /Triangle/ }));
  expect(await screen.findByRole("alert")).toHaveTextContent("active purchased access");
  expect(screen.queryByText("Choose a shape.")).not.toBeInTheDocument();
  expect(screen.queryByRole("radio")).not.toBeInTheDocument();
  expect(screen.getByRole("link", { name: "Review assessment access" })).toHaveAttribute("href", `/assessments/${assessmentIds.offer}`);
});

it.each(["pending", "processing", "failed", "expired", "held", "revoked", "refunded"])("routes an existing %s purchase to its order without exposing Start or a duplicate checkout", async state => {
  setup(<AssessmentOfferPage id={assessmentIds.offer} />, url => {
    if (url.pathname === `/v1/assessment-offers/${assessmentIds.offer}`) return jsonReply({ offer: assessmentOfferFixture() });
    if (url.pathname.endsWith("/choices")) return jsonReply({ choices: [assessmentChoiceFixture()] });
    if (url.pathname === "/v1/me/assessment-entitlements") return jsonReply({ entitlements: [{ ...assessmentEntitlementFixture(), state }] });
    if (url.pathname === "/v1/me/assessment-orders") return jsonReply({ orders: [] });
  }, true);
  expect(await screen.findByRole("link", { name: "View existing order" })).toHaveAttribute("href", `/assessments/checkout/${assessmentIds.order}`);
  expect(screen.queryByRole("button", { name: "Start assessment" })).not.toBeInTheDocument();
  expect(screen.queryByRole("button", { name: "Continue to checkout" })).not.toBeInTheDocument();
});

it("resumes a purchased attempt from the server account record after storage is empty", async () => {
  setup(<AssessmentOfferPage id={assessmentIds.offer} />, url => {
    if (url.pathname === `/v1/assessment-offers/${assessmentIds.offer}`) return jsonReply({ offer: assessmentOfferFixture() });
    if (url.pathname.endsWith("/choices")) return jsonReply({ choices: [assessmentChoiceFixture()] });
    if (url.pathname === "/v1/me/assessment-entitlements") return jsonReply({ entitlements: [{ ...assessmentEntitlementFixture(), attempt_id: assessmentIds.attempt }] });
    if (url.pathname === "/v1/me/assessment-orders") return jsonReply({ orders: [] });
    if (url.pathname.endsWith(assessmentIds.attempt)) return jsonReply({ attempt: assessmentAttemptFixture() });
  }, true);
  expect(await screen.findByRole("link", { name: "Resume or view result" })).toHaveAttribute("href", `/assessments/attempts/${assessmentIds.attempt}`);
  expect(sessionStorage.length).toBe(0);
  expect(screen.queryByRole("button", { name: "Start another allowed attempt" })).not.toBeInTheDocument();
});

it.each([
  ["failed", "pending", "Payment was not completed."],
  ["processing", "pending", "Payment is still processing."],
  ["expired", "pending", "The payment window has ended."],
  ["refunded", "revoked", "Payment refunded. Access closed."],
])("shows the confirmed %s payment state without an assessment access link", async (payment_state, status, heading) => {
  setup(<AssessmentCheckoutPage id={assessmentIds.order} />, url => {
    if (url.pathname.endsWith(assessmentIds.order)) return jsonReply({ order: { ...assessmentOrderFixture(), status, payment_state } });
  }, true);
  expect(await screen.findByRole("heading", { name: heading })).toBeVisible();
  expect(screen.queryByRole("link", { name: /ASSESSMENT ACCESS/ })).not.toBeInTheDocument();
});

it("keeps an unfinished order recoverable without redirecting after the learner leaves its page", async () => {
  let finish: ((response: Response) => void) | undefined;
  let key = "";
  function Host() {
    const [showOffer, setShowOffer] = useState(true);
    return <><button onClick={() => setShowOffer(false)}>Leave offer</button>{showOffer ? <AssessmentOfferPage id={assessmentIds.offer} /> : <p>Another account page</p>}</>;
  }
  setup(<Host />, (url, init) => {
    if (url.pathname === `/v1/assessment-offers/${assessmentIds.offer}`) return jsonReply({ offer: assessmentOfferFixture() });
    if (url.pathname.endsWith("/choices")) return jsonReply({ choices: [assessmentChoiceFixture()] });
    if (url.pathname === "/v1/me/assessment-entitlements") return jsonReply({ entitlements: [] });
    if (url.pathname === "/v1/me/assessment-orders") return jsonReply({ orders: [] });
    if (url.pathname === "/v1/assessment-orders") {
      key = new Headers(init.headers).get("Idempotency-Key") ?? "";
      return new Promise(resolve => { finish = resolve; });
    }
  }, true);
  await userEvent.click(await screen.findByRole("radio"));
  await userEvent.click(screen.getByRole("checkbox"));
  await userEvent.click(screen.getByRole("button", { name: "Continue to checkout" }));
  await waitFor(() => expect(finish).toBeDefined());
  await userEvent.click(screen.getByRole("button", { name: "Leave offer" }));
  await act(async () => { finish?.(jsonReply({ order: { ...assessmentOrderFixture(), id: key } })); });
  expect(screen.getByText("Another account page")).toBeVisible();
  expect(navigation.push).not.toHaveBeenCalled();
  const stored = sessionStorage.getItem(`lb:assessment:v1:purchase-access:${sessionFixture().account.id}:${assessmentIds.offer}`);
  expect(JSON.parse(stored ?? "{}")).toEqual({ key, input: { choice_id: assessmentIds.choice, accept_terms: true } });
});
