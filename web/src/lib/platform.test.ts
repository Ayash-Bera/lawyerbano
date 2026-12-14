import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { platformUrl, resolvePlatformUrl } from "./platform";
import { createApiClient } from "./api";

beforeEach(() => vi.stubEnv("NEXT_PUBLIC_APP_PROFILE", "local"));
afterEach(() => vi.unstubAllEnvs());

describe("platform destinations", () => {
  it.each([["", ""], ["/", ""], ["courses", "/courses"], ["/courses/", "/courses"], [" /login ", "/login"]])("normalizes %s on the confirmed origin", (path, suffix) => {
    expect(resolvePlatformUrl(" https://lawyerbano.com/ ", path)).toBe("https://lawyerbano.com" + suffix);
  });
  it.each(["//other.test", "https://other.test", "javascript:alert(1)", "/../login", "/courses/./login", "/%2fother", "/courses?q=x", "/courses#x", "/\\other"])("rejects ambiguous or external path %s", path => {
    expect(() => resolvePlatformUrl("https://lawyerbano.com", path)).toThrow();
  });
  it.each(["http://lawyerbano.com", "https://user:password@lawyerbano.com", "https://lawyerbano.com/path", "https://lawyerbano.com?q=x"])("rejects invalid configured origin %s", origin => {
    expect(() => resolvePlatformUrl(origin, "/courses")).toThrow();
  });
  it.each(["http://127.0.0.1:3187", "http://localhost:3187", "http://[::1]:3187", "https://127.0.0.1:3187"])("accepts explicit loopback origin %s", origin => {
    expect(resolvePlatformUrl(origin, "/courses")).toBe(origin + "/courses");
  });
  it.each(["http://0.0.0.0:3187", "http://192.168.1.2:3187", "http://127.1:3187", "http://2130706433:3187", "http://0x7f000001:3187", "http://127.0.0.1.example:3187", "http://localhost.example:3187", "http://localhost.:3187", "http://%6cocalhost:3187", "http://user@127.0.0.1:3187", "http://127.0.0.1:3187/path", "http://127.0.0.1:3187?next=elsewhere", "http://127.0.0.1:3187#fragment", "http://127.0.0.1:99999"])("rejects ambiguous or non-loopback HTTP origin %s", origin => {
    expect(() => resolvePlatformUrl(origin)).toThrow();
  });
  it.each(["/courses\n/login", "/courses\t/login", "/courses name"])("rejects internal path whitespace %s", path => {
    expect(() => resolvePlatformUrl("http://127.0.0.1:3187", path)).toThrow();
  });
  it("uses local configuration and refuses to invent a destination when unset", () => {
    vi.stubEnv("NEXT_PUBLIC_PLATFORM_URL", "http://127.0.0.1:3187");
    for (const path of ["/login", "/courses", "/account", "/learn", "/teach", "/staff"]) {
      expect(platformUrl(path)).toBe("http://127.0.0.1:3187" + path);
    }
    vi.stubEnv("NEXT_PUBLIC_PLATFORM_URL", "");
    expect(() => platformUrl("/courses")).toThrow("not configured");
    vi.stubEnv("NEXT_PUBLIC_PLATFORM_URL", undefined);
    expect(() => platformUrl("/login")).toThrow("not configured");
  });
  it.each(["https://lawyerbano.com", "https://platform.example", " ", "http://127.1:3187", "http://127.0.0.1:3187/path"])("fails closed for non-local or invalid application configuration %s", origin => {
    vi.stubEnv("NEXT_PUBLIC_PLATFORM_URL", origin);
    expect(() => platformUrl("/login")).toThrow();
  });
  it.each([undefined, "", "https://lawyerbano.com", "https://api.example", "http://127.1:48187", "http://127.0.0.1:48187/path", "http://127.0.0.1:48187?x=1", "http://127.0.0.1:48187#x", "http://user@127.0.0.1:48187"])("refuses missing or unexpected default API origin %s without a request", async origin => {
    vi.stubEnv("NEXT_PUBLIC_API_BASE_URL", origin);
    const fetch = vi.spyOn(globalThis, "fetch");
    const client = createApiClient();
    expect(() => client.loginUrl()).toThrow("not_configured");
    await expect(client.courses()).rejects.toMatchObject({ code: "not_configured" });
    expect(fetch).not.toHaveBeenCalled();
  });
  it.each(["http://127.0.0.1:3188", "http://localhost:3188", "http://[::1]:3188"])("uses validated configured loopback ports rather than a fixed application port %s", origin => {
    vi.stubEnv("NEXT_PUBLIC_PLATFORM_URL", origin);
    vi.stubEnv("NEXT_PUBLIC_API_BASE_URL", origin);
    expect(platformUrl("/courses")).toBe(origin + "/courses");
    expect(new URL(createApiClient().loginUrl()).origin).toBe(origin);
  });
  it.each([undefined, "production"])("preserves configured HTTPS callers outside the local profile %s", async profile => {
    vi.stubEnv("NEXT_PUBLIC_APP_PROFILE", profile);
    vi.stubEnv("NEXT_PUBLIC_PLATFORM_URL", "https://platform.example");
    vi.stubEnv("NEXT_PUBLIC_API_BASE_URL", "https://api.example");
    expect(platformUrl("/courses")).toBe("https://platform.example/courses");
    expect(new URL(createApiClient().loginUrl()).origin).toBe("https://api.example");
    const fetch = vi.spyOn(globalThis, "fetch").mockResolvedValue(new Response(JSON.stringify({ request_id: "profile-control", error: { code: "unavailable", message: "Control response" } }), { status: 503 }));
    await expect(createApiClient().courses()).rejects.toMatchObject({ code: "unavailable", status: 503 });
    expect(new URL(String(fetch.mock.calls[0][0])).origin).toBe("https://api.example");
    expect(fetch.mock.calls[0][1]?.credentials).toBe("include");
    vi.stubEnv("NEXT_PUBLIC_PLATFORM_URL", "http://127.0.0.1:3187");
    vi.stubEnv("NEXT_PUBLIC_API_BASE_URL", "http://127.0.0.1:48187");
    expect(() => platformUrl()).toThrow();
    expect(() => createApiClient().loginUrl()).toThrow("not_configured");
  });
  it("refuses an unknown profile instead of selecting another mode", () => {
    vi.stubEnv("NEXT_PUBLIC_APP_PROFILE", "locla");
    vi.stubEnv("NEXT_PUBLIC_PLATFORM_URL", "https://platform.example");
    vi.stubEnv("NEXT_PUBLIC_API_BASE_URL", "https://api.example");
    expect(() => platformUrl()).toThrow("Unknown application profile");
    expect(() => createApiClient().loginUrl()).toThrow("not_configured");
  });
  it("uses the configured local API for real authentication and preserves safe return paths", () => {
    vi.stubEnv("NEXT_PUBLIC_API_BASE_URL", "http://127.0.0.1:48187");
    const client = createApiClient();
    for (const path of ["/account", "/learn", "/teach", "/staff"]) {
      const url = new URL(client.loginUrl(path));
      expect(url.origin).toBe("http://127.0.0.1:48187");
      expect(url.pathname).toBe("/auth/login");
      expect(url.searchParams.get("return_to")).toBe(path);
    }
    expect(new URL(client.loginUrl("https://other.example")).searchParams.get("return_to")).toBe("/account");
    vi.stubEnv("NEXT_PUBLIC_API_BASE_URL", undefined);
    expect(() => createApiClient().loginUrl()).toThrow("not_configured");
  });
});
