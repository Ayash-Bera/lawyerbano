export function safeReturnPath(value?: unknown): string {
  if (
    typeof value !== "string" ||
    !value ||
    value.length > 2048 ||
    /[\s\\]/.test(value)
  )
    return "/account";
  const path = value.split(/[?#]/, 1)[0];
  if (
    !/^\/(account(?:\/complete-profile|\/security)?|(?:learn|teach|staff)(?:\/[a-zA-Z0-9_-]+)*)$/.test(
      path,
    )
  )
    return "/account";
  return path;
}
