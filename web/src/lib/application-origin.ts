function explicitLoopback(origin: string): boolean {
  return /^https?:\/\/(?:127\.0\.0\.1|localhost|\[::1\])(?::\d+)?\/?$/i.test(origin.trim());
}

export function resolveApplicationOrigin(origin: string, loopbackHttp = false): string {
  const base = new URL(origin.trim());
  if ((base.protocol !== "https:" && !(loopbackHttp && base.protocol === "http:" && explicitLoopback(origin))) || base.username || base.password || base.search || base.hash || base.pathname !== "/") {
    throw new Error("Application URL must be a permitted origin without credentials, path, query or fragment.");
  }
  return base.origin;
}

export function configuredApplicationOrigin(origin: string | undefined): string {
  if (!origin) throw new Error("Application origin is not configured.");
  const profile = process.env.NEXT_PUBLIC_APP_PROFILE;
  if (profile === "local") {
    if (!explicitLoopback(origin)) throw new Error("The local profile requires an explicit loopback origin.");
    return resolveApplicationOrigin(origin, true);
  }
  if (profile && profile !== "production") throw new Error("Unknown application profile.");
  return resolveApplicationOrigin(origin);
}
