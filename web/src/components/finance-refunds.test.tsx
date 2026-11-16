// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, expect, it, vi } from "vitest";
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import { OwnedRefunds, StaffRefunds } from "./finance-refunds";
import { SessionProvider } from "./session-provider";
import { createSessionController } from "@/lib/session";
import { createApiClient } from "@/lib/api";
import { sessionFixture, jsonReply } from "../../tests/session-fixture";
import {
  financeIds as ids,
  refundFixture,
  refundViewFixture,
  financeCapabilities,
} from "../../tests/finance-fixture";
import type { Role } from "@/lib/identity-contract";
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});
function setup(
  role: Role,
  handler?: (url: URL, init: RequestInit) => Response | Promise<Response>,
) {
  vi.stubGlobal("fetch", async (url: URL, init: RequestInit) => {
    if (url.pathname === "/v1/me") return jsonReply(sessionFixture(role));
    if (url.pathname === "/v1/capabilities")
      return jsonReply(financeCapabilities);
    const handled = handler?.(url, init);
    if (handled) return handled;
    if (url.pathname === `/v1/refunds/${ids.refund}`)
      return jsonReply({ refund: refundFixture() });
    if (url.pathname.endsWith("/refunds"))
      return jsonReply(refundViewFixture());
    return jsonReply({ code: "unavailable", message: "Test boundary" }, 503);
  });
  const controller = createSessionController({
    client: createApiClient("http://127.0.0.1:8080"),
  });
  return (child: React.ReactNode) =>
    render(<SessionProvider controller={controller}>{child}</SessionProvider>);
}
it("keeps an owned request lost response held after ordinary reload and never posts twice", async () => {
  let posts = 0;
  const wrap = setup("student", (_url, init) => {
    if (init.method === "POST") {
      posts++;
      throw new TypeError("lost");
    }
    return undefined as never;
  });
  wrap(<OwnedRefunds orderId={ids.order} />);
  fireEvent.change(await screen.findByLabelText("Refund request reason"), {
    target: { value: "Please review" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Send refund request" }));
  expect(
    await screen.findByText(/Request outcome is unconfirmed/),
  ).toBeVisible();
  fireEvent.click(
    screen.getByRole("button", { name: "Reload refund records" }),
  );
  await waitFor(() =>
    expect(
      screen.getByRole("button", { name: "Send refund request" }),
    ).toBeDisabled(),
  );
  expect(posts).toBe(1);
});
it("shows no decision controls to admin even when the object actions are true", async () => {
  setup("admin")(<StaffRefunds id={ids.refund} />);
  expect(
    await screen.findByText("Controlled purchased policy snapshot."),
  ).toBeVisible();
  expect(
    screen.queryByRole("button", { name: "Approve refund" }),
  ).not.toBeInTheDocument();
});
it("requires explicit access treatment and revoke for the full remaining refund", async () => {
  let posts = 0;
  setup("super_admin", (_url, init) => {
    if (init.method === "POST") {
      posts++;
      return jsonReply(
        {
          operation_id: new Headers(init.headers).get("Idempotency-Key"),
          status: "pending",
          resource_kind: "refund",
          resource_id: ids.refund,
          error_code: null,
        },
        202,
      );
    }
    return undefined as never;
  })(<StaffRefunds id={ids.refund} />);
  fireEvent.change(await screen.findByLabelText("Approval amount (INR)"), {
    target: { value: "100.00" },
  });
  fireEvent.change(screen.getByLabelText("Decision reason"), {
    target: { value: "Reviewed purchase" },
  });
  expect(screen.getByLabelText("Access treatment")).toHaveValue("");
  fireEvent.click(screen.getByRole("button", { name: "Approve refund" }));
  await waitFor(() => expect(posts).toBe(0));
  fireEvent.change(screen.getByLabelText("Access treatment"), {
    target: { value: "retain" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Approve refund" }));
  expect(
    await screen.findByText(/full remaining refund requires revoke/i),
  ).toBeVisible();
  expect(posts).toBe(0);
  fireEvent.change(screen.getByLabelText("Access treatment"), {
    target: { value: "revoke" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Approve refund" }));
  await waitFor(() => expect(posts).toBe(1));
  expect(
    await screen.findByText(/Request outcome is unconfirmed/),
  ).toBeVisible();
  expect(screen.getByText("unchanged")).toBeVisible();
});
it("recovers current request outside the returned history page without offering another request", async () => {
  setup("student", (url) =>
    url.pathname.endsWith("/refunds")
      ? jsonReply({
          ...refundViewFixture(),
          current_request_id: ids.refund,
          allowed_actions: { request: false },
        })
      : (undefined as never),
  )(<OwnedRefunds orderId={ids.order} />);
  expect(await screen.findByText("Controlled refund request")).toBeVisible();
  expect(
    screen.queryByRole("button", { name: "Send refund request" }),
  ).not.toBeInTheDocument();
});
