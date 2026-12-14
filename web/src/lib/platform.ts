import { configuredApplicationOrigin, resolveApplicationOrigin } from "./application-origin";

export function resolvePlatformUrl(origin: string, path = ""): string {
  const base = resolveApplicationOrigin(origin, true);
  const relative = path.trim();
  if (/^[a-z][a-z\d+.-]*:/i.test(relative) || relative.startsWith("//") || /[\\?#%\u0000-\u0020\u007f]/.test(relative) || relative.split("/").some(part => part === "." || part === "..")) {
    throw new Error("Platform path must be a local path without query or fragment.");
  }
  const normalized = relative.split("/").filter(Boolean).join("/");
  return base + (normalized ? "/" + normalized : "");
}

export function platformUrl(path = ""): string {
  return resolvePlatformUrl(configuredApplicationOrigin(process.env.NEXT_PUBLIC_PLATFORM_URL), path);
}
