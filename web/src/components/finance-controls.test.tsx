// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { act, cleanup, renderHook, waitFor } from "@testing-library/react";
import { useFinanceActions } from "./finance-controls";
import { SessionProvider } from "./session-provider";
import { createSessionController } from "@/lib/session";
import { createApiClient, ApiError } from "@/lib/api";
import { jsonReply, sessionFixture } from "../../tests/session-fixture";
import type { FinanceOperation } from "@/lib/finance-contract";
const id = "11111111-1111-4111-8111-111111111111";
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});
async function setup(
  reload = vi.fn(async () => {}),
  lookup?: () => Response,
  initial?: string,
) {
  const me = sessionFixture("super_admin");
  vi.stubGlobal("fetch", async (url: URL) =>
    url.pathname.startsWith("/v1/finance/operations/")
      ? (lookup?.() ??
        jsonReply({
          operation_id: url.pathname.split("/").at(-1),
          status: "confirmed",
          resource_kind: "refund",
          resource_id: id,
          error_code: null,
        }))
      : jsonReply(me),
  );
  const controller = createSessionController({
    client: createApiClient("http://127.0.0.1:8080"),
  });
  await controller.bootstrap();
  const hook = renderHook(() => useFinanceActions(reload, initial), {
    wrapper: ({ children }) => (
      <SessionProvider controller={controller}>{children}</SessionProvider>
    ),
  });
  return { hook, controller, me, reload };
}
it("retains a lost operation through ordinary reload and uses its original UUID for status", async () => {
  const { hook, reload } = await setup();
  const send = vi.fn(async () => {
    throw new ApiError("unreachable");
  });
  await act(async () => hook.result.current.run(send));
  const key = hook.result.current.heldKey;
  expect(key).toBeTruthy();
  await act(async () => hook.result.current.reloadCurrent());
  await act(async () => hook.result.current.run(send));
  expect(send).toHaveBeenCalledTimes(1);
  expect(hook.result.current.heldKey).toBe(key);
  await act(async () => hook.result.current.check());
  expect(hook.result.current.receipt?.operation_id).toBe(key);
  expect(hook.result.current.busy).toBe(false);
  expect(reload).toHaveBeenCalledTimes(2);
});
it.each([404, 403, 503])(
  "keeps restored pending operation held on lookup%s",
  async (status) => {
    const { hook } = await setup(
      undefined,
      () => jsonReply({ code: "unavailable", message: "Boundary" }, status),
      id,
    );
    await act(async () => hook.result.current.check());
    expect(hook.result.current.heldKey).toBe(id);
    expect(hook.result.current.busy).toBe(true);
  },
);
it("requires resource reload after authoritative rejected receipt", async () => {
  const reload = vi.fn(async () => {
    throw new ApiError("unavailable", 503);
  });
  const { hook } = await setup(
    reload,
    () =>
      jsonReply({
        operation_id: id,
        status: "rejected",
        resource_kind: "refund",
        resource_id: id,
        error_code: "refund_state_conflict",
      }),
    id,
  );
  await act(async () => hook.result.current.check());
  expect(hook.result.current.heldKey).toBeUndefined();
  expect(hook.result.current.needsReload).toBe(true);
  expect(hook.result.current.busy).toBe(true);
});
it("fences a delayed preflight after account revision changes before mutation", async () => {
  const { hook, controller, me } = await setup();
  let release!: () => void;
  const preflight = () =>
    new Promise<void>((resolve) => {
      release = resolve;
    });
  const send = vi.fn(
    async (_csrf: string, key: string): Promise<FinanceOperation> => ({
      operation_id: key,
      status: "confirmed",
      resource_kind: "refund",
      resource_id: id,
      error_code: null,
    }),
  );
  let task!: Promise<void>;
  act(() => {
    task = hook.result.current.run(send, preflight);
  });
  await waitFor(() => expect(release).toBeDefined());
  me.account.revision++;
  await act(async () => controller.bootstrap());
  await act(async () => {
    release();
    await task;
  });
  expect(send).not.toHaveBeenCalled();
});
it("serializes immediate repeated actions without depending on disabled rendering", async () => {
  const { hook } = await setup();
  let finish!: (value: FinanceOperation) => void;
  const send = vi.fn(
    () =>
      new Promise<FinanceOperation>((resolve) => {
        finish = resolve;
      }),
  );
  let first!: Promise<void>;
  let second!: Promise<void>;
  act(() => {
    first = hook.result.current.run(send);
    second = hook.result.current.run(send);
  });
  await waitFor(() => expect(send).toHaveBeenCalledTimes(1));
  await act(async () => {
    finish({
      operation_id: id,
      status: "pending",
      resource_kind: "refund",
      resource_id: id,
      error_code: null,
    });
    await Promise.all([first, second]);
  });
  expect(hook.result.current.busy).toBe(true);
});
