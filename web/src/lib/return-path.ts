import { isCanonicalId } from "./identifiers";

function paymentDestination(value: string): boolean {
  const order = /^\/orders\/([^/]+)(?:\/(?:refunds|documents))?$/.exec(value);
  return (
    (value.startsWith("/checkout?batch=") && isCanonicalId(value.slice(16))) ||
    (!!order && isCanonicalId(order[1]))
  );
}

export function safeReturnPath(value?: unknown): string {
  if (
    typeof value !== "string" ||
    !value ||
    value.length > 2048 ||
    /[\s\\]/.test(value)
  )
    return "/account";
  if (paymentDestination(value)) return value;
  if (value.startsWith("/account/complete-profile?")) {
    const prefix = "/account/complete-profile?return_to=";
    if (!value.startsWith(prefix)) return "/account";
    try {
      const destination = decodeURIComponent(value.slice(prefix.length));
      return paymentDestination(destination)
        ? `${prefix}${encodeURIComponent(destination)}`
        : "/account";
    } catch {
      return "/account";
    }
  }
  const path = value.split(/[?#]/, 1)[0];
  if (
    !/^\/(account(?:\/complete-profile|\/security)?|notifications(?:\/preferences)?|(?:learn|teach|staff)(?:\/[a-zA-Z0-9_-]+)*)$/.test(
      path,
    )
  )
    return "/account";
  return path;
}

export function completeProfilePath(returnTo?: unknown): string {
  const destination = safeReturnPath(returnTo);
  if (destination.startsWith("/account/complete-profile?return_to="))
    return destination;
  return paymentDestination(destination)
    ? `/account/complete-profile?return_to=${encodeURIComponent(destination)}`
    : "/account/complete-profile";
}

export function purchaseReturnPath(value?: unknown): string | undefined {
  return typeof value === "string" && paymentDestination(value)
    ? value
    : undefined;
}
