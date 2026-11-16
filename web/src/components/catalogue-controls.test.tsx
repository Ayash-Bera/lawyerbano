// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { act, cleanup, renderHook, waitFor } from "@testing-library/react";
import { useCatalogueActions } from "./catalogue-controls";
import { SessionProvider } from "./session-provider";
import { createSessionController } from "@/lib/session";
import { createApiClient } from "@/lib/api";
import { jsonReply, sessionFixture } from "../../tests/session-fixture";
import type { CatalogueReceipt } from "@/lib/catalogue-contract";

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
