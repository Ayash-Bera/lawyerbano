"use client";

import { useEffect, useRef, useState } from "react";
import { ApiError } from "@/lib/api";
import {
  configuredPlayerOrigin, safePlayerURL, STREAM_CONTROLLER_URL,
  type Recording, type RecordingPart,
} from "@/lib/media-contract";
import { useSession } from "./session-provider";
import { Button } from "./ui/button";

export interface StreamController {
  currentTime: number;
  readonly paused: boolean;
  readonly duration: number;
  play(): Promise<void>;
  pause(): void;
  addEventListener(name: string, listener: () => void): void;
  removeEventListener(name: string, listener: () => void): void;
}
type StreamFactory = (frame: HTMLIFrameElement) => StreamController;
type Phase = "idle" | "loading" | "playing" | "renewing" | "denied" | "unavailable" | "recovery_pending";
type Position = { seconds: number; paused: boolean };
type Props = {
  recording: Recording;
  part: RecordingPart;
  playerOrigin: string | null;
  networkEnabled?: boolean;
};

export function RecordingPlayer(props: Props) {
  const { state } = useSession();
  const account = state.status === "authenticated" ? state.me.account : null;
  const identity = account ? `${account.id}:${account.role}:${account.revision}` : "";
  const origin = configuredPlayerOrigin(props.playerOrigin);
  if (!account) return <p role="status">Sign in again to play this recording.</p>;
  if (!props.networkEnabled || !origin)
    return <p role="status">Recording playback is not available yet.</p>;
  if (!props.recording.visible || !props.recording.allowed_actions.play || !props.part.allowed_actions.play || !props.recording.expires_at ||
    Date.parse(props.recording.expires_at) <= Date.parse(props.recording.server_now) ||
    !props.recording.parts.some((part) => part.id === props.part.id && part.generation === props.part.generation && part.allowed_actions.play))
    return <p role="status">This recording part is not available to play.</p>;
  return <PlayerPosition key={`${identity}:${props.recording.id}:${props.part.id}`} {...props} origin={origin} identity={identity} />;
}

function PlayerPosition(props: Props & { origin: string; identity: string }) {
  const [position] = useState<Position>(() => ({ seconds: 0, paused: false }));
  const key = `${props.recording.revision}:${props.part.generation}:${props.origin}:${!!props.networkEnabled}:${props.part.allowed_actions.play}:${props.recording.visible}:${props.recording.expires_at}`;
  return <PlaybackSession key={key} {...props} position={position} />;
}

function PlaybackSession({ recording, part, origin, identity, position }: Props & {
  origin: string; identity: string; position: Position;
}) {
  const { controller } = useSession();
  const container = useRef<HTMLDivElement>(null);
  const [phase, setPhase] = useState<Phase>("idle");
  const [paused, setPaused] = useState(position.paused);
  const [needsResume, setNeedsResume] = useState(false);
  const runtime = useRef({
    alive: false, version: 0, pending: false, deadline: 0,
    frame: null as HTMLIFrameElement | null,
    player: null as StreamController | null,
    factory: null as StreamFactory | null,
    script: null as HTMLScriptElement | null,
    cancelLoad: null as (() => void) | null,
    listeners: [] as [string, () => void][],
    expiry: undefined as ReturnType<typeof setTimeout> | undefined,
    renewal: undefined as ReturnType<typeof setTimeout> | undefined,
    startup: undefined as ReturnType<typeof setTimeout> | undefined,
    workflow: null as ReturnType<typeof controller.beginWorkflow> | null,
    lastTime: 0, lastTick: 0, seeking: false,
  });
  function sameSession() {
    const next = controller.getSnapshot();
    return next.status === "authenticated" &&
      `${next.me.account.id}:${next.me.account.role}:${next.me.account.revision}` === identity;
  }
  function current(version: number) {
    return runtime.current.alive && runtime.current.version === version && sameSession();
  }
  function savePosition() {
    const player = runtime.current.player;
    if (!player) return;
    try {
      if (Number.isFinite(player.currentTime) && player.currentTime >= 0) position.seconds = player.currentTime;
      if (typeof player.paused === "boolean") position.paused = player.paused;
    } catch { /* Keep the last observed position when a frame has gone away. */ }
  }
  function disposePlayer() {
    const r = runtime.current;
    savePosition();
    const player = r.player;
    r.player = null;
    r.workflow?.dispose();
    r.workflow = null;
    if (player) {
      for (const [name, listener] of r.listeners) {
        try { player.removeEventListener(name, listener); } catch { /* The instance fence also rejects late events. */ }
      }
      try { player.pause(); } catch { /* Removing the frame is the final local stop. */ }
    }
    r.listeners = [];
    r.frame?.remove();
    r.frame = null;
    clearTimeout(r.startup);
  }
  function dispose(clearFactory = true) {
    const r = runtime.current;
    clearTimeout(r.expiry);
    clearTimeout(r.renewal);
    disposePlayer();
    r.cancelLoad?.();
    r.cancelLoad = null;
    if (clearFactory) {
      r.script?.remove();
      r.script = null;
      r.factory = null;
    }
  }
  function stop(next: Phase) {
    const r = runtime.current;
    r.version++;
    r.pending = false;
    r.deadline = 0;
    dispose();
    if (r.alive) {
      setNeedsResume(false);
      setPhase(next);
    }
  }
  useEffect(() => {
    const r = runtime.current;
    r.alive = true;
    const unsubscribe = controller.subscribe(() => {
      if (!sameSession()) stop("denied");
    });
    return () => {
      r.alive = false;
      r.version++;
      r.pending = false;
      unsubscribe();
      dispose();
    };
    // This session is keyed by account, recording revision, part and generation.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  function loadController(version: number): Promise<StreamFactory> {
    const r = runtime.current;
    if (r.factory) return Promise.resolve(r.factory);
    return new Promise((resolve, reject) => {
      const script = document.createElement("script");
      script.src = STREAM_CONTROLLER_URL;
      script.async = true;
      script.referrerPolicy = "no-referrer";
      r.script = script;
      let finished = false;
      const finish = (factory?: StreamFactory) => {
        if (finished) return;
        finished = true;
        script.onload = null;
        script.onerror = null;
        r.cancelLoad = null;
        if (factory && current(version)) {
          r.factory = factory;
          resolve(factory);
        } else {
          script.remove();
          reject(new ApiError("playback_unavailable"));
        }
      };
      r.cancelLoad = () => finish();
      script.onload = () => {
        const factory = (window as Window & { Stream?: StreamFactory }).Stream;
        finish(typeof factory === "function" ? factory : undefined);
      };
      script.onerror = () => finish();
      document.head.append(script);
    });
  }

  function resume() {
    const r = runtime.current, version = r.version, player = r.player;
    if (!current(version) || !player || performance.now() >= r.deadline) {
      if (r.alive) stop("unavailable");
      return;
    }
    setNeedsResume(false);
    void Promise.resolve().then(() => {
      if (!current(version) || r.player !== player || performance.now() >= r.deadline) return;
      return player.play();
    }).then(() => {
      if (current(version) && r.player === player && performance.now() < r.deadline) {
        position.paused = false;
        setPaused(false);
      }
    }).catch(() => {
      if (current(version) && r.player === player) {
        position.paused = true;
        setPaused(true);
        setNeedsResume(true);
      }
    });
  }

  async function issue(renewal = false) {
    const r = runtime.current;
    if (!r.alive || r.pending || !sameSession()) return;
    r.pending = true;
    const version = ++r.version;
    const started = performance.now();
    savePosition();
    setPhase(renewal ? "renewing" : "loading");
    setNeedsResume(false);
    try {
      const grant = await controller.request((csrf) => controller.client.recordingPlayback(csrf, recording.id, {
        expected_revision: recording.revision, part_id: part.id, expected_generation: part.generation,
      }), () => current(version));
      if (!current(version)) return;
      const deadline = started + Date.parse(grant.expires_at) - Date.parse(grant.server_now);
      const renewAt = started + Date.parse(grant.renew_after) - Date.parse(grant.server_now);
      if (!safePlayerURL(grant.player_url, origin) || !recording.expires_at ||
        Date.parse(grant.expires_at) > Date.parse(recording.expires_at) || deadline <= performance.now())
        throw new ApiError("invalid_response");
      savePosition();
      clearTimeout(r.expiry);
      clearTimeout(r.renewal);
      disposePlayer();
      r.deadline = deadline;
      r.expiry = setTimeout(() => {
        if (r.alive && r.deadline === deadline) stop("unavailable");
      }, Math.max(0, deadline - performance.now()));
      r.startup = setTimeout(() => {
        if (current(version)) stop("unavailable");
      }, Math.min(15_000, Math.max(0, deadline - performance.now())));
      const factory = await loadController(version);
      if (!current(version) || performance.now() >= deadline || !container.current) return;
      const frame = document.createElement("iframe");
      frame.title = "Recording player";
      frame.referrerPolicy = "no-referrer";
      frame.allow = "autoplay; fullscreen; picture-in-picture; encrypted-media";
      frame.allowFullscreen = true;
      frame.className = "aspect-video w-full border-0";
      frame.src = grant.player_url;
      r.frame = frame;
      container.current.append(frame);
      const player = factory(frame);
      if (typeof player.addEventListener !== "function" || typeof player.removeEventListener !== "function" ||
        typeof player.play !== "function" || typeof player.pause !== "function")
        throw new ApiError("playback_unavailable");
      r.player = player;
      const validPlayer = () => current(version) && r.player === player && performance.now() < deadline;
      const snapshot = controller.getSnapshot();
      if (snapshot.status !== "authenticated") throw new ApiError("authentication_required", 401);
      r.workflow = controller.beginWorkflow({
        account_id: snapshot.me.account.id, role: snapshot.me.account.role,
        revision: snapshot.me.account.revision, instance: {},
      });
      const listen = (name: string, work: () => void) => {
        const listener = () => {
          if (!validPlayer()) return;
          try { work(); } catch { stop("unavailable"); }
        };
        r.listeners.push([name, listener]);
        player.addEventListener(name, listener);
      };
      let restored = false;
      const restore = () => {
        if (restored) return;
        restored = true;
        clearTimeout(r.startup);
        const duration = player.duration;
        const seconds = Number.isFinite(duration) && duration > 0
          ? Math.min(position.seconds, Math.max(0, duration - 0.1)) : position.seconds;
        player.currentTime = Math.max(0, seconds);
        r.lastTime = Math.max(0, seconds);
        r.lastTick = performance.now();
        r.seeking = false;
        setPaused(position.paused);
        setPhase("playing");
        r.renewal = setTimeout(() => {
          if (current(version) && performance.now() < deadline) void issue(true);
        }, Math.max(1000, renewAt - performance.now()));
        if (position.paused) player.pause();
        else void player.play().catch(() => {
          if (validPlayer()) {
            position.paused = true;
            setPaused(true);
            setNeedsResume(true);
          }
        });
      };
      listen("loadedmetadata", restore);
      listen("canplay", restore);
      listen("pause", () => {
        position.paused = true;
        setPaused(true);
        r.lastTick = performance.now();
        r.lastTime = player.currentTime;
      });
      listen("play", () => { position.paused = false; setPaused(false); setNeedsResume(false); });
      listen("seeking", () => { r.seeking = true; });
      listen("seeked", () => {
        r.seeking = false;
        r.lastTime = player.currentTime;
        r.lastTick = performance.now();
        savePosition();
      });
      listen("timeupdate", () => {
        const now = performance.now(), seconds = player.currentTime;
        const elapsed = (now - r.lastTick) / 1000, advance = seconds - r.lastTime;
        if (restored && !r.seeking && !player.paused && Number.isFinite(seconds) &&
          elapsed > 0 && elapsed <= 10 && advance > 0 && advance <= elapsed * 4 + 0.25)
          void r.workflow?.signal("media");
        r.lastTime = seconds;
        r.lastTick = now;
        savePosition();
      });
      listen("ended", () => { position.paused = true; setPaused(true); r.workflow?.dispose(); });
      listen("error", () => stop("unavailable"));
    } catch (error) {
      if (!current(version)) return;
      const code = error instanceof ApiError ? error.code : "playback_unavailable";
      const denied = error instanceof ApiError && [401, 403, 404, 410].includes(error.status);
      stop(denied ? "denied" : ["recording_not_ready", "operation_conflict"].includes(code) ? "recovery_pending" : "unavailable");
    } finally {
      if (r.version === version) r.pending = false;
    }
  }

  const status: Record<Phase, string> = {
    idle: "Ready to request playback.", loading: "Checking access and loading the recording...",
    playing: paused ? "Recording paused." : "Recording playing.", renewing: "Renewing playback access...",
    denied: "Playback access is no longer available. Refresh the recording to check your current access.",
    unavailable: "Playback stopped. Access could not be confirmed or the player is unavailable.",
    recovery_pending: "This recording changed or is still being prepared. Refresh its details before playing again.",
  };
  return <section aria-label={`Play part ${part.sequence}`} className="space-y-4">
    <div ref={container} className="overflow-hidden rounded-lg bg-muted" />
    <p role="status" aria-live="polite">{status[phase]}</p>
    {(phase === "idle" || phase === "unavailable") &&
      <Button onClick={() => void issue()}>{phase === "idle" ? "Play recording" : "Try playback again"}</Button>}
    {phase === "playing" && (needsResume || paused) &&
      <Button onClick={resume}>Resume playback</Button>}
    {needsResume && <p className="text-sm text-muted-foreground">Your browser paused playback. Select Resume playback to continue.</p>}
    <p className="text-sm leading-6 text-muted-foreground">Stream-only recording. Playback uses the managed video player and needs an internet connection.</p>
  </section>;
}
