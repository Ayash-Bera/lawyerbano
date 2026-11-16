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
import { FinanceExports } from "./finance-exports";
import { SessionProvider } from "./session-provider";
import { createSessionController } from "@/lib/session";
import { createApiClient } from "@/lib/api";
import { sessionFixture, jsonReply } from "../../tests/session-fixture";
import {
  financeIds as ids,
  financeCapabilities,
} from "../../tests/finance-fixture";
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});
it.each(["pending", "unavailable", "allowed"])(
  "requires exact export attempt lookup before any creation: %s",
  async (mode) => {
    let posts = 0;
    const paths: string[] = [];
    vi.stubGlobal("fetch", async (url: URL, init: RequestInit) => {
      paths.push(url.pathname);
      if (url.pathname === "/v1/me")
        return jsonReply(sessionFixture("instructor"));
      if (url.pathname === "/v1/capabilities")
        return jsonReply(financeCapabilities);
      if (url.pathname.endsWith("export-scopes"))
        return jsonReply({
          scopes: [{ kind: "batch", id: ids.order }],
          datasets: ["payments", "refunds"],
          max_rows: 10000,
          max_days: 31,
        });
      if (url.pathname.endsWith("export-attempt"))
        return mode === "unavailable"
          ? jsonReply({ code: "recovery_unavailable", message: "Held" }, 503)
          : jsonReply({
              attempt:
                mode === "pending"
                  ? {
                      operation_id: ids.operation,
                      status: "pending",
                      resource_kind: "export",
                      resource_id: ids.export,
                      error_code: null,
                    }
                  : null,
              allowed_actions: { create_new: mode === "allowed" },
            });
      if (init.method === "POST") {
        posts++;
        return jsonReply(
          {
            operation_id: new Headers(init.headers).get("Idempotency-Key"),
            status: "pending",
            resource_kind: "export",
            resource_id: null,
            error_code: null,
          },
          202,
        );
      }
      return jsonReply({ exports: [], next_cursor: null });
    });
    const controller = createSessionController({
      client: createApiClient("http://127.0.0.1:8080"),
    });
    render(
      <SessionProvider controller={controller}>
        <FinanceExports />
      </SessionProvider>,
    );
    fireEvent.change(await screen.findByLabelText("Permitted scope"), {
      target: { value: "0" },
    });
    fireEvent.change(screen.getByLabelText("From date (included)"), {
      target: { value: "2027-01-01" },
    });
    fireEvent.change(screen.getByLabelText("To date (excluded)"), {
      target: { value: "2027-01-10" },
    });
    expect(
      screen.queryByRole("button", { name: "Create export" }),
    ).not.toBeInTheDocument();
    fireEvent.click(
      screen.getByRole("button", { name: "Check export availability" }),
    );
    if (mode === "allowed") {
      fireEvent.click(
        await screen.findByRole("button", { name: "Create export" }),
      );
      await waitFor(() => expect(posts).toBe(1));
    } else {
      await waitFor(() =>
        expect(paths).toContain("/v1/finance/export-attempt"),
      );
      expect(
        screen.queryByRole("button", { name: "Create export" }),
      ).not.toBeInTheDocument();
      expect(posts).toBe(0);
    }
    expect(paths.some((path) => path.startsWith("/v1/staff/"))).toBe(false);
  },
);
it.each([404, 403, 503, "malformed", "network", "terminal"] as const)(
  "retains a restored operation through availability reread %s until its receipt and tuple permission settle",
  async (failure) => {
    let lookups = 0,
      settled = false,
      posts = 0;
    const checked: string[] = [];
    const operation = {
      operation_id: ids.operation,
      status: "pending",
      resource_kind: "export",
      resource_id: null,
      error_code: null,
    };
    vi.stubGlobal("fetch", async (url: URL, init: RequestInit) => {
      if (url.pathname === "/v1/me")
        return jsonReply(sessionFixture("instructor"));
      if (url.pathname === "/v1/capabilities")
        return jsonReply(financeCapabilities);
      if (url.pathname.endsWith("export-scopes"))
        return jsonReply({
          scopes: [{ kind: "batch", id: ids.order }],
          datasets: ["payments", "refunds"],
          max_rows: 10000,
          max_days: 31,
        });
      if (url.pathname.endsWith("export-attempt")) {
        lookups++;
        if (settled)
          return jsonReply({
            attempt: {
              ...operation,
              status: "rejected",
              error_code: "generation_aborted",
            },
            allowed_actions: { create_new: true },
          });
        if (lookups > 1) {
          if (failure === "network") throw new TypeError("lost");
          if (failure === "terminal")
            return jsonReply({
              attempt: {
                ...operation,
                status: "rejected",
                error_code: "generation_aborted",
              },
              allowed_actions: { create_new: true },
            });
          return failure === "malformed"
            ? jsonReply({ attempt: "invalid" })
            : jsonReply(
                { code: "unavailable", message: "Inconclusive" },
                failure,
              );
        }
        return jsonReply({
          attempt: operation,
          allowed_actions: { create_new: false },
        });
      }
      if (url.pathname.includes("/finance/operations/")) {
        checked.push(url.pathname.split("/").at(-1)!);
        settled = true;
        return jsonReply({
          ...operation,
          status: "rejected",
          error_code: "generation_aborted",
        });
      }
      if (init.method === "POST") {
        posts++;
        return jsonReply(
          {
            ...operation,
            operation_id: new Headers(init.headers).get("Idempotency-Key"),
          },
          202,
        );
      }
      return jsonReply({ exports: [], next_cursor: null });
    });
    const controller = createSessionController({
      client: createApiClient("http://127.0.0.1:8080"),
    });
    render(
      <SessionProvider controller={controller}>
        <FinanceExports />
      </SessionProvider>,
    );
    fireEvent.change(await screen.findByLabelText("Permitted scope"), {
      target: { value: "0" },
    });
    fireEvent.change(screen.getByLabelText("From date (included)"), {
      target: { value: "2027-01-01" },
    });
    fireEvent.change(screen.getByLabelText("To date (excluded)"), {
      target: { value: "2027-01-10" },
    });
    fireEvent.click(
      screen.getByRole("button", { name: "Check export availability" }),
    );
    expect(
      await screen.findByText(`Request reference: ${ids.operation}`),
    ).toBeVisible();
    fireEvent.click(
      screen.getByRole("button", { name: "Check export availability" }),
    );
    await waitFor(() =>
      expect(
        screen.getByRole("button", { name: "Check export availability" }),
      ).toBeEnabled(),
    );
    expect(lookups).toBe(2);
    expect(
      screen.getByText(`Request reference: ${ids.operation}`),
    ).toBeVisible();
    expect(screen.getByLabelText("From date (included)")).toBeDisabled();
    expect(posts).toBe(0);
    fireEvent.click(
      screen.getByRole("button", { name: "Check original request" }),
    );
    await waitFor(() =>
      expect(
        screen.getByRole("button", { name: "Create export" }),
      ).toBeEnabled(),
    );
    expect(checked).toEqual([ids.operation]);
    expect(lookups).toBe(3);
    expect(posts).toBe(0);
    fireEvent.click(screen.getByRole("button", { name: "Create export" }));
    await waitFor(() => expect(posts).toBe(1));
  },
);
