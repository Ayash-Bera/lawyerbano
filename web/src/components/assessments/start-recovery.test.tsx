// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, expect, it, vi } from "vitest";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import { SessionProvider } from "../session-provider";
import { AssessmentOfferPage } from "./offer";
import { assessmentAttemptFixture, assessmentChoiceFixture, assessmentEntitlementFixture, assessmentIds, assessmentOfferFixture, assessmentOrderFixture } from "../../../tests/assessment-fixture";
import { jsonReply, sessionFixture } from "../../../tests/session-fixture";

const navigation = vi.hoisted(() => ({ push: vi.fn(), replace: vi.fn() }));
vi.mock("next/navigation", () => ({ useRouter: () => navigation, usePathname: () => "/" }));
afterEach(() => { cleanup(); sessionStorage.clear(); vi.unstubAllGlobals(); vi.restoreAllMocks(); vi.clearAllMocks(); });
const saved = { key: assessmentIds.attempt, input: { offer_id: assessmentIds.offer, name: "Practice Learner", profile: "Law student" } };
const storageKey = (account = sessionFixture().account.id) => `lb:assessment:v1:start-account:${account}:${assessmentIds.offer}`;
type StartRequest = { body: unknown; key: string | null };

function mount(start: (request: StartRequest) => Response | Promise<Response>, me = sessionFixture()) {
  vi.stubGlobal("fetch", async (url: URL, init: RequestInit) => {
    if (url.pathname === "/v1/me") return jsonReply(me);
    if (url.pathname === `/v1/me/assessment-offers/${assessmentIds.offer}`) return jsonReply({ offer: assessmentOfferFixture() });
    if (url.pathname.endsWith("/choices")) return jsonReply({ choices: [assessmentChoiceFixture()] });
    if (url.pathname === "/v1/me/assessment-entitlements") return jsonReply({ entitlements: [assessmentEntitlementFixture()] });
    if (url.pathname === "/v1/me/assessment-orders") return jsonReply({ orders: [{ ...assessmentOrderFixture(), status: "paid", payment_state: "paid" }] });
    if (url.pathname === "/v1/assessment-attempts") return start({ body: JSON.parse(String(init.body)), key: new Headers(init.headers).get("Idempotency-Key") });
    return jsonReply({ code: "not_found", message: "Unit route unavailable" }, 404);
  });
  const controller = createSessionController({ client: createApiClient("http://localhost:8080") });
  render(<SessionProvider controller={controller}><AssessmentOfferPage id={assessmentIds.offer} /></SessionProvider>);
}

it.each([
  ["operation_conflict", 409], ["dependency_unavailable", 503], ["recovery_required", 409],
  ["operation_pending", 202], ["network", 0], ["assessment_start_aborted", 503],
])("retains the original start across %s and reload", async (code, status) => {
  sessionStorage.setItem(storageKey(), JSON.stringify(saved));
  const posted: StartRequest[] = [];
  const start = (request: StartRequest) => {
    posted.push(request);
    if (!status) return Promise.reject(new Error("Lost response"));
    return jsonReply({ code, message: "Not confirmed" }, Number(status));
  };
  mount(start);
  await userEvent.click(await screen.findByRole("button", { name: "Recover my attempt" }));
  await waitFor(() => expect(screen.getByRole("button", { name: "Recover my attempt" })).toBeEnabled());
  expect(screen.getByRole("alert")).toBeVisible();
  expect(JSON.parse(sessionStorage.getItem(storageKey())!)).toEqual(saved);
  cleanup();
  mount(start);
  expect(await screen.findByLabelText("Your full name")).toHaveValue(saved.input.name);
  expect(screen.getByLabelText("Your full name")).toBeDisabled();
  expect(posted).toHaveLength(1);
  await userEvent.click(await screen.findByRole("button", { name: "Recover my attempt" }));
  await waitFor(() => expect(screen.getByRole("button", { name: "Recover my attempt" })).toBeEnabled());
  expect(posted).toEqual([{ body: saved.input, key: saved.key }, { body: saved.input, key: saved.key }]);
  expect(JSON.parse(sessionStorage.getItem(storageKey())!)).toEqual(saved);
  expect(navigation.push).not.toHaveBeenCalled();
});

it("recovers a successful start after a lost response and reload without changing its key", async () => {
  const posted: StartRequest[] = [];
  const start = (request: StartRequest) => {
    posted.push(request);
    if (posted.length === 1) return Promise.reject(new Error("Response lost after commit"));
    return jsonReply({ attempt: { ...assessmentAttemptFixture(), id: request.key } });
  };
  mount(start);
  await userEvent.type(await screen.findByLabelText("Your full name"), saved.input.name);
  await userEvent.type(screen.getByLabelText(/About you/), saved.input.profile);
  await userEvent.click(screen.getByRole("button", { name: "Start assessment" }));
  await waitFor(() => expect(screen.getByRole("button", { name: "Recover my attempt" })).toBeEnabled());
  const pending = JSON.parse(sessionStorage.getItem(storageKey())!);
  expect(pending.input).toEqual(saved.input);
  cleanup();
  mount(start);
  await userEvent.click(await screen.findByRole("button", { name: "Recover my attempt" }));
  await waitFor(() => expect(navigation.push).toHaveBeenCalledWith(`/assessments/attempts/${pending.key}`));
  expect(posted).toEqual([{ body: pending.input, key: pending.key }, { body: pending.input, key: pending.key }]);
  expect(sessionStorage.getItem(storageKey())).toBeNull();
});

it("does not read or replace another account's saved start", async () => {
  sessionStorage.setItem(storageKey("another-account"), JSON.stringify(saved));
  const posted: StartRequest[] = [];
  mount(request => { posted.push(request); return Promise.reject(new Error("Uncertain")); });
  expect(await screen.findByRole("button", { name: "Start assessment" })).toBeEnabled();
  expect(screen.getByLabelText("Your full name")).toHaveValue("");
  await userEvent.type(screen.getByLabelText("Your full name"), "Current Learner");
  await userEvent.click(screen.getByRole("button", { name: "Start assessment" }));
  await waitFor(() => expect(screen.getByRole("button", { name: "Recover my attempt" })).toBeEnabled());
  expect(posted).toHaveLength(1);
  expect(posted[0].key).not.toBe(saved.key);
  expect(JSON.parse(sessionStorage.getItem(storageKey("another-account"))!)).toEqual(saved);
});

it("releases a verified aborted start and waits for an explicit replacement after reload", async () => {
  sessionStorage.setItem(storageKey(), JSON.stringify(saved));
  const posted: StartRequest[] = [];
  const start = (request: StartRequest) => {
    posted.push(request);
    if (request.key === saved.key) return jsonReply({ code: "assessment_start_aborted", message: "No attempt was created" }, 409);
    return jsonReply({ attempt: { ...assessmentAttemptFixture(), id: request.key } });
  };
  mount(start);
  await userEvent.click(await screen.findByRole("button", { name: "Recover my attempt" }));
  expect(await screen.findByRole("button", { name: "Start assessment" })).toBeEnabled();
  expect(screen.getByText("The earlier request did not create an attempt. No attempt was used. Check your details and start when you are ready.")).toBeVisible();
  expect(screen.getByLabelText("Your full name")).toHaveValue(saved.input.name);
  expect(screen.getByLabelText(/About you/)).toHaveValue(saved.input.profile);
  expect(screen.getByLabelText("Your full name")).toBeEnabled();
  expect(sessionStorage.getItem(storageKey())).toBeNull();
  expect(posted).toEqual([{ body: saved.input, key: saved.key }]);
  expect(navigation.push).not.toHaveBeenCalled();
  cleanup();
  mount(start);
  expect(await screen.findByRole("button", { name: "Start assessment" })).toBeEnabled();
  expect(screen.queryByRole("button", { name: "Recover my attempt" })).not.toBeInTheDocument();
  expect(posted).toHaveLength(1);
  await userEvent.type(screen.getByLabelText("Your full name"), saved.input.name);
  await userEvent.type(screen.getByLabelText(/About you/), saved.input.profile);
  await userEvent.click(screen.getByRole("button", { name: "Start assessment" }));
  await waitFor(() => expect(navigation.push).toHaveBeenCalledWith(`/assessments/attempts/${posted[1].key}`));
  expect(posted[1].key).not.toBe(saved.key);
  expect(posted[1].body).toEqual(saved.input);
});

it("retains the reference when browser storage cannot remove a verified aborted start", async () => {
  sessionStorage.setItem(storageKey(), JSON.stringify(saved));
  vi.spyOn(Storage.prototype, "removeItem").mockImplementation(() => {});
  mount(() => jsonReply({ code: "assessment_start_aborted", message: "No attempt was created" }, 409));
  await userEvent.click(await screen.findByRole("button", { name: "Recover my attempt" }));
  await waitFor(() => expect(screen.getByRole("button", { name: "Recover my attempt" })).toBeEnabled());
  expect(screen.getByRole("alert")).toHaveTextContent("restore browser storage");
  expect(JSON.parse(sessionStorage.getItem(storageKey())!)).toEqual(saved);
  expect(screen.queryByRole("button", { name: "Start assessment" })).not.toBeInTheDocument();
});

it("ignores a delayed verified-abort response after leaving the original account", async () => {
  sessionStorage.setItem(storageKey(), JSON.stringify(saved));
  let finish: ((response: Response) => void) | undefined;
  mount(() => new Promise(resolve => { finish = resolve; }));
  await userEvent.click(await screen.findByRole("button", { name: "Recover my attempt" }));
  expect(screen.getByRole("button", { name: "Confirming your attempt..." })).toBeDisabled();
  cleanup();
  const other = sessionFixture();
  other.account.id = "another-account";
  const otherSaved = { ...saved, key: assessmentIds.second, input: { ...saved.input, name: "Another Learner" } };
  sessionStorage.setItem(storageKey(other.account.id), JSON.stringify(otherSaved));
  const otherStart = vi.fn();
  mount(otherStart, other);
  expect(await screen.findByLabelText("Your full name")).toHaveValue(otherSaved.input.name);
  await act(async () => finish?.(jsonReply({ code: "assessment_start_aborted", message: "No attempt was created" }, 409)));
  expect(JSON.parse(sessionStorage.getItem(storageKey())!)).toEqual(saved);
  expect(JSON.parse(sessionStorage.getItem(storageKey(other.account.id))!)).toEqual(otherSaved);
  expect(screen.getByRole("button", { name: "Recover my attempt" })).toBeEnabled();
  expect(otherStart).not.toHaveBeenCalled();
  expect(navigation.push).not.toHaveBeenCalled();
});

it("does not discard a different saved request when an earlier abort response arrives", async () => {
  sessionStorage.setItem(storageKey(), JSON.stringify(saved));
  let finish: ((response: Response) => void) | undefined;
  mount(() => new Promise(resolve => { finish = resolve; }));
  await userEvent.click(await screen.findByRole("button", { name: "Recover my attempt" }));
  const changed = { ...saved, key: assessmentIds.second };
  sessionStorage.setItem(storageKey(), JSON.stringify(changed));
  await act(async () => finish?.(jsonReply({ code: "assessment_start_aborted", message: "No attempt was created" }, 409)));
  await waitFor(() => expect(screen.getByRole("button", { name: "Recover my attempt" })).toBeEnabled());
  expect(JSON.parse(sessionStorage.getItem(storageKey())!)).toEqual(changed);
  expect(screen.getByRole("alert")).toHaveTextContent("request needs checking");
  expect(navigation.push).not.toHaveBeenCalled();
});
