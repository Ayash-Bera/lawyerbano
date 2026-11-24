"use client";
import Link from "next/link";
import { useEffect, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { ApiError } from "@/lib/api";
import { canonicalIdSchema } from "@/lib/identifiers";
import {
  removalRequestSchema,
  teachingRequestSchema,
  type LiveClass,
  type LivePermit,
  type Participant,
} from "@/lib/live-contract";
import { formatDate } from "@/lib/format";
import { RequestError } from "./account";
import { ClassChangeForms, liveBase, type LiveSpace } from "./live-schedule";
import {
  LiveGate,
  LiveEmpty,
  LiveError,
  LiveFeedback,
  LiveField,
  LiveForm,
  Status,
  createLiveFrame,
  sdkView,
  liveText,
  useLiveActions,
  useLiveCapabilities,
  useLiveIdentity,
  type FrameEvent,
  type LiveFrame,
} from "./live-controls";
import { Button } from "./ui/button";
import { NativeSelect, NativeSelectOption } from "./ui/native-select";
import { Label } from "./ui/label";

export function LiveClassPage({ id, space }: { id: string; space: LiveSpace }) {
  return (
    <LiveGate
      staff={space === "staff"}
      path={`${liveBase(space)}/schedule/${id}`}
    >
      {canonicalIdSchema.safeParse(id).success ? (
        <ClassDetail key={`${space}:${id}`} id={id} space={space} />
      ) : (
        <LiveEmpty>Class reference not found.</LiveEmpty>
      )}
    </LiveGate>
  );
}
function ClassDetail({ id, space }: { id: string; space: LiveSpace }) {
  const { controller, key } = useLiveIdentity();
  const [recovery, setRecovery] = useState<string>();
  const query = useQuery({
    queryKey: [...key, "class", id, space],
    queryFn: () =>
      controller.request(() =>
        controller.client.liveClass(id, space === "staff"),
      ),
    refetchInterval: 15000,
    refetchIntervalInBackground: false,
  });
  const reload = async () => {
    await query.refetch({ throwOnError: true });
  };
  const actions = useLiveActions(
    reload,
    recovery ??
      (query.data?.operation_status === "pending"
        ? (query.data.last_operation_id ?? undefined)
        : undefined),
    {
      resource_kind: "class",
      resource_id: id,
      replacement_id: query.data?.replacement_id ?? undefined,
    },
  );
  return (
    <div className="space-y-6">
      <Link className="text-sm underline" href={`${liveBase(space)}/schedule`}>
        Back to schedule
      </Link>
      <LiveFeedback actions={actions} />
      {query.isPending ? (
        <p role="status">Loading class...</p>
      ) : query.isError ? (
        <div className="space-y-4">
          <RequestError
            error={query.error}
            retry={() => void actions.reloadCurrent()}
          />
          <Button variant="outline" onClick={() => setRecovery(id)}>
            Recover original creation request
          </Button>
        </div>
      ) : (
        <>
          <ClassRecord
            key={`${query.data.id}:${query.data.revision}`}
            row={query.data}
            space={space}
            reload={reload}
          />
          {space === "staff" && (
            <ClassChangeForms row={query.data} actions={actions} />
          )}
          <Button
            variant="outline"
            disabled={actions.working}
            onClick={() => void actions.reloadCurrent()}
          >
            Refresh class
          </Button>
        </>
      )}
    </div>
  );
}
function ClassRecord({
  row,
  space,
  reload,
}: {
  row: LiveClass;
  space: LiveSpace;
  reload: () => Promise<void>;
}) {
  const [frame, setFrame] = useState<LiveFrame | null>(null);
  const staff = space === "staff";
  return (
    <div className="space-y-6">
      <section className="surface space-y-5 p-6 sm:p-8">
        <p className="eyebrow">Live classroom / Asia/Kolkata</p>
        <h2 className="font-display text-3xl">{row.title}</h2>
        <div className="flex flex-wrap gap-3">
          <Status value={row.state} />
          <Status value={row.teaching_state} />
        </div>
        <p className="text-sm">
          {formatDate(row.starts_at)} to {formatDate(row.ends_at)}
        </p>
        <dl className="grid gap-4 text-sm sm:grid-cols-3">
          <div>
            <dt>Purchased connections</dt>
            <dd>{row.capacity.purchased ?? "Not verified"}</dd>
          </div>
          <div>
            <dt>Entitled students</dt>
            <dd>{row.capacity.entitled_students ?? "Not verified"}</dd>
          </div>
          <div>
            <dt>Staff connections</dt>
            <dd>{row.capacity.staff_connections}</dd>
          </div>
        </dl>
        <p className="text-xs leading-6 text-muted-foreground">
          Capacity includes every connection. It is not an enrollment cap.
          Current access and meeting readiness determine entry.
        </p>
        {row.blockers.length > 0 && (
          <p role="status" className="rounded-lg border p-4 text-sm">
            This class has unresolved readiness checks. Current access or
            provider readiness is unavailable; refresh the class after the
            responsible operator resolves the checks.
          </p>
        )}
        <RecordingStatus row={row} />
        {row.replacement_id && (
          <Link
            className="underline"
            href={`${liveBase(space)}/schedule/${row.replacement_id}`}
          >
            View replacement class
          </Link>
        )}
      </section>
      <LiveConnection row={row} staff={staff} onFrame={setFrame} />
      <TeachingActivity row={row} staff={staff} frame={frame} reload={reload} />
    </div>
  );
}
export function RecordingStatus({ row }: { row: LiveClass }) {
  return (
    <div className="rounded-lg border p-4 text-sm">
      <p>
        Server recording evidence: <strong>{row.recording_status}</strong>
      </p>
      <p className="mt-2 text-xs text-muted-foreground">
        {row.recording_evidence_at
          ? `Observed ${formatDate(row.recording_evidence_at)}`
          : "No current server observation."}
      </p>
      {row.recording_status !== "recording" &&
        row.recording_status !== "completed" && (
          <p role="alert" className="mt-3 leading-6">
            Recording is not confirmed active. The instructor should check
            recording controls and contact support if evidence remains missing
            or paused. A browser callback does not prove a complete recording.
          </p>
        )}
    </div>
  );
}

type EntryPhase =
  | "idle"
  | "preparing"
  | "pending"
  | "denied"
  | "issued"
  | "uncertain"
  | "redeeming"
  | "joined"
  | "spent";
export function LiveConnection({
  row,
  staff,
  onFrame,
}: {
  row: LiveClass;
  staff: boolean;
  onFrame: (frame: LiveFrame | null) => void;
}) {
  const { controller, account, identity, current, assertCurrent } =
    useLiveIdentity();
  const caps = useLiveCapabilities();
  const container = useRef<HTMLDivElement>(null),
    frame = useRef<LiveFrame | null>(null),
    lock = useRef(false),
    generation = useRef(0);
  const notifyFrame = useRef(onFrame);
  const workflow = useRef<ReturnType<typeof controller.beginWorkflow> | null>(
    null,
  );
  function stopWorkflow() {
    workflow.current?.dispose();
    workflow.current = null;
  }
  useEffect(() => {
    notifyFrame.current = onFrame;
  }, [onFrame]);
  const original = useRef<{ key: string; purpose: "join" | "start" } | null>(
    null,
  );
  const [source, setSource] = useState<{
    key: string;
    purpose: "join" | "start";
  } | null>(null);
  const [phase, setPhase] = useState<EntryPhase>("idle"),
    [permit, setPermit] = useState<LivePermit>(),
    [error, setError] = useState<unknown>(),
    [telemetry, setTelemetry] = useState<string>();
  const deadline = useRef(0);
  const roleCanHost =
    account?.role === "super_admin" || account?.role === "instructor";
  const mayJoin =
    !caps.isError && caps.data?.live_classes &&
    row.allowed_actions.join &&
    account?.role !== "admin";
  const mayStart =
    !caps.isError && caps.data?.live_classes && row.allowed_actions.start && roleCanHost;
  const entryAllowed = !!(source ? source.purpose === "start" ? mayStart : mayJoin : mayJoin || mayStart);
  const [entryAccess, setEntryAccess] = useState(entryAllowed);
  if (entryAccess !== entryAllowed) {
    setEntryAccess(entryAllowed);
    if (!entryAllowed && ["issued", "redeeming", "joined"].includes(phase))
      setPhase("spent");
    if (!entryAllowed && phase === "preparing")
      setPhase(source ? "uncertain" : "idle");
  }
  useEffect(
    () => () => {
      generation.current++;
      stopWorkflow();
      frame.current?.dispose();
      frame.current = null;
      notifyFrame.current(null);
    },
    [identity, row.id, row.revision],
  );
  useEffect(() => {
    if (
      caps.isError || (caps.data && (source ? !entryAllowed : !mayJoin && !mayStart))
    ) {
      generation.current++;
      stopWorkflow();
      frame.current?.dispose();
      frame.current = null;
      notifyFrame.current(null);
    }
  }, [caps.data, caps.isError, mayJoin, mayStart, source, entryAllowed]);
  function valid(version: number) {
    assertCurrent();
    if (version !== generation.current)
      throw new ApiError("session_stale", 401);
  }
  async function fresh(purpose: "join" | "start", version: number) {
    const started = performance.now();
    const value = await controller.request(() =>
      controller.client.liveClass(row.id, staff),
    );
    valid(version);
    const capability = await controller.client.capabilities();
    valid(version);
    if (
      value.revision !== row.revision ||
      !capability.live_classes ||
      !value.allowed_actions[purpose] ||
      (purpose === "start" && !roleCanHost) ||
      account?.role === "admin"
    )
      throw new ApiError("class_access_changed", 409);
    return { row: value, started };
  }
  async function initialize(version: number) {
    if (frame.current) return;
    if (!container.current || !navigator.mediaDevices?.getUserMedia)
      throw new ApiError("media_unavailable");
    const next = createLiveFrame(
      container.current,
      sdkView(),
      (event: FrameEvent) => {
        if (
          !current() ||
          version !== generation.current ||
          frame.current !== next
        )
          return;
        if (event.type === "recording") setTelemetry(event.state);
        if (event.type === "workflow" && next.matches(row.id, row.revision))
          void workflow.current?.signal(event.reason);
        if (event.type === "left" || event.type === "error") {
          dispose();
          if (event.type === "error")
            setError(new ApiError("classroom_unavailable"));
        }
      },
    );
    frame.current = next;
    await next.ready;
    valid(version);
  }
  function adopt(
    value: LivePermit,
    clock: { row: LiveClass; started: number },
  ) {
    deadline.current =
      clock.started +
      Date.parse(value.expires_at) -
      Date.parse(clock.row.server_now);
    setPermit(value);
    setPhase(
      value.status === "pending" || value.status === "denied"
        ? value.status
        : value.status === "issued" && performance.now() < deadline.current
          ? "issued"
          : "spent",
    );
  }
  async function prepare(purpose: "join" | "start", replace = false) {
    if (lock.current || (original.current && !replace)) return;
    lock.current = true;
    setError(undefined);
    setPhase("preparing");
    const version = generation.current;
    try {
      await fresh(purpose, version);
      valid(version);
      if (replace) {
        stopWorkflow();
        frame.current?.dispose();
        frame.current = null;
        notifyFrame.current(null);
        original.current = null;
        setSource(null);
        setPermit(undefined);
      }
      await initialize(version);
      valid(version);
      const clock = await fresh(purpose, version);
      valid(version);
      const key = crypto.randomUUID();
      original.current = { key, purpose };
      setSource({ key, purpose });
      const value = await controller.request((csrf) => {
        valid(version);
        return controller.client.issueLivePermit(
          csrf,
          row.id,
          { expected_revision: row.revision, purpose },
          key,
        );
      });
      valid(version);
      adopt(value, clock);
    } catch (failure) {
      if (current() && version === generation.current) {
        setError(failure);
        setPhase(original.current ? "uncertain" : "idle");
        stopWorkflow();
        frame.current?.dispose();
        frame.current = null;
      }
    } finally {
      lock.current = false;
    }
  }
  async function checkPermit() {
    const source = original.current;
    if (!source || lock.current) return;
    lock.current = true;
    setError(undefined);
    const version = generation.current;
    try {
      await fresh(source.purpose, version);
      await initialize(version);
      valid(version);
      const clock = await fresh(source.purpose, version);
      const value = await controller.request(() =>
        controller.client.livePermit(
          source.key,
          row.id,
          row.revision,
          source.purpose,
        ),
      );
      valid(version);
      adopt(value, clock);
    } catch (failure) {
      if (current() && version === generation.current) setError(failure);
    } finally {
      lock.current = false;
    }
  }
  async function enter() {
    const source = original.current;
    if (
      !source ||
      phase !== "issued" ||
      permit?.status !== "issued" ||
      lock.current
    )
      return;
    lock.current = true;
    setError(undefined);
    const version = generation.current;
    let dispatched = false;
    try {
      await fresh(source.purpose, version);
      valid(version);
      if (performance.now() >= deadline.current || !frame.current) {
        setPhase("spent");
        throw new ApiError("permit_expired", 410);
      }
      setPhase("redeeming");
      const credentials = await controller.request((csrf) => {
        valid(version);
        dispatched = true;
        return controller.client.redeemLivePermit(
          csrf,
          source.key,
          row.id,
          row.revision,
          source.purpose === "start" ? "host" : "student",
        );
      });
      valid(version);
      if (performance.now() >= deadline.current || !frame.current)
        throw new ApiError("permit_expired", 410);
      const joined = await frame.current.join(credentials);
      valid(version);
      if (!joined) throw new ApiError("classroom_unavailable");
      if (!account || !frame.current)
        throw new ApiError("session_changed", 401);
      workflow.current = controller.beginWorkflow({
        account_id: account.id,
        role: account.role,
        revision: account.revision,
        instance: frame.current,
      });
      setPhase("joined");
      notifyFrame.current(frame.current);
    } catch (failure) {
      if (current() && version === generation.current) {
        setError(failure);
        if (
          dispatched ||
          (failure instanceof ApiError && [409, 410].includes(failure.status))
        )
          setPhase("spent");
        stopWorkflow();
        frame.current?.dispose();
        frame.current = null;
        notifyFrame.current(null);
      }
    } finally {
      lock.current = false;
    }
  }
  function dispose() {
    generation.current++;
    stopWorkflow();
    const previous = frame.current;
    frame.current = null;
    previous?.dispose();
    notifyFrame.current(null);
    setPhase((previous) =>
      original.current
        ? previous === "pending" || previous === "denied"
          ? previous
          : previous === "uncertain" || previous === "preparing"
            ? "uncertain"
            : "spent"
        : "idle",
    );
  }
  return (
    <section className="surface space-y-5 p-6">
      <h3 className="font-display text-2xl">Join in your browser</h3>
      <p className="text-sm leading-7 text-muted-foreground">
        Camera and microphone require browser permission. Use a desktop browser
        for screen sharing. Mobile and tablet controls are limited, and
        backgrounding the page can interrupt media. There is no native-app
        fallback.
      </p>
      {(caps.isError || !caps.data?.live_classes) && (
        <p role="status">Embedded class entry is unavailable.</p>
      )}
      {caps.data?.live_classes && !caps.isError && !mayJoin && !mayStart && (
        <p role="status">Class entry is not available with your current access.</p>
      )}
      {phase === "idle" && (mayJoin || mayStart) && (
        <div className="rounded-lg border p-4 text-sm leading-7">
          <p>
            If an earlier entry attempt is unresolved, recover its original
            reference first. Reloading this page cannot determine that outcome.
            Permits have a 60-second lifetime, and a previous connection may
            remain active after expiry. A fresh attempt requires a current
            server check and does not settle the earlier attempt.
          </p>
          <form
            className="mt-4 grid gap-4 sm:grid-cols-2"
            aria-label="Recover previous permit"
            onSubmit={(event) => {
              event.preventDefault();
              if (lock.current) return;
              try {
                const form = new FormData(event.currentTarget),
                  key = canonicalIdSchema.parse(liveText(form, "reference")),
                  purpose = liveText(form, "purpose");
                if (
                  (purpose !== "join" && purpose !== "start") ||
                  (purpose === "start" && !roleCanHost)
                )
                  throw new ApiError("invalid_request");
                original.current = { key, purpose };
                setSource({ key, purpose });
                setPhase("uncertain");
                void checkPermit();
              } catch (failure) {
                setError(failure);
              }
            }}
          >
            <LiveField
              name="reference"
              label="Original permit reference"
              required
            />
            <div className="space-y-2">
              <Label htmlFor="permit-purpose">Original entry purpose</Label>
              <NativeSelect
                id="permit-purpose"
                name="purpose"
                defaultValue={mayStart ? "start" : "join"}
              >
                {mayJoin && (
                  <NativeSelectOption value="join">
                    Student entry
                  </NativeSelectOption>
                )}
                {mayStart && (
                  <NativeSelectOption value="start">
                    Host entry
                  </NativeSelectOption>
                )}
              </NativeSelect>
            </div>
            <Button type="submit" variant="outline">
              Recover original permit
            </Button>
          </form>
        </div>
      )}
      {phase === "idle" && (
        <div className="flex flex-wrap gap-3">
          {mayJoin && (
            <Button onClick={() => void prepare("join")}>
              Prepare student entry
            </Button>
          )}
          {mayStart && (
            <Button onClick={() => void prepare("start")}>
              Prepare host entry
            </Button>
          )}
        </div>
      )}
      {phase === "preparing" && (
        <p role="status">Preparing the embedded classroom...</p>
      )}
      {source && (
        <p className="break-all text-xs">Permit reference: {source.key}</p>
      )}
      {(phase === "uncertain" || phase === "pending") && (
        <div className="space-y-3">
          <p role="status" className="text-sm">
            {phase === "pending"
              ? "The original permit request is pending. It cannot be redeemed yet."
              : "The original permit request is unresolved. No replacement is issued automatically."}
          </p>
          <Button variant="outline" onClick={() => void checkPermit()}>
            Check original permit
          </Button>
        </div>
      )}
      {phase === "issued" && entryAllowed && (
        <div className="space-y-3">
          <p className="text-sm">
            Entry is ready for this class revision. The permit expires{" "}
            {permit ? formatDate(permit.expires_at) : "shortly"}.
          </p>
          <Button onClick={() => void enter()}>Enter this class</Button>
        </div>
      )}
      {phase === "redeeming" && (
        <p role="status">Opening the current class...</p>
      )}
      {phase === "joined" && entryAllowed && <p role="status">Connected in this browser</p>}
      {(phase === "spent" || phase === "denied") && (
        <div className="space-y-3">
          {phase === "denied" && (
            <p role="status" className="text-sm">
              This permit was denied. It cannot be redeemed.
            </p>
          )}
          <p role="status" className="text-sm leading-7">
            This entry attempt cannot be repeated. An existing provider
            connection may remain active. Closing this view does not end the
            meeting or prove remote disconnection.
          </p>
          {source && (source.purpose === "start" ? mayStart : mayJoin) && (
            <Button
              variant="outline"
              onClick={() => void prepare(source!.purpose, true)}
            >
              Request a new permit explicitly
            </Button>
          )}
        </div>
      )}
      {error !== undefined && <LiveError error={error} />}
      {telemetry && (
        <p className="text-sm">
          Local browser recording callback: {telemetry}. Server evidence remains
          authoritative.
        </p>
      )}
      <div ref={container} />
      {phase !== "idle" && (
        <Button variant="outline" onClick={dispose}>
          Close local classroom view
        </Button>
      )}
    </section>
  );
}

function TeachingActivity({
  row,
  staff,
  frame,
  reload,
}: {
  row: LiveClass;
  staff: boolean;
  frame: LiveFrame | null;
  reload: () => Promise<void>;
}) {
  const { controller, key, account } = useLiveIdentity();
  const caps = useLiveCapabilities();
  const host =
    account?.role === "super_admin" || account?.role === "instructor";
  const activity = useQuery({
    queryKey: [...key, "activity", row.id, row.revision],
    queryFn: () =>
      controller.request(() => controller.client.liveActivity(row.id)),
    refetchInterval: 15000,
    refetchIntervalInBackground: false,
  });
  const actions = useLiveActions(
    reload,
    row.operation_status === "pending"
      ? (row.last_operation_id ?? undefined)
      : undefined,
    { resource_kind: "class", resource_id: row.id },
  );
  const teaching =
    row.teaching_state === "not_started"
      ? ["start"]
      : row.teaching_state === "teaching"
        ? ["pause", "end"]
        : row.teaching_state === "paused"
          ? ["resume", "end"]
          : [];
  return (
    <section className="space-y-5">
      <div className="surface space-y-4 p-6">
        <h3 className="font-display text-2xl">
          Teaching and attendance evidence
        </h3>
        <p className="text-sm leading-7 text-muted-foreground">
          Preparation is not teaching time. These explicit teaching boundaries
          record the class interval; they do not start or end the provider
          meeting. Attendance identities are established by server evidence,
          never by a matching display name.
        </p>
        {activity.isPending ? (
          <p role="status">Loading class evidence...</p>
        ) : activity.isError ? (
          <RequestError
            error={activity.error}
            retry={() => void activity.refetch()}
          />
        ) : activity.data.class_revision !== row.revision ? (
          <p role="status">
            Class evidence changed. Refresh the class before taking action.
          </p>
        ) : (
          <>
            <p className="text-sm">
              {activity.data.boundaries.length} recorded teaching boundaries.{" "}
              {
                activity.data.incidents.filter(
                  (incident) => incident.status !== "resolved",
                ).length
              }{" "}
              unresolved incidents.
            </p>
            {host && (
              <div className="space-y-4">
                {activity.data.participants.map((participant) => (
                  <ParticipantRemoval
                    key={participant.id}
                    row={row}
                    staff={staff}
                    participant={participant}
                    frame={frame}
                    reload={async () => {
                      await activity.refetch({ throwOnError: true });
                      await reload();
                    }}
                    enabled={
                      !!caps.data?.live_classes && row.allowed_actions.teach
                    }
                  />
                ))}
              </div>
            )}
          </>
        )}
      </div>
      {host &&
        caps.data?.live_classes &&
        row.allowed_actions.teach &&
        teaching.length > 0 && (
          <>
            <LiveFeedback actions={actions} />
            <LiveForm
              title="Record a teaching boundary"
              submit="Record teaching boundary"
              actions={actions}
              onSubmit={(form) => {
                const body = teachingRequestSchema.parse({
                  expected_revision: row.revision,
                  action: liveText(form, "action"),
                  reason: liveText(form, "reason"),
                });
                if (!teaching.includes(body.action))
                  throw new ApiError("invalid_request");
                void actions.run((csrf, key) =>
                  controller.client.changeTeaching(csrf, row.id, body, key),
                );
              }}
            >
              <div className="space-y-2">
                <Label htmlFor="teaching-action">Teaching action</Label>
                <NativeSelect id="teaching-action" name="action">
                  {teaching.map((action) => (
                    <NativeSelectOption key={action} value={action}>
                      {action}
                    </NativeSelectOption>
                  ))}
                </NativeSelect>
              </div>
              <LiveField
                name="reason"
                label="Teaching reason"
                textarea
                required
              />
            </LiveForm>
          </>
        )}
    </section>
  );
}
export function ParticipantRemoval({
  row,
  staff,
  participant,
  frame,
  reload,
  enabled,
}: {
  row: LiveClass;
  staff: boolean;
  participant: Participant;
  frame: LiveFrame | null;
  reload: () => Promise<void>;
  enabled: boolean;
}) {
  const { controller, assertCurrent, current } = useLiveIdentity();
  const [restored, setRestored] = useState<string>();
  const request = useLiveActions(reload, restored, {
    resource_kind: "participant",
    resource_id: participant.id,
    kind: "removal_request",
  });
  const evidence = useLiveActions(reload, undefined, {
    resource_kind: "participant",
    resource_id: participant.id,
    kind: "removal_evidence",
  });
  const [dispatching, setDispatching] = useState(false),
    [outcome, setOutcome] = useState<"sdk_acknowledged" | "sdk_failed">(),
    [failure, setFailure] = useState<unknown>();
  const lock = useRef(false);
  const known =
    participant.binding_status === "bound" && participant.account_id !== null;
  const confirmed =
    request.receipt?.status === "confirmed"
      ? request.receipt.operation_id
      : undefined;
  async function expel() {
    if (
      lock.current ||
      !confirmed ||
      !frame?.isHost() ||
      !frame.matches(row.id, row.revision)
    )
      return;
    lock.current = true;
    setDispatching(true);
    setFailure(undefined);
    try {
      const start = performance.now();
      const currentRow = await controller.request(() =>
        controller.client.liveClass(row.id, staff),
      );
      assertCurrent();
      if (
        currentRow.revision !== row.revision ||
        !currentRow.allowed_actions.teach ||
        !frame.matches(row.id, row.revision)
      )
        throw new ApiError("class_access_changed", 409);
      const authorization = await controller.request((csrf) =>
        controller.client.authorizeLiveRemoval(
          csrf,
          row.id,
          confirmed,
          participant.id,
          row.revision,
          participant.occurrence_id,
        ),
      );
      assertCurrent();
      if (
        performance.now() >=
          start +
            Date.parse(authorization.expires_at) -
            Date.parse(currentRow.server_now) ||
        !frame.isHost() ||
        !frame.matches(row.id, row.revision)
      )
        throw new ApiError("removal_authorization_expired");
      const acknowledged = await frame.expel(authorization.sdk_user_id);
      assertCurrent();
      setOutcome(acknowledged ? "sdk_acknowledged" : "sdk_failed");
    } catch (error) {
      if (current()) setFailure(error);
    } finally {
      lock.current = false;
      if (current()) setDispatching(false);
    }
  }
  return (
    <div className="rounded-lg border p-4 text-sm">
      <p className="break-all">Participant reference: {participant.id}</p>
      <p className="mt-2">
        Identity: {known ? "Bound to a current account" : "Unresolved"}.
        Connection:{" "}
        {participant.connected
          ? "Observed connected"
          : "Not currently observed connected"}
        .
      </p>
      <p className="mt-2">
        Removal evidence:{" "}
        {participant.removal_status === "confirmed"
          ? "Provider-confirmed removal"
          : "Not confirmed by provider evidence"}
        .
      </p>
      {enabled &&
        participant.connected &&
        participant.removal_status !== "confirmed" && (
          <div className="mt-4 space-y-4">
            <LiveFeedback actions={request} />
            <LiveFeedback actions={evidence} />
            {!confirmed && participant.removal_status === "none" && (
              <LiveForm
                title={`Request participant removal ${participant.id}`}
                submit="Request removal"
                actions={request}
                onSubmit={(form) => {
                  const body = removalRequestSchema.parse({
                    expected_revision: row.revision,
                    participant_id: participant.id,
                    reason: liveText(form, "reason"),
                  });
                  void request.run((csrf, key) =>
                    controller.client.requestLiveRemoval(
                      csrf,
                      row.id,
                      body,
                      key,
                    ),
                  );
                }}
              >
                <LiveField
                  name="reason"
                  label="Removal reason"
                  textarea
                  required
                />
              </LiveForm>
            )}
            {!confirmed &&
              participant.removal_status !== "none" &&
              !request.heldKey && (
                <form
                  className="space-y-3"
                  aria-label="Recover removal request"
                  onSubmit={(event) => {
                    event.preventDefault();
                    try {
                      setRestored(
                        canonicalIdSchema.parse(
                          liveText(
                            new FormData(event.currentTarget),
                            "reference",
                          ),
                        ),
                      );
                    } catch {
                      setFailure(new ApiError("invalid_request"));
                    }
                  }}
                >
                  <p role="status">
                    Removal remains unresolved. Recover the original request
                    reference before taking another action.
                  </p>
                  <LiveField
                    name="reference"
                    label="Original removal request reference"
                    required
                  />
                  <Button type="submit" variant="outline">
                    Recover original removal
                  </Button>
                </form>
              )}
            {confirmed && !outcome && (
              <Button
                variant="outline"
                disabled={
                  dispatching ||
                  !frame?.isHost() ||
                  !frame.matches(row.id, row.revision)
                }
                onClick={() => void expel()}
              >
                Authorize removal in this host view
              </Button>
            )}
            {outcome && (
              <>
                <p role="status">
                  {outcome === "sdk_acknowledged"
                    ? "The browser SDK acknowledged the command."
                    : "The browser SDK did not acknowledge removal."}{" "}
                  Remote removal remains unconfirmed until server evidence
                  arrives.
                </p>
                <Button
                  variant="outline"
                  disabled={evidence.busy || !!evidence.receipt}
                  onClick={() =>
                    void evidence.run((csrf, key) =>
                      controller.client.recordLiveRemoval(
                        csrf,
                        row.id,
                        confirmed!,
                        {
                          expected_revision: row.revision,
                          participant_id: participant.id,
                          outcome,
                        },
                        key,
                      ),
                    )
                  }
                >
                  Record browser removal evidence
                </Button>
              </>
            )}
            {failure !== undefined && <LiveError error={failure} />}
          </div>
        )}
    </div>
  );
}
