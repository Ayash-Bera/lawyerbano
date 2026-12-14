import { siteConfig } from "@/site.config";

function explicitLoopback(origin: string): boolean {
  return /^https?:\/\/(?:127\.0\.0\.1|localhost|\[::1\])(?::\d+)?\/?$/i.test(origin.trim());
}

export function resolvePlatformUrl(origin: string, path = ""): string {
  const base = new URL(origin.trim());
  if ((base.protocol !== "https:" && !(base.protocol === "http:" && explicitLoopback(origin))) || base.username || base.password || base.search || base.hash || base.pathname !== "/") {
    throw new Error("Platform URL must be an HTTPS or explicit loopback HTTP origin.");
  }
  const relative = path.trim();
  if (/^[a-z][a-z\d+.-]*:/i.test(relative) || relative.startsWith("//") || /[\\?#%\u0000-\u0020\u007f]/.test(relative) || relative.split("/").some(part => part === "." || part === "..")) {
    throw new Error("Platform path must be a local path without query or fragment.");
  }
  const normalized = relative.split("/").filter(Boolean).join("/");
  return base.origin + (normalized ? "/" + normalized : "");
}

export function platformUrl(path = ""): string {
  const origin = process.env.NEXT_PUBLIC_PLATFORM_URL || siteConfig.platformOrigin;
  if (!explicitLoopback(origin) || resolvePlatformUrl(origin) !== siteConfig.platformOrigin) throw new Error("This local application requires its configured loopback platform origin.");
  return resolvePlatformUrl(origin, path);
}
