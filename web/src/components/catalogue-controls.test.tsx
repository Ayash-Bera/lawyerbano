// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { act, cleanup, renderHook, waitFor } from "@testing-library/react";
import { useCatalogueActions } from "./catalogue-controls";
import { SessionProvider } from "./session-provider";
import { createSessionController } from "@/lib/session";
import { createApiClient } from "@/lib/api";
import { jsonReply, sessionFixture } from "../../tests/session-fixture";
import type { CatalogueReceipt } from "@/lib/catalogue-contract";
import { ApiError } from "@/lib/api";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});
it("starts only one catalogue mutation before React commits the disabled state", async () => {
  vi.stubGlobal("fetch", async () => jsonReply(sessionFixture("super_admin")));
  const controller = createSessionController({
    client: createApiClient("http://localhost:8080"),
  });
  await controller.bootstrap();
  let finish!: (value: CatalogueReceipt) => void;
  const pending = new Promise<CatalogueReceipt>((resolve) => {
    finish = resolve;
  });
  const send = vi.fn(() => pending);
  const reload = vi.fn(async () => {});
  const hook = renderHook(() => useCatalogueActions(reload), {
    wrapper: ({ children }) => (
      <SessionProvider controller={controller}>{children}</SessionProvider>
    ),
  });
  let first!: Promise<void>;
  let second!: Promise<void>;
  act(() => {
    first = hook.result.current.run(
      "form-one",
      { reason: "First request" },
      send,
    );
    second = hook.result.current.run(
      "form-two",
      { reason: "Second request" },
      send,
    );
  });
  await waitFor(() => expect(send).toHaveBeenCalledTimes(1));
  await act(async () => {
    finish({
      operation_id: "only-operation",
      status: "confirmed",
      resource_type: "course",
      resource_id: "course-local",
      revision: 4,
    });
    await Promise.all([first, second]);
  });
  expect(reload).toHaveBeenCalledTimes(1);
});

it.each(["unreachable", "invalid_response", "unavailable"])(
  "holds an uncertain %s mutation through ordinary reload until its original key is confirmed",
  async (code) => {
    const checked: string[] = [];
    vi.stubGlobal("fetch", async (url: URL) => {
      if (url.pathname.startsWith("/v1/operations/")) {
        checked.push(url.pathname.split("/").at(-1)!);
        return jsonReply({
          operation_id: checked.at(-1),
          status: "confirmed",
          resource_type: "policy",
          resource_id: "committed-policy",
          revision: 4,
        });
      }
      return jsonReply(sessionFixture("super_admin"));
    });
    const controller = createSessionController({
      client: createApiClient("http://localhost:8080"),
    });
    await controller.bootstrap();
    const send = vi.fn<
      (csrf: string, key: string, payload: unknown) => Promise<CatalogueReceipt>
    >(async () => {
      throw new ApiError(
        code,
        code === "invalid_response" ? 200 : code === "unavailable" ? 503 : 0,
      );
    });
    const reload = vi.fn(async () => {});
    const hook = renderHook(() => useCatalogueActions(reload), {
      wrapper: ({ children }) => (
        <SessionProvider controller={controller}>{children}</SessionProvider>
      ),
    });
    await act(async () =>
      hook.result.current.run(
        "policy-form",
        { expected_revision: 3, reason: "Create policy" },
        send,
      ),
    );
    expect(hook.result.current.busy).toBe(true);
    await act(async () => hook.result.current.reloadCurrent());
    expect(hook.result.current.busy).toBe(true);
    await act(async () =>
      hook.result.current.run(
        "policy-form",
        { expected_revision: 4, reason: "Create policy" },
        send,
      ),
    );
    expect(send).toHaveBeenCalledTimes(1);
    expect(checked).toEqual([]);
    await act(async () => hook.result.current.check());
    expect(checked).toEqual([send.mock.calls[0][1]]);
    expect(hook.result.current.receipt?.status).toBe("confirmed");
    expect(hook.result.current.busy).toBe(false);
  },
);

it("keeps a confirmed mutation with failed refetch separate from uncertain outcome recovery", async () => {
  vi.stubGlobal("fetch", async () => jsonReply(sessionFixture("super_admin")));
  const controller = createSessionController({
    client: createApiClient("http://localhost:8080"),
  });
  await controller.bootstrap();
  const send = vi.fn(async (): Promise<CatalogueReceipt> => ({
    operation_id: "confirmed-operation",
    status: "confirmed",
    resource_type: "price",
    resource_id: "price-created",
    revision: 5,
  }));
  const reload = vi
    .fn()
    .mockRejectedValueOnce(new ApiError("unavailable", 503))
    .mockResolvedValue(undefined);
  const hook = renderHook(() => useCatalogueActions(reload), {
    wrapper: ({ children }) => (
      <SessionProvider controller={controller}>{children}</SessionProvider>
    ),
  });
  await act(async () =>
    hook.result.current.run("price-form", { expected_revision: 4 }, send),
  );
  expect(hook.result.current.receipt?.status).toBe("confirmed");
  expect(hook.result.current.busy).toBe(true);
  await act(async () => hook.result.current.reloadCurrent());
  expect(hook.result.current.busy).toBe(false);
  expect(send).toHaveBeenCalledTimes(1);
});

it.each([
  [404, "not_found"],
  [403, "forbidden"],
  [503, "recovery_unavailable"],
] as const)(
  "keeps uncertainty after receipt lookup %s until a terminal stored rejection",
  async (status, code) => {
    let rejected = false;
    vi.stubGlobal("fetch", async (url: URL) => {
      if (url.pathname.startsWith("/v1/operations/"))
        return jsonReply(
          {
            code: rejected ? "revision_conflict" : code,
            message: "Controlled lookup result",
          },
          rejected ? 409 : status,
        );
      return jsonReply(sessionFixture("super_admin"));
    });
    const controller = createSessionController({
      client: createApiClient("http://localhost:8080"),
    });
    await controller.bootstrap();
    const send = vi.fn(async () => {
      throw new ApiError("unreachable");
    });
    const reload = vi.fn(async () => {});
    const hook = renderHook(() => useCatalogueActions(reload), {
      wrapper: ({ children }) => (
        <SessionProvider controller={controller}>{children}</SessionProvider>
      ),
    });
    await act(async () => hook.result.current.run("form", {}, send));
    const key = hook.result.current.uncertainKey;
    await act(async () => hook.result.current.check());
    expect(hook.result.current.uncertainKey).toBe(key);
    expect(hook.result.current.busy).toBe(true);
    await act(async () => hook.result.current.reloadCurrent());
    await act(async () =>
      hook.result.current.run("another-form", { changed: true }, send),
    );
    expect(send).toHaveBeenCalledTimes(1);
    rejected = true;
    await act(async () => hook.result.current.check());
    expect(hook.result.current.uncertainKey).toBeUndefined();
    expect(hook.result.current.busy).toBe(false);
    expect(hook.result.current.receipt).toBeUndefined();
  },
);
