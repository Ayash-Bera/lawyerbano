import { ApiError } from "./api";
import type { SessionController } from "./session";

export type CommandBinding = Readonly<{
  resourceIdentity: string;
  destination: string;
  label: string;
}>;
type ChannelName =
  | "questions"
  | "announcements"
  | "followup.export"
  | "followup.read"
  | "notifications.preferences"
  | "certificate-finalize"
  | "certificate-family";
export type CommandChannel<B extends CommandBinding, R> = Readonly<{
  name: ChannelName;
  queryPrefix: string;
  types?: (binding: B) => R;
}>;
export function defineCommandChannel<B extends CommandBinding, R>(
  name: ChannelName,
  queryPrefix: string,
): CommandChannel<B, R> {
  return Object.freeze({ name, queryPrefix });
}
export type CommandSnapshot<B extends CommandBinding, R> = Readonly<{
  status: "idle" | "working" | "held" | "succeeded" | "rejected";
  binding?: B;
  key?: string;
  error?: unknown;
  receipt?: R;
}>;
export type CommandAdmission =
  | { accepted: true }
  | { accepted: false; reason: "occupied" | "session_changed" };
type Send<B, R> = (csrf: string, key: string, original: B) => Promise<R>;
type Entry = {
  snapshot: CommandSnapshot<CommandBinding, unknown>;
  send?: Send<CommandBinding, unknown>;
  queryPrefix: string;
};
const idle = Object.freeze({ status: "idle" as const });
const authorityLoss = (error: unknown) =>
  error instanceof ApiError && [401, 403, 404].includes(error.status);
const definitive = (error: unknown) =>
  error instanceof ApiError && [400, 409, 422].includes(error.status);

function freeze<T>(value: T): T {
  if (value !== null && typeof value === "object") {
    Object.values(value).forEach(freeze);
    Object.freeze(value);
  }
  return value;
}

export function createAccountCommandRegistry(
  controller: SessionController,
  settled: (queryPrefix: string, identity: string) => void,
) {
  function identity() {
    const state = controller.getSnapshot();
    return state.status === "authenticated"
      ? `${state.me.account.id}:${state.me.account.role}:${state.me.account.revision}`
      : "";
  }
  let owner = { identity: identity() };
  let empty = idle;
  const entries = new Map<ChannelName, Entry>();
  const listeners = new Set<() => void>();
  const notify = () => listeners.forEach((listener) => listener());
  function clear() {
    empty = Object.freeze({ status: "idle" });
    for (const entry of entries.values()) {
      entry.send = undefined;
      entry.snapshot = empty;
    }
    entries.clear();
    owner = { identity: identity() };
    notify();
  }
  function synchronize() {
    if (owner.identity !== identity()) clear();
  }
  function owns(expected: object) {
    return owner === expected && !!owner.identity && owner.identity === identity();
  }
  function publish(entry: Entry, snapshot: Entry["snapshot"]) {
    entry.snapshot = Object.freeze(snapshot);
    notify();
  }
  async function execute<B extends CommandBinding, R>(
    channel: CommandChannel<B, R>,
    entry: Entry,
    expected: object,
  ) {
    const current = () => owns(expected) && entries.get(channel.name) === entry;
    if (!current() || !entry.send || entry.snapshot.status === "working") return;
    const { binding, key } = entry.snapshot;
    const send = entry.send;
    if (!binding || !key) return;
    publish(entry, { status: "working", binding, key });
    let refresh = false;
    try {
      const receipt = await controller.request((csrf) => send(csrf, key, binding), current);
      if (!current()) return;
      entry.send = undefined;
      publish(entry, { status: "succeeded", binding, key, receipt });
      refresh = true;
    } catch (error) {
      if (!current()) return;
      if (authorityLoss(error)) {
        entry.send = undefined;
        publish(entry, { status: "rejected", error });
        refresh = true;
      } else if (definitive(error) && !channel.name.startsWith("certificate-")) {
        entry.send = undefined;
        publish(entry, { status: "rejected", binding, key, error });
        refresh = true;
      } else {
        publish(entry, { status: "held", binding, key, error });
      }
    }
    if (refresh && current()) settled(entry.queryPrefix, owner.identity);
  }
  return {
    connect() {
      synchronize();
      const unsubscribe = controller.subscribe(synchronize);
      return () => { unsubscribe(); clear(); };
    },
    subscribe(listener: () => void) {
      listeners.add(listener);
      return () => { listeners.delete(listener); };
    },
    getOwner: () => owner,
    hasPending: () => owns(owner) && Array.from(entries.values()).some((entry) => !!entry.send),
    getSnapshot<B extends CommandBinding, R>(channel: CommandChannel<B, R>): CommandSnapshot<B, R> {
      if (!owns(owner)) return empty;
      return (entries.get(channel.name)?.snapshot ?? empty) as CommandSnapshot<B, R>;
    },
    getServerSnapshot: () => idle,
    run<B extends CommandBinding, R>(
      channel: CommandChannel<B, R>,
      expected: object,
      binding: B,
      send: Send<B, R>,
    ): CommandAdmission {
      if (!owns(expected)) return { accepted: false, reason: "session_changed" };
      const previous = entries.get(channel.name);
      if (previous?.send) return { accepted: false, reason: "occupied" };
      // Only these fixed channels can own private state, one unresolved command each.
      if (!["questions", "announcements", "followup.export", "followup.read", "notifications.preferences", "certificate-finalize", "certificate-family"].includes(channel.name))
        throw new Error("Unknown command channel");
      const original = freeze(structuredClone(binding));
      const entry: Entry = {
        snapshot: { status: "idle", binding: original, key: crypto.randomUUID() },
        send: send as Send<CommandBinding, unknown>,
        queryPrefix: channel.queryPrefix,
      };
      entries.set(channel.name, entry);
      void execute(channel, entry, expected);
      return { accepted: true };
    },
    retryOriginal<B extends CommandBinding, R>(channel: CommandChannel<B, R>, expected: object) {
      const entry = entries.get(channel.name);
      if (entry) return execute(channel, entry, expected);
      return Promise.resolve();
    },
    clearAuthority<B extends CommandBinding, R>(
      channel: CommandChannel<B, R>, expected: object, resourceIdentity: string,
    ) {
      const entry = entries.get(channel.name);
      if (!owns(expected) || entry?.snapshot.binding?.resourceIdentity !== resourceIdentity) return;
      entry.send = undefined;
      entry.snapshot = empty;
      entries.delete(channel.name);
      notify();
    },
  };
}
export type AccountCommandRegistry = ReturnType<typeof createAccountCommandRegistry>;
