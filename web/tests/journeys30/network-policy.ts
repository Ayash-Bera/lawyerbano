export function localOrigin(value: string | undefined): string {
  if (!value) throw new Error("An explicitly admitted local runtime origin is required.");
  const url = new URL(value);
  if (url.protocol !== "http:" || !["127.0.0.1", "localhost", "[::1]"].includes(url.hostname) ||
      url.username || url.password || url.pathname !== "/" || url.search || url.hash || !url.port || url.port === "3104") {
    throw new Error("Use an isolated loopback origin; the preserved preview and nonlocal services are excluded.");
  }
  return url.origin;
}

export function requestClass(raw: string, method: string, frontend: string, api: string): "fixture" | "page" | "blocked" {
  const url = new URL(raw);
  if (url.username || url.password) return "blocked";
  if (url.origin === api && (url.pathname.startsWith("/v1/") || url.pathname.startsWith("/auth/"))) return "fixture";
  if (url.origin !== frontend || !["GET", "HEAD"].includes(method)) return "blocked";
  if (/^\/(?:v1|auth|api)(?:\/|$)/.test(url.pathname)) return "blocked";
  return "page";
}
