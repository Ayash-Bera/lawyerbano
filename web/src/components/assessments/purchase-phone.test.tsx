// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vitest";
import { createApiClient } from "@/lib/api";
import { createSessionController } from "@/lib/session";
import { SessionProvider } from "../session-provider";
import { PurchaseChoices } from "./purchase";
import { assessmentChoiceFixture, assessmentIds, assessmentOfferFixture, assessmentOrderFixture } from "../../../tests/assessment-fixture";
import { jsonReply, sessionFixture } from "../../../tests/session-fixture";

const navigation = vi.hoisted(() => ({ push: vi.fn() }));
vi.mock("next/navigation", () => ({ useRouter: () => navigation, usePathname: () => "/assessments/offers/unit-offer" }));
afterEach(() => { cleanup(); sessionStorage.clear(); vi.unstubAllGlobals(); vi.clearAllMocks(); });
const storageKey = `lb:assessment:v1:purchase-access:${sessionFixture().account.id}:${assessmentIds.offer}`;
type Posted = { body: unknown; key: string | null };
function mount(phone: string, purchase: (sent: Posted) => Response | Promise<Response>) {
  const me = sessionFixture();
  me.account.phone = phone;
  vi.stubGlobal("fetch", async (url: URL, init: RequestInit) => {
    if (url.pathname === "/v1/me") return jsonReply(me);
    if (url.pathname === "/v1/assessment-orders") return purchase({ body: JSON.parse(String(init.body)), key: new Headers(init.headers).get("Idempotency-Key") });
    return jsonReply({ code: "not_found", message: "Unit route unavailable" }, 404);
  });
  const controller = createSessionController({ client: createApiClient("http://localhost:8080") });
  render(<SessionProvider controller={controller}><PurchaseChoices offer={assessmentOfferFixture()} choices={[assessmentChoiceFixture()]} refreshAccess={vi.fn()} /></SessionProvider>);
}
async function select() {
  await userEvent.click(await screen.findByRole("radio"));
  await userEvent.click(screen.getByRole("checkbox"));
}

it.each(["+919876543210", "9876543210"])("uses the current account profile without inventing or resending a phone: %s", async phone => {
  const posted: Posted[] = [];
  mount(phone, sent => { posted.push(sent); return jsonReply({ order: assessmentOrderFixture() }); });
  await select();
  expect(screen.queryByLabelText("Mobile number for payment")).not.toBeInTheDocument();
  await userEvent.click(screen.getByRole("button", { name: "Continue to checkout" }));
  await waitFor(() => expect(navigation.push).toHaveBeenCalled());
  expect(posted[0].body).toEqual({ choice_id: assessmentIds.choice, accept_terms: true });
});

it("requires a real valid mobile input when the profile phone cannot be used and preserves it on lost response", async () => {
  const posted: Posted[] = [];
  const purchase = (sent: Posted) => {
    posted.push(sent);
    return posted.length === 1 ? Promise.reject(new Error("Response lost")) : Promise.resolve(jsonReply({ order: assessmentOrderFixture() }));
  };
  mount("+12025550123", purchase);
  await select();
  const button = screen.getByRole("button", { name: "Continue to checkout" });
  expect(button).toBeDisabled();
  const input = screen.getByLabelText("Mobile number for payment");
  expect(input).toHaveValue("");
  await userEvent.type(input, "1234567890");
  expect(button).toBeDisabled();
  await userEvent.clear(input);
  await userEvent.type(input, "9876543210");
  await userEvent.click(button);
  await screen.findByRole("button", { name: "Recover existing checkout" });
  expect(screen.getByLabelText("Mobile number for payment")).toBeDisabled();
  const saved = JSON.parse(sessionStorage.getItem(storageKey)!);
  expect(saved.input).toEqual({ choice_id: assessmentIds.choice, accept_terms: true, customer_phone: "9876543210" });
  cleanup();
  mount("+919123456789", purchase);
  expect(await screen.findByLabelText("Mobile number for payment")).toHaveValue("9876543210");
  await userEvent.click(screen.getByRole("button", { name: "Recover existing checkout" }));
  await waitFor(() => expect(navigation.push).toHaveBeenCalled());
  expect(posted).toEqual([{ body: saved.input, key: saved.key }, { body: saved.input, key: saved.key }]);
});

it("replays an old no-phone request unchanged even when today's profile phone is invalid", async () => {
  const saved = { key: assessmentIds.order, input: { choice_id: assessmentIds.choice, accept_terms: true } };
  sessionStorage.setItem(storageKey, JSON.stringify(saved));
  const posted: Posted[] = [];
  mount("", sent => { posted.push(sent); return jsonReply({ order: assessmentOrderFixture() }); });
  await userEvent.click(await screen.findByRole("button", { name: "Recover existing checkout" }));
  await waitFor(() => expect(navigation.push).toHaveBeenCalled());
  expect(posted).toEqual([{ body: saved.input, key: saved.key }]);
  expect(screen.queryByLabelText("Mobile number for payment")).not.toBeInTheDocument();
});
