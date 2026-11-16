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
import { Documents, DownloadButton } from "./finance-documents";
import { SessionProvider } from "./session-provider";
import { createSessionController } from "@/lib/session";
import { createApiClient } from "@/lib/api";
import { sessionFixture, jsonReply } from "../../tests/session-fixture";
import {
  financeIds as ids,
  documentFixture,
  financeCapabilities,
} from "../../tests/finance-fixture";
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});
function setup(
  handler?: (url: URL, init: RequestInit) => Response | Promise<Response>,
) {
  vi.stubGlobal("fetch", async (url: URL, init: RequestInit) =>
    url.pathname === "/v1/me"
      ? jsonReply(sessionFixture())
      : url.pathname === "/v1/capabilities"
        ? jsonReply(financeCapabilities)
        : (handler?.(url, init) ??
          jsonReply({ documents: [documentFixture()] })),
  );
  const controller = createSessionController({
    client: createApiClient("http://127.0.0.1:8080"),
  });
  return {
    controller,
    wrap: (child: React.ReactNode) =>
      render(
        <SessionProvider controller={controller}>{child}</SessionProvider>,
      ),
  };
}
it("shows unissued document identity without inventing an invoice number or download", async () => {
  setup().wrap(<Documents orderId={ids.order} />);
  expect(await screen.findByText("Number not issued")).toBeVisible();
  expect(
    screen.queryByRole("button", { name: "Download PDF" }),
  ).not.toBeInTheDocument();
});
it("keeps the original download key after a lost grant response and only retries explicitly", async () => {
  const keys: string[] = [];
  const { controller, wrap } = setup((_url, init) => {
    keys.push(new Headers(init.headers).get("Idempotency-Key")!);
    throw new TypeError("lost");
  });
  await controller.bootstrap();
  wrap(
    <DownloadButton
      mime="application/pdf"
      filename="invoice.pdf"
      request={(csrf, key) =>
        controller.client.documentDownload(csrf, ids.document, 1, key)
      }
    />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Download PDF" }));
  expect(
    await screen.findByRole("button", { name: "Retry same download request" }),
  ).toBeVisible();
  expect(keys).toHaveLength(1);
  fireEvent.click(
    screen.getByRole("button", { name: "Retry same download request" }),
  );
  await waitFor(() => expect(keys).toHaveLength(2));
  expect(keys[1]).toBe(keys[0]);
});
it("keeps explicit grant renewal available after retrying an already expired download", async () => {
  let grants = 0;
  const { controller, wrap } = setup((url) => {
    if (url.pathname.endsWith("/download")) {
      grants++;
      return jsonReply({
        download_id: ids.operation,
        expires_at: "2020-01-01T00:00:00Z",
        content_path: `/v1/downloads/${ids.operation}`,
      });
    }
    return jsonReply({ code: "forbidden", message: "Grant expired" }, 403);
  });
  await controller.bootstrap();
  wrap(
    <DownloadButton
      mime="application/pdf"
      filename="invoice.pdf"
      request={(csrf, key) =>
        controller.client.documentDownload(csrf, ids.document, 1, key)
      }
    />,
  );
  fireEvent.click(screen.getByRole("button", { name: "Download PDF" }));
  expect(
    await screen.findByRole("button", { name: "Request a new download" }),
  ).toBeVisible();
  fireEvent.click(
    screen.getByRole("button", { name: "Retry granted download" }),
  );
  await waitFor(() =>
    expect(
      screen.getByRole("button", { name: "Request a new download" }),
    ).toBeEnabled(),
  );
  expect(grants).toBe(1);
});
