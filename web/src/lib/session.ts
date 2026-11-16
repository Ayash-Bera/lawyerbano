import { ApiError, api, type ApiClient } from "./api";
import type { Me } from "./identity-contract";

export type SessionSnapshot =
  | { status: "authenticated"; me: Me }
  | {
      status:
        "loading" | "signed_out" | "signing_out" | "reauthentication_required";
    }
  | { status: "unavailable"; code: string };
const initial: SessionSnapshot = { status: "loading" };
type Lock = <T>(work: () => Promise<T>) => Promise<T>;
const browserLock: Lock = async (work) =>
  typeof navigator !== "undefined" && navigator.locks
    ? navigator.locks.request(
        "lawyerbano-session",
        { signal: AbortSignal.timeout(15_000) },
        work,
      )
    : work();

export function createSessionController({
  client = api,
  now = Date.now,
  withLock = browserLock,
}: {
  client?: ApiClient;
  now?: () => number;
  withLock?: Lock;
} = {}) {
  let snapshot = initial;
  let epoch = 0;
  let rotationVersion = 0;
  let boot: Promise<void> | undefined;
  let rotation: Promise<void> | undefined;
  let active: Promise<void> | undefined;
  let ending: Promise<void> | undefined;
  let lastActivity = -Infinity;
  let lastSentActivity = -Infinity;
  const listeners = new Set<() => void>();
  function set(next: SessionSnapshot) {
    snapshot = next;
    listeners.forEach((listener) => listener());
  }
  function expired(me: Me) {
    return [
      me.session.expires_at,
      me.session.absolute_expires_at,
      me.session.idle_expires_at,
    ].some((date) => Date.parse(date) <= now());
  }
  function accept(me: Me, version: number) {
    if (version !== epoch) return;
    if (
      snapshot.status === "authenticated" &&
      (snapshot.me.account.id !== me.account.id ||
        snapshot.me.account.role !== me.account.role ||
        snapshot.me.account.revision !== me.account.revision)
    )
      epoch++;
    set(
      expired(me)
        ? { status: "reauthentication_required" }
        : { status: "authenticated", me },
    );
  }
  function failure(error: unknown, version: number, ambiguous = false) {
    if (version !== epoch) return;
    epoch++;
    if (
      ambiguous ||
      (error instanceof ApiError &&
        [
          "session_expired",
          "session_stale",
          "reauthentication_required",
        ].includes(error.code))
    )
      set({ status: "reauthentication_required" });
    else if (error instanceof ApiError && error.status === 401)
      set({ status: "signed_out" });
    else
      set({
        status: "unavailable",
        code: error instanceof ApiError ? error.code : "unavailable",
      });
  }
  async function read() {
    try {
      return await client.me();
    } catch (error) {
      if (error instanceof ApiError && error.code === "session_stale")
        return client.me();
      throw error;
    }
  }
  function bootstrap() {
    if (ending) return ending;
    if (rotation) return rotation;
    if (boot) return boot;
    const version = epoch;
    const tokenVersion = rotationVersion;
    boot = (async () => {
      try {
        const current = await read();
        if (tokenVersion === rotationVersion) accept(current, version);
      } catch (error) {
        if (tokenVersion === rotationVersion) failure(error, version);
      }
    })().finally(() => {
      boot = undefined;
    });
    return boot;
  }
  function refresh() {
    if (rotation) return rotation;
    if (snapshot.status !== "authenticated") return Promise.resolve();
    if (expired(snapshot.me)) {
      epoch++;
      set({ status: "reauthentication_required" });
      return Promise.resolve();
    }
    const version = epoch;
    rotationVersion++;
    rotation = withLock(async () => {
      if (version !== epoch) return;
      let current: Me;
      try {
        current = await read();
      } catch (error) {
        failure(error, version);
        return;
      }
      if (version !== epoch) return;
      accept(current, version);
      if (version !== epoch) return;
      if (expired(current) || Date.parse(current.session.refresh_after) > now())
        return;
      try {
        accept(await client.refresh(current.session.csrf_token), version);
      } catch (error) {
        if (error instanceof ApiError && error.code === "session_stale") {
          try {
            accept(await client.me(), version);
          } catch (readError) {
            failure(readError, version, true);
          }
        } else failure(error, version, true);
      }
    })
      .catch((error) => failure(error, version))
      .finally(() => {
        rotation = undefined;
      });
    return rotation;
  }
  async function ready() {
    if (snapshot.status === "loading") await bootstrap();
    if (
      snapshot.status === "authenticated" &&
      (expired(snapshot.me) ||
        Date.parse(snapshot.me.session.refresh_after) <= now())
    )
      await refresh();
    const current = snapshot as SessionSnapshot;
    if (current.status !== "authenticated")
      throw new ApiError("authentication_required", 401);
    return current.me;
  }
  async function request<T>(work: (csrf: string) => Promise<T>): Promise<T> {
    const version = epoch;
    const current = await ready();
    if (version !== epoch) throw new ApiError("session_changed", 401);
    try {
      const result = await work(current.session.csrf_token);
      if (version !== epoch) throw new ApiError("session_changed", 401);
      return result;
    } catch (error) {
      if (
        error instanceof ApiError &&
        error.code === "session_stale" &&
        version === epoch
      ) {
        try {
          accept(await client.me(), version);
        } catch (readError) {
          failure(readError, version, true);
        }
      } else if (error instanceof ApiError && error.status === 401)
        failure(error, version);
      throw error;
    }
  }
  function activity() {
    if (snapshot.status !== "authenticated") return Promise.resolve();
    lastActivity = now();
    if (active) return active;
    if (now() - lastSentActivity < 60_000) return Promise.resolve();
    active = (async () => {
      try {
        const result = await request((csrf) => client.activity(csrf));
        lastSentActivity = now();
        if (snapshot.status === "authenticated")
          set({
            status: "authenticated",
            me: {
              ...snapshot.me,
              session: {
                ...snapshot.me.session,
                idle_expires_at: result.idle_expires_at,
              },
            },
          });
      } catch {
        /* The shared request path clears invalid authentication. */
      }
    })().finally(() => {
      active = undefined;
    });
    return active;
  }
  async function tick(visible: boolean) {
    if (snapshot.status !== "authenticated") return;
    if (expired(snapshot.me)) {
      epoch++;
      set({ status: "reauthentication_required" });
      return;
    }
    if (
      visible &&
      now() - lastActivity < 60_000 &&
      Date.parse(snapshot.me.session.refresh_after) <= now()
    )
      await refresh();
  }
  function logout() {
    if (ending) return ending;
    const knownCsrf =
      snapshot.status === "authenticated"
        ? snapshot.me.session.csrf_token
        : undefined;
    epoch++;
    const version = epoch;
    set({ status: "signing_out" });
    ending = (async () => {
      await rotation;
      try {
        await withLock(async () => {
          let csrf = knownCsrf;
          try {
            csrf = (await read()).session.csrf_token;
          } catch (error) {
            if (
              !csrf ||
              !(error instanceof ApiError) ||
              (error.status !== 503 && error.code !== "unreachable")
            )
              throw error;
          }
          await client.logout(csrf);
        });
        if (version === epoch) set({ status: "signed_out" });
      } catch (error) {
        if (version !== epoch) return;
        if (
          error instanceof ApiError &&
          error.status === 401 &&
          ["authentication_required", "session_expired"].includes(error.code)
        )
          set({ status: "signed_out" });
        else failure(new ApiError("logout_unconfirmed"), version);
      }
    })().finally(() => {
      ending = undefined;
    });
    return ending;
  }
  return {
    client,
    bootstrap,
    refresh,
    activity,
    tick,
    logout,
    request,
    forget() {
      epoch++;
      set({ status: "signed_out" });
    },
    getSnapshot: () => snapshot,
    getServerSnapshot: () => initial,
    subscribe(listener: () => void) {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
    async updateProfile(
      profile: { name: string; phone: string; expected_revision: number },
      key: string,
    ) {
      const version = epoch;
      const result = await request((csrf) =>
        client.updateProfile(csrf, profile, key),
      );
      if (version !== epoch) throw new ApiError("session_changed", 401);
      if ("account" in result) accept(result, version);
      return result;
    },
  };
}
export type SessionController = ReturnType<typeof createSessionController>;
