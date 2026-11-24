import type { Me } from "@/lib/identity-contract";
import type {
  IdentityRequestResult,
  IdentityViewState,
  PasswordChangeContext,
  RecoveryContext,
} from "./identity-security";

export const currentSessionFixture: Me = {
  account: {
    id: "fixture-account",
    name: "Example Learner",
    email: "learner@example.test",
    email_verified: true,
    phone: "",
    phone_verified: false,
    role: "student",
    profile_complete: false,
    revision: 3,
  },
  session: {
    expires_at: "2030-01-01T12:15:00Z",
    absolute_expires_at: "2030-01-01T20:00:00Z",
    idle_expires_at: "2030-01-01T12:30:00Z",
    refresh_after: "2030-01-01T12:13:00Z",
    csrf_token: "fixture-only-not-a-credential",
  },
  permissions: [],
};

const unavailableFixtures = {
  loading: { status: "loading" },
  empty: { status: "empty" },
  denied: { status: "denied" },
  stale: { status: "stale" },
  unavailable: { status: "unavailable" },
  error: { status: "error" },
} as const;

export const currentSessionFixtures = {
  ...unavailableFixtures,
  ready: { status: "ready", data: currentSessionFixture },
} satisfies Record<string, IdentityViewState<Me>>;

export const passwordChangeFixtures = {
  ...unavailableFixtures,
  ready: { status: "ready", data: { id: "fixture-account", revision: 3 } },
} satisfies Record<string, IdentityViewState<PasswordChangeContext>>;

export const recoveryFixtures = {
  ...unavailableFixtures,
  ready: { status: "ready", data: { available: true } },
} satisfies Record<string, IdentityViewState<RecoveryContext>>;

export const identityRequestFixtures = {
  accepted: { status: "accepted" },
  pending: { status: "pending" },
  denied: { status: "denied" },
  stale: { status: "stale" },
  unavailable: { status: "unavailable" },
} satisfies Record<string, IdentityRequestResult>;
