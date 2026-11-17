import { ApiError, api, type ApiClient } from "./api";
import type { Me } from "./identity-contract";

export type SessionSnapshot =
  | { status: "authenticated"; me: Me }
  | {
      status:
        | "loading"
        | "signed_out"
        | "signing_out"
        | "reauthentication_required";
    }
  | { status: "unavailable"; code: string };
const initial: SessionSnapshot = { status: "loading" };
type Lock = <T>(work: () => Promise<T>) => Promise<T>;
type WorkflowBinding = {
  account_id: string;
  role: Me["account"]["role"];
  revision: number;
  instance: object;
};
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
  let rotation: Promise<boolean> | undefined;
  let active: Promise<void> | undefined;
  let ending: Promise<void> | undefined;
  let lastActivity = -Infinity;
  let lastSentActivity = -Infinity;
  const activityEnded = new Error("Activity ended");
  let workflow:
    | { binding: WorkflowBinding; epoch: number; until: number }
    | undefined;
  const workflowInstances = new WeakSet<object>();
  const listeners = new Set<() => void>();
  function set(next: SessionSnapshot) {
    if (
      next.status !== "authenticated" ||
      (snapshot.status === "authenticated" &&
        (snapshot.me.account.id !== next.me.account.id ||
          snapshot.me.account.role !== next.me.account.role ||
          snapshot.me.account.revision !== next.me.account.revision))
    ) {
      workflow = undefined;
      lastActivity = -Infinity;
      lastSentActivity = -Infinity;
    }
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
    if (rotation) return rotation.then(() => {});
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
  async function refresh(valid = () => true): Promise<void> {
    if (!valid()) return;
    if (rotation) {
      const canceledBeforePost = await rotation;
      if (canceledBeforePost && valid()) await refresh(valid);
      return;
    }
    if (snapshot.status !== "authenticated") return;
    if (expired(snapshot.me)) {
      epoch++;
      set({ status: "reauthentication_required" });
      return;
    }
    const version = epoch;
    rotationVersion++;
    rotation = withLock(async () => {
      if (version !== epoch) return false;
      if (!valid()) return true;
      let current: Me;
      try {
        current = await read();
      } catch (error) {
        if (!valid()) return true;
        failure(error, version);
        return false;
      }
      if (version !== epoch) return false;
      if (!valid()) return true;
      accept(current, version);
      if (version !== epoch) return false;
      if (expired(current) || Date.parse(current.session.refresh_after) > now())
        return false;
      if (!valid()) return true;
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
      return false;
    })
      .catch((error) => {
        if (!valid()) return true;
        failure(error, version);
        return false;
      })
      .finally(() => {
        rotation = undefined;
      });
    await rotation;
  }
  async function ready(valid = () => true) {
    if (snapshot.status === "loading") await bootstrap();
    if (!valid()) throw activityEnded;
    if (
      snapshot.status === "authenticated" &&
      (expired(snapshot.me) ||
        Date.parse(snapshot.me.session.refresh_after) <= now())
    )
      await refresh(valid);
    if (!valid()) throw activityEnded;
    const current = snapshot as SessionSnapshot;
    if (current.status !== "authenticated")
      throw new ApiError("authentication_required", 401);
    return current.me;
  }
  async function request<T>(
    work: (csrf: string) => Promise<T>,
    valid = () => true,
  ): Promise<T> {
    const version = epoch;
    const current = await ready(valid);
    if (version !== epoch) throw new ApiError("session_changed", 401);
    if (!valid()) throw activityEnded;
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
  function recordActivity(valid = () => true, onError = () => {}) {
    if (snapshot.status !== "authenticated") return Promise.resolve();
    if (!valid()) return Promise.resolve();
    if (active) return active;
    if (now() - lastSentActivity < 60_000) return Promise.resolve();
    active = (async () => {
      try {
        const result = await request((csrf) => {
          if (!valid()) throw activityEnded;
          return client.activity(csrf);
        }, valid);
        if (!valid()) return;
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
      } catch (error) {
        if (error !== activityEnded) onError();
      }
    })().finally(() => {
      active = undefined;
    });
    return active;
  }
  function activity() {
    if (snapshot.status !== "authenticated") return Promise.resolve();
    lastActivity = now();
    return recordActivity();
  }
  function beginWorkflow(binding: WorkflowBinding) {
    const owner = { binding: { ...binding }, epoch, until: -Infinity };
    const matches = () =>
      snapshot.status === "authenticated" &&
      owner.epoch === epoch &&
      snapshot.me.account.id === owner.binding.account_id &&
      snapshot.me.account.role === owner.binding.role &&
      snapshot.me.account.revision === owner.binding.revision;
    if (matches() && !workflowInstances.has(binding.instance)) {
      workflowInstances.add(binding.instance);
      workflow = owner;
    }
    const owns = () => workflow === owner && matches();
    const valid = () => owns() && owner.until > now();
    const dispose = () => {
      if (workflow === owner) workflow = undefined;
    };
    return {
      dispose,
      signal(reason: "interaction" | "media") {
        if (!owns() || (reason !== "interaction" && reason !== "media"))
          return Promise.resolve();
        owner.until = now() + 45_000;
        return recordActivity(valid, dispose);
      },
    };
  }
  async function tick(visible: boolean) {
    if (snapshot.status !== "authenticated") return;
    if (expired(snapshot.me)) {
      epoch++;
      set({ status: "reauthentication_required" });
      return;
    }
    if (Date.parse(snapshot.me.session.refresh_after) > now()) return;
    if (visible && now() - lastActivity < 60_000) await refresh();
    else {
      const owner = workflow;
      if (owner)
        await refresh(
          () =>
            workflow === owner && owner.epoch === epoch && owner.until > now(),
        );
    }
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
    beginWorkflow,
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
