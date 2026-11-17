"use client";
import { useId, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { z } from "zod";
import { ApiError } from "@/lib/api";
import {
  joinCredentialsSchema,
  type JoinCredentials,
  type LiveOperation,
} from "@/lib/live-contract";
import { useSession } from "./session-provider";
import { SessionGate, RequestError } from "./account";
import {
  useFinanceIdentity,
  FinanceError,
  FinanceEmpty,
  PageButtons,
  Status,
  words,
} from "./finance-controls";
import { UnavailableFeature } from "./staff";
import { Button } from "./ui/button";
import { Label } from "./ui/label";
import { Input } from "./ui/input";
import { Textarea } from "./ui/textarea";
export {
  FinanceEmpty as LiveEmpty,
  PageButtons,
  Status,
  words,
  FinanceError as LiveError,
};
export function useLiveIdentity() {
  const state = useFinanceIdentity();
  return { ...state, key: ["live", state.identity] };
}
export function LiveGate({
  children,
  staff = false,
  path,
}: {
  children: React.ReactNode;
  staff?: boolean;
  path: string;
}) {
  const { state } = useSession();
  const account =
    state.status === "authenticated" ? state.me.account : undefined;
  return (
    <SessionGate
      returnTo={path}
      roles={staff ? ["super_admin", "admin"] : undefined}
    >
      <LiveAvailability>
        <div key={`${account?.id}:${account?.role}:${account?.revision}`}>
          {children}
        </div>
      </LiveAvailability>
    </SessionGate>
  );
}
export function useLiveCapabilities() {
  const { controller } = useSession();
  return useQuery({
    queryKey: ["capabilities"],
    queryFn: () => controller.client.capabilities(),
  });
}
function LiveAvailability({ children }: { children: React.ReactNode }) {
  const caps = useLiveCapabilities();
  if (caps.isPending)
    return <p role="status">Checking classroom availability...</p>;
  if (caps.isError)
    return (
      <RequestError error={caps.error} retry={() => void caps.refetch()} />
    );
  if (!caps.data.scheduling)
    return (
      <UnavailableFeature
        title="Classes are not available yet."
        description="Class schedules and embedded access will appear when the protected service is ready. No live connection or recording is assumed."
      />
    );
  return children;
}
export function useLiveActions(
  reload: () => Promise<void>,
  restoredKey?: string,
  binding?: {
    resource_kind: LiveOperation["resource_kind"];
    resource_id?: string;
    kind?: LiveOperation["kind"];
    replacement_id?: string;
  },
) {
  const { controller, current, assertCurrent } = useLiveIdentity();
  const [working, setWorking] = useState(false),
    [heldKey, setHeldKey] = useState<string>(),
    [receipt, setReceipt] = useState<LiveOperation>(),
    [needsReload, setNeedsReload] = useState(false),
    [error, setError] = useState<unknown>();
  const lock = useRef(false),
    held = useRef<string | undefined>(undefined),
    expectedId = useRef<string | undefined>(undefined);
  const [resolved, setResolved] = useState(() => new Set<string>());
  const serverKey =
    restoredKey && !resolved.has(restoredKey) ? restoredKey : undefined;
  if (serverKey && !heldKey) setHeldKey(serverKey);
  const operationKey = heldKey ?? serverKey;
  const busy = working || !!operationKey || needsReload;
  async function reloadCurrent() {
    if (lock.current) return;
    lock.current = true;
    setWorking(true);
    try {
      await reload();
      assertCurrent();
      setNeedsReload(false);
    } catch (failure) {
      if (current()) {
        setError(failure);
        setNeedsReload(true);
      }
    } finally {
      lock.current = false;
      if (current()) setWorking(false);
    }
  }
  async function adopt(result: LiveOperation) {
    assertCurrent();
    const replacement = result.operation_id === binding?.replacement_id;
    const id =
      expectedId.current ??
      (replacement ? binding?.replacement_id : binding?.resource_id);
    if (
      (binding &&
        result.resource_kind !== null &&
        result.resource_kind !== binding.resource_kind) ||
      (id && result.resource_id !== null && result.resource_id !== id)
    )
      throw new ApiError("invalid_response");
    if (binding?.kind && binding.kind !== result.kind)
      throw new ApiError("invalid_response");
    if (replacement && result.kind !== "schedule_change")
      throw new ApiError("invalid_response");
    setReceipt(result);
    if (result.status === "pending") {
      held.current = result.operation_id;
      setHeldKey(result.operation_id);
      return;
    }
    setResolved((previous) => new Set([...previous, result.operation_id]));
    held.current = undefined;
    setHeldKey(undefined);
    setNeedsReload(true);
    await reload();
    assertCurrent();
    setNeedsReload(false);
  }
  async function run(
    send: (csrf: string, key: string) => Promise<LiveOperation>,
    preflight?: () => Promise<void>,
    newResource = false,
  ) {
    if (lock.current || held.current || busy) return;
    lock.current = true;
    setWorking(true);
    setError(undefined);
    setReceipt(undefined);
    let key: string | undefined,
      dispatched = false,
      received = false;
    try {
      assertCurrent();
      await preflight?.();
      assertCurrent();
      key = crypto.randomUUID();
      expectedId.current = newResource ? key : (binding?.resource_id ?? key);
      const result = await controller.request((csrf) => {
        assertCurrent();
        dispatched = true;
        return send(csrf, key!);
      });
      received = true;
      await adopt(result);
    } catch (failure) {
      if (current()) {
        setError(failure);
        if (
          received ||
          (failure instanceof ApiError && failure.code === "revision_conflict")
        )
          setNeedsReload(true);
        else if (
          dispatched &&
          !(failure instanceof ApiError && failure.status === 422)
        ) {
          held.current = key;
          setHeldKey(key);
        }
      }
    } finally {
      lock.current = false;
      if (current()) setWorking(false);
    }
  }
  async function check() {
    const key = held.current ?? operationKey;
    if (!key || lock.current) return;
    lock.current = true;
    setWorking(true);
    setError(undefined);
    try {
      const result = await controller.request(() =>
        controller.client.liveOperation(key),
      );
      assertCurrent();
      await adopt(result);
    } catch (failure) {
      if (current()) setError(failure);
    } finally {
      lock.current = false;
      if (current()) setWorking(false);
    }
  }
  return {
    run,
    check,
    reloadCurrent,
    working,
    busy,
    heldKey: operationKey,
    receipt,
    needsReload,
    error,
    report: setError,
  };
}
export type LiveActions = ReturnType<typeof useLiveActions>;
export function LiveFeedback({ actions }: { actions: LiveActions }) {
  return (
    <div className="space-y-4">
      {actions.heldKey && (
        <div className="rounded-lg border bg-secondary/40 p-5">
          <p role="status">
            This request is unresolved. New changes are held until the original
            request is checked.
          </p>
          <p className="mt-2 break-all text-xs">
            Request reference: {actions.heldKey}
          </p>
          <Button
            className="mt-4"
            variant="outline"
            disabled={actions.working}
            onClick={() => void actions.check()}
          >
            Check original request
          </Button>
        </div>
      )}
      {actions.receipt && actions.receipt.status !== "pending" && (
        <p role="status" className="rounded-lg border p-4">
          {actions.receipt.status === "rejected"
            ? "Request rejected. Review the current record before making another change."
            : "Request receipt confirmed. The current record determines provider readiness and permitted actions."}
        </p>
      )}
      {actions.error !== undefined && <FinanceError error={actions.error} />}
      {actions.needsReload && (
        <Button
          variant="outline"
          disabled={actions.working}
          onClick={() => void actions.reloadCurrent()}
        >
          Reload current record
        </Button>
      )}
    </div>
  );
}
export function LiveForm({
  title,
  children,
  actions,
  submit,
  onSubmit,
  disabled = false,
}: {
  title: string;
  children: React.ReactNode;
  actions: LiveActions;
  submit: string;
  onSubmit: (data: FormData) => void;
  disabled?: boolean;
}) {
  return (
    <form
      aria-label={title}
      className="surface space-y-5 p-6"
      onSubmit={(event) => {
        event.preventDefault();
        if (actions.busy || disabled) return;
        try {
          onSubmit(new FormData(event.currentTarget));
        } catch (failure) {
          actions.report(failure);
        }
      }}
    >
      <h3 className="font-display text-2xl">{title}</h3>
      <fieldset
        disabled={actions.busy || disabled}
        className="grid gap-5 sm:grid-cols-2"
      >
        {children}
        <div className="sm:col-span-2">
          <Button type="submit">{submit}</Button>
        </div>
      </fieldset>
    </form>
  );
}
export function LiveField({
  label,
  name,
  help,
  textarea = false,
  ...props
}: {
  label: string;
  name: string;
  help?: string;
  textarea?: boolean;
} & React.ComponentProps<"input">) {
  const id = useId();
  return (
    <div className="min-w-0 space-y-2">
      <Label htmlFor={id}>{label}</Label>
      {textarea ? (
        <Textarea
          id={id}
          name={name}
          required={props.required}
          defaultValue={props.defaultValue}
          aria-describedby={help ? `${id}-help` : undefined}
        />
      ) : (
        <Input
          id={id}
          name={name}
          {...props}
          aria-describedby={help ? `${id}-help` : undefined}
        />
      )}
      {help && (
        <p
          id={`${id}-help`}
          className="text-xs leading-5 text-muted-foreground"
        >
          {help}
        </p>
      )}
    </div>
  );
}
export const liveText = (form: FormData, key: string) =>
  String(form.get(key) ?? "");

const seq = z.number().int().positive().safe();
const baseEvent = {
  version: z.literal(1),
  nonce: z
    .string()
    .length(64)
    .regex(/^[0-9a-f]+$/),
  seq,
};
const frameEvent = z.discriminatedUnion("type", [
  z.strictObject({
    ...baseEvent,
    type: z.literal("workflow"),
    reason: z.enum(["interaction", "media"]),
  }),
  z.strictObject({
    ...baseEvent,
    type: z.literal("initialized"),
    view: z.enum(["component", "client"]),
  }),
  z.strictObject({ ...baseEvent, type: z.literal("joined") }),
  z.strictObject({ ...baseEvent, type: z.literal("left") }),
  z.strictObject({
    ...baseEvent,
    type: z.literal("error"),
    code: z.enum([
      "invalid_message",
      "invalid_state",
      "credentials_expired",
      "initialize_failed",
      "join_failed",
      "forbidden",
    ]),
  }),
  z.strictObject({
    ...baseEvent,
    type: z.literal("recording"),
    state: z.enum(["recording", "paused", "stopped", "unknown"]),
  }),
  z.strictObject({
    ...baseEvent,
    type: z.literal("participant"),
    user_id: seq,
    participant_uuid: z
      .string()
      .min(1)
      .refine(
        (s) =>
          new TextEncoder().encode(s).length <= 512 &&
          !/[\u0000-\u001f\u007f-\u009f]/u.test(s),
      )
      .nullable(),
    connected: z.boolean(),
  }),
  z.strictObject({
    ...baseEvent,
    type: z.literal("expelled"),
    user_id: seq,
    acknowledged: z.boolean(),
  }),
]);
export type FrameEvent = z.infer<typeof frameEvent>;
export type LiveFrame = ReturnType<typeof createLiveFrame>;
export function sdkView() {
  return navigator.maxTouchPoints > 0 ||
    /Android|iPhone|iPad|Mobile/i.test(navigator.userAgent)
    ? ("client" as const)
    : ("component" as const);
}
export function createLiveFrame(
  container: HTMLElement,
  view: "component" | "client",
  telemetry: (event: FrameEvent) => void,
) {
  const iframe = document.createElement("iframe");
  iframe.title = "Embedded classroom";
  iframe.src = `/live-sdk/frame.html?view=${view}`;
  iframe.allow = "camera; microphone; display-capture; fullscreen";
  iframe.referrerPolicy = "no-referrer";
  iframe.className = "min-h-[650px] w-full rounded-xl border bg-background";
  const nonce = [...crypto.getRandomValues(new Uint8Array(32))]
    .map((n) => n.toString(16).padStart(2, "0"))
    .join("");
  let port: MessagePort | undefined,
    connected = false,
    sending = 0,
    received = 0;
  let state:
    | "waiting"
    | "initializing"
    | "initialized"
    | "joining"
    | "joined"
    | "disposing"
    | "closed" = "waiting";
  let role: "student" | "host" | undefined,
    classId: string | undefined,
    revision: number | undefined;
  let finishReady!: () => void, rejectReady!: (error: Error) => void;
  let pending:
    | {
        type: "joined" | "expelled";
        userId?: number;
        resolve: (value: boolean) => void;
        reject: (error: Error) => void;
      }
    | undefined;
  let timer: ReturnType<typeof setTimeout>,
    disposal: ReturnType<typeof setTimeout> | undefined;
  const ready = new Promise<void>((resolve, reject) => {
    finishReady = resolve;
    rejectReady = reject;
  });
  const unavailable = () => new ApiError("classroom_unavailable");
  function send(type: string, payload = {}) {
    if (!port) throw unavailable();
    port.postMessage({ version: 1, nonce, seq: ++sending, type, ...payload });
  }
  function close() {
    if (state === "closed") return;
    state = "closed";
    role = undefined;
    classId = undefined;
    revision = undefined;
    clearTimeout(timer);
    clearTimeout(disposal);
    window.removeEventListener("message", connect);
    rejectReady(unavailable());
    pending?.reject(unavailable());
    pending = undefined;
    if (port) {
      port.onmessage = null;
      port.onmessageerror = null;
      port.close();
      port = undefined;
    }
    iframe.remove();
  }
  function dispose() {
    if (state === "closed" || state === "disposing") return;
    state = "disposing";
    role = undefined;
    clearTimeout(timer);
    window.removeEventListener("message", connect);
    rejectReady(unavailable());
    pending?.reject(unavailable());
    pending = undefined;
    try {
      if (port) send("dispose");
    } catch {
      close();
      return;
    }
    disposal = setTimeout(close, 5000);
  }
  function fail() {
    if (state !== "closed" && state !== "disposing")
      telemetry({
        version: 1,
        nonce,
        seq: Math.max(1, received),
        type: "error",
        code: "invalid_state",
      });
    rejectReady(unavailable());
    pending?.reject(unavailable());
    pending = undefined;
    dispose();
  }
  function receive(event: MessageEvent) {
    let parsed;
    try {
      if (new TextEncoder().encode(JSON.stringify(event.data)).length > 8192)
        return fail();
      parsed = frameEvent.safeParse(event.data);
    } catch {
      return fail();
    }
    if (
      !parsed.success ||
      parsed.data.nonce !== nonce ||
      parsed.data.seq <= received
    )
      return fail();
    const value = parsed.data;
    received = value.seq;
    if (value.type === "left") {
      close();
      telemetry(value);
      return;
    }
    if (state === "disposing" || state === "closed") return;
    if (value.type === "error") {
      fail();
      return;
    }
    if (value.type === "initialized") {
      if (state !== "initializing" || value.view !== view) return fail();
      clearTimeout(timer);
      state = "initialized";
      finishReady();
      return;
    }
    if (value.type === "joined") {
      if (state !== "joining" || pending?.type !== "joined") return fail();
      clearTimeout(timer);
      state = "joined";
      pending.resolve(true);
      pending = undefined;
      return;
    }
    if (value.type === "expelled") {
      if (
        state !== "joined" ||
        pending?.type !== "expelled" ||
        pending.userId !== value.user_id
      )
        return fail();
      clearTimeout(timer);
      pending.resolve(value.acknowledged);
      pending = undefined;
      return;
    }
    if (value.type === "workflow") {
      if (state === "joined") telemetry(value);
      return;
    }
    if (state === "joining" || state === "joined") telemetry(value);
  }
  function connect(event: MessageEvent) {
    if (
      connected ||
      state !== "waiting" ||
      event.source !== iframe.contentWindow ||
      event.origin !== location.origin ||
      !z
        .strictObject({ version: z.literal(1), type: z.literal("ready") })
        .safeParse(event.data).success
    )
      return;
    connected = true;
    const channel = new MessageChannel();
    port = channel.port1;
    port.onmessage = receive;
    port.onmessageerror = fail;
    port.start();
    state = "initializing";
    try {
      iframe.contentWindow!.postMessage(
        { version: 1, type: "connect", nonce },
        location.origin,
        [channel.port2],
      );
      send("initialize", { view });
    } catch {
      fail();
    }
  }
  window.addEventListener("message", connect);
  timer = setTimeout(fail, 30000);
  container.append(iframe);
  return {
    ready,
    dispose,
    isHost: () => state === "joined" && role === "host",
    matches: (id: string, version: number) =>
      state === "joined" && classId === id && revision === version,
    join(credentials: JoinCredentials) {
      const parsed = joinCredentialsSchema.safeParse(credentials);
      if (
        state !== "initialized" ||
        !parsed.success ||
        Date.parse(parsed.data.expires_at) <= Date.now()
      )
        return Promise.reject(unavailable());
      state = "joining";
      role = parsed.data.role;
      classId = parsed.data.class_id;
      revision = parsed.data.class_revision;
      return new Promise<boolean>((resolve, reject) => {
        pending = { type: "joined", resolve, reject };
        timer = setTimeout(fail, 30000);
        try {
          send("join", { credentials: parsed.data });
        } catch {
          fail();
        }
      });
    },
    expel(userId: number) {
      if (
        state !== "joined" ||
        role !== "host" ||
        pending ||
        !seq.safeParse(userId).success
      )
        return Promise.reject(unavailable());
      return new Promise<boolean>((resolve, reject) => {
        pending = { type: "expelled", userId, resolve, reject };
        timer = setTimeout(fail, 15000);
        try {
          send("expel", { user_id: userId });
        } catch {
          fail();
        }
      });
    },
  };
}
