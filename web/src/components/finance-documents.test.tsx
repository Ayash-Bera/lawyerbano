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
  vi.restoreAllMocks();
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
    return jsonReply(
      { code: "download_expired", message: "Grant expired" },
      410,
    );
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
it("offers explicit renewal after server expiry with a behind-clock client and never renews automatically", async () => {
  const keys: string[] = [];
  let reads = 0;
  vi.spyOn(URL, "createObjectURL").mockReturnValue("blob:authorized-file");
  vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
  vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(() => {});
  const { controller, wrap } = setup((url, init) => {
    if (url.pathname.endsWith("/download")) {
      keys.push(new Headers(init.headers).get("Idempotency-Key")!);
      return jsonReply({
        download_id: ids.operation,
        expires_at: new Date(Date.now() + 3600000).toISOString(),
        content_path: `/v1/downloads/${ids.operation}`,
      });
    }
    reads++;
    return keys.length === 1
      ? jsonReply({ code: "download_expired", message: "Grant expired" }, 410)
      : new Response("%PDF-1.7", {
          headers: {
            "Content-Type": "application/pdf",
            "Content-Disposition": "attachment",
          },
        });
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
  ).toBeEnabled();
  expect(keys).toHaveLength(1);
  expect(reads).toBe(1);
  fireEvent.click(
    screen.getByRole("button", { name: "Retry granted download" }),
  );
  await waitFor(() => expect(reads).toBe(2));
  expect(keys).toHaveLength(1);
  await waitFor(() =>
    expect(
      screen.getByRole("button", { name: "Request a new download" }),
    ).toBeEnabled(),
  );
  fireEvent.click(
    screen.getByRole("button", { name: "Request a new download" }),
  );
  expect(
    await screen.findByText(
      "Download prepared from the authorized stored file.",
    ),
  ).toBeVisible();
  expect(keys).toHaveLength(2);
  expect(keys[0]).not.toBe(keys[1]);
  expect(reads).toBe(3);
  expect(
    screen.queryByRole("button", { name: "Request a new download" }),
  ).not.toBeInTheDocument();
  fireEvent.click(screen.getByRole("button", { name: "Download PDF" }));
  await waitFor(() => expect(reads).toBe(4));
  expect(keys).toHaveLength(2);
});
it.each([404, 403, 503, "malformed", "network"] as const)(
  "keeps an inconclusive content response %s on the same grant regardless of local expiry",
  async (failure) => {
    let grants = 0,
      reads = 0;
    const { controller, wrap } = setup((url) => {
      if (url.pathname.endsWith("/download")) {
        grants++;
        return jsonReply({
          download_id: ids.operation,
          expires_at: "2020-01-01T00:00:00Z",
          content_path: `/v1/downloads/${ids.operation}`,
        });
      }
      reads++;
      if (failure === "network") throw new TypeError("lost");
      return failure === "malformed"
        ? new Response("invalid", { status: 410 })
        : jsonReply(
            { code: "download_expired", message: "Inconclusive" },
            failure,
          );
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
      await screen.findByRole("button", { name: "Retry granted download" }),
    ).toBeEnabled();
    expect(
      screen.queryByRole("button", { name: "Request a new download" }),
    ).not.toBeInTheDocument();
    expect(grants).toBe(1);
    expect(reads).toBe(1);
    fireEvent.click(
      screen.getByRole("button", { name: "Retry granted download" }),
    );
    await waitFor(() => expect(reads).toBe(2));
    expect(grants).toBe(1);
  },
);
it("never treats an expired error on grant creation as permission for another key", async () => {
  const keys: string[] = [];
  const { controller, wrap } = setup((_url, init) => {
    keys.push(new Headers(init.headers).get("Idempotency-Key")!);
    return jsonReply(
      { code: "download_expired", message: "Unknown grant outcome" },
      410,
    );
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
  ).toBeEnabled();
  expect(
    screen.queryByRole("button", { name: "Request a new download" }),
  ).not.toBeInTheDocument();
  expect(keys).toHaveLength(1);
  fireEvent.click(
    screen.getByRole("button", { name: "Retry same download request" }),
  );
  await waitFor(() => expect(keys).toHaveLength(2));
  expect(keys[0]).toBe(keys[1]);
});
