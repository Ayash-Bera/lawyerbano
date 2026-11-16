import type { Me, Role } from "../src/lib/identity-contract";

export function sessionFixture(role: Role = "student"): Me {
  const now = Date.now();
  const at = (minutes: number) =>
    new Date(now + minutes * 60_000).toISOString();
  return {
    account: {
      id: "test-account",
      email: "local@example.test",
      email_verified: true,
      name: "Local Test",
      phone: "+919876543210",
      phone_verified: false,
      role,
      profile_complete: true,
      revision: 3,
    },
    session: {
      expires_at: at(15),
      refresh_after: at(13),
      idle_expires_at: at(30),
      absolute_expires_at: at(480),
      csrf_token: "test-csrf",
    },
    permissions: [],
  };
}
export function jsonReply(data: unknown, status = 200) {
  return new Response(
    JSON.stringify({
      request_id: "local-test",
      ...(status < 400 ? { data } : { error: data }),
    }),
    { status },
  );
}
