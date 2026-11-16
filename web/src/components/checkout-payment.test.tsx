// @vitest-environment jsdom
import "@testing-library/jest-dom/vitest";
import { afterEach, expect, it, vi } from "vitest";
import {
  cleanup,
  act,
  fireEvent,
  render,
  screen,
  waitFor,
} from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { SessionProvider } from "./session-provider";
import { createSessionController } from "@/lib/session";
import { createApiClient } from "@/lib/api";
import { orderSchema } from "@/lib/checkout-contract";
import { OrderPaymentActions } from "./checkout-payment";
import { sessionFixture, jsonReply } from "../../tests/session-fixture";
import { checkoutIds as ids, orderFixture } from "../../tests/checkout-fixture";

vi.mock("next/script", () => ({
  default: ({
    onReady,
    onError,
  }: {
    onReady: () => void;
    onError: () => void;
  }) => (
    <div data-testid="controlled-script">
      <button onClick={onReady}>Load controlled checkout</button>
      <button onClick={onError}>Fail controlled checkout</button>
    </div>
  ),
}));
afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});
function setup(verifyFails = false) {
  const me = sessionFixture();
  me.account.id = ids.student;
  const order = orderSchema.parse(orderFixture());
  let proofPosts = 0;
  const update = vi.fn();
  vi.stubGlobal("fetch", async (url: URL, init: RequestInit) => {
    if (url.pathname === "/v1/me") return jsonReply(me);
    if (url.pathname === "/v1/capabilities")
      return jsonReply({
        authentication: true,
        checkout: true,
        purchases: true,
        callbacks: true,
      });
    if (url.pathname === `/v1/checkouts/${ids.order}`)
      return jsonReply({
        operation_id: ids.order,
        status: "confirmed",
        order_id: ids.order,
        error_code: null,
      });
    if (url.pathname.endsWith("/verify")) {
      proofPosts++;
      expect(init.method).toBe("POST");
      expect(new Headers(init.headers).get("X-CSRF-Token")).toBe("test-csrf");
      if (verifyFails) throw new TypeError("Lost response");
      return jsonReply(
        { order: { ...order, payment_status: "authorized", checkout: null } },
        202,
      );
    }
    return jsonReply({ order });
  });
  const controller = createSessionController({
    client: createApiClient("http://localhost:8080"),
  });
  render(
    <SessionProvider controller={controller}>
      <OrderPaymentActions
        order={order}
        creationConfirmed
        onOrder={update}
        onCheck={async () => {}}
      />
    </SessionProvider>,
  );
  return { update, controller, order, proofPosts: () => proofPosts };
}
it.each(["activation", "opening", "script", "constructor", "unchanged"])(
  "checks the monotonic quote deadline before script activation and opening: %s",
  async (phase) => {
    let monotonic = 0;
    vi.spyOn(performance, "now").mockImplementation(() => monotonic);
    const { controller, order } = setup();
    order.quote.expires_at = new Date(
      Date.parse(order.quote.server_now) + 1000,
    ).toISOString();
    order.checkout!.expires_at = order.quote.expires_at;
    const open = vi.fn();
    const operation = {
      operation_id: ids.order,
      status: "confirmed" as const,
      order_id: ids.order,
      error_code: null,
    };
    let release!: (value: typeof operation) => void;
    const delay = () =>
      vi.spyOn(controller.client, "checkoutOperation").mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            release = resolve;
          }),
      );
    let lookup: ReturnType<typeof delay> | undefined;
    if (phase === "activation" || phase === "unchanged") lookup = delay();
    await userEvent.click(
      await screen.findByRole("button", { name: "Open payment" }),
    );
    if (lookup) {
      await waitFor(() => expect(lookup).toHaveBeenCalled());
      await act(async () => {
        monotonic = phase === "activation" ? 1500 : 100;
        release(operation);
      });
    }
    if (phase === "activation") {
      await screen.findByText(/payment window for this quote has expired/i);
      expect(screen.queryByTestId("controlled-script")).not.toBeInTheDocument();
      expect(open).not.toHaveBeenCalled();
      return;
    }
    await screen.findByTestId("controlled-script");
    vi.stubGlobal(
      "Razorpay",
      class {
        constructor() {
          if (phase === "constructor") monotonic = 1500;
        }
        open = open;
        on() {}
        close() {}
      },
    );
    if (phase === "opening") lookup = delay();
    if (phase === "script") monotonic = 1500;
    await userEvent.click(
      screen.getByRole("button", { name: "Load controlled checkout" }),
    );
    if (phase === "opening") {
      await waitFor(() => expect(lookup).toHaveBeenCalled());
      await act(async () => {
        monotonic = 1500;
        release(operation);
      });
    }
    if (phase === "unchanged")
      await waitFor(() => expect(open).toHaveBeenCalledTimes(1));
    else {
      await screen.findByText(/payment window for this quote has expired/i);
      expect(open).not.toHaveBeenCalled();
    }
  },
);
it("loads only on explicit opening and verifies a repeated callback once without claiming admission", async () => {
  const { update, proofPosts } = setup();
  expect(screen.queryByTestId("controlled-script")).not.toBeInTheDocument();
  await userEvent.click(
    await screen.findByRole("button", { name: "Open payment" }),
  );
  let options: Record<string, unknown> | undefined;
  const open = vi.fn();
  vi.stubGlobal(
    "Razorpay",
    class {
      constructor(value: Record<string, unknown>) {
        options = value;
      }
      open = open;
      on() {}
      close() {}
    },
  );
  await userEvent.click(
    await screen.findByRole("button", { name: "Load controlled checkout" }),
  );
  await waitFor(() => expect(open).toHaveBeenCalledTimes(1));
  expect(options).toMatchObject({
    amount: 118001,
    currency: "INR",
    order_id: "order_controlled",
    retry: { enabled: false },
    config: { display: { language: "en" } },
  });
  const handler = options?.handler as (value: unknown) => void;
  const proof = {
    razorpay_order_id: "order_controlled",
    razorpay_payment_id: "pay_controlled",
    razorpay_signature: "controlled-signature",
  };
  handler(proof);
  handler(proof);
  await waitFor(() => expect(update).toHaveBeenCalledTimes(1));
  expect(proofPosts()).toBe(1);
  expect(update.mock.calls[0][0].enrollment_state).toBeNull();
  expect(await screen.findByText(/Verification is pending/)).toBeVisible();
});
it("retains recovery after a script error without requesting verification", async () => {
  const { proofPosts } = setup();
  await userEvent.click(
    await screen.findByRole("button", { name: "Open payment" }),
  );
  await userEvent.click(
    await screen.findByRole("button", { name: "Fail controlled checkout" }),
  );
  expect(
    await screen.findByText(/Payment window could not be loaded/),
  ).toBeVisible();
  expect(proofPosts()).toBe(0);
});
it("does not repeat ambiguous verification or let dismissal declare failure", async () => {
  const { proofPosts } = setup(true);
  await userEvent.click(
    await screen.findByRole("button", { name: "Open payment" }),
  );
  let options: Record<string, unknown> | undefined;
  vi.stubGlobal(
    "Razorpay",
    class {
      constructor(value: Record<string, unknown>) {
        options = value;
      }
      open() {}
      on() {}
      close() {}
    },
  );
  await userEvent.click(
    await screen.findByRole("button", { name: "Load controlled checkout" }),
  );
  await waitFor(() => expect(options).toBeDefined());
  const proof = {
    razorpay_order_id: "order_controlled",
    razorpay_payment_id: "pay_controlled",
    razorpay_signature: "controlled-signature",
  };
  const handler = options?.handler as (value: unknown) => void;
  handler(proof);
  await waitFor(() => expect(proofPosts()).toBe(1));
  handler(proof);
  const dismiss = (options?.modal as { ondismiss: () => void }).ondismiss;
  dismiss();
  await screen.findByText(/Closing payment does not confirm its outcome/);
  expect(proofPosts()).toBe(1);
  expect(screen.getByRole("button", { name: "Open payment" })).toBeDisabled();
});
it("fences a delayed script callback after sign-out", async () => {
  const { controller, proofPosts } = setup();
  await userEvent.click(
    await screen.findByRole("button", { name: "Open payment" }),
  );
  const constructor = vi.fn();
  vi.stubGlobal(
    "Razorpay",
    class {
      constructor() {
        constructor();
      }
      open() {}
      on() {}
      close() {}
    },
  );
  controller.forget();
  const load = screen.queryByRole("button", {
    name: "Load controlled checkout",
  });
  if (load) fireEvent.click(load);
  await waitFor(() =>
    expect(
      screen.queryByRole("button", { name: "Open payment" }),
    ).not.toBeInTheDocument(),
  );
  expect(constructor).not.toHaveBeenCalled();
  expect(proofPosts()).toBe(0);
});
