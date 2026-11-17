import { attachBridge, createWorkflowMonitor, installSDKStorage, recordingState, sdkSucceeded } from "./bridge.js";

// The pinned SDK persists join credentials unless both storage globals are isolated before loading it.
const storage = installSDKStorage(window);

const status = document.getElementById("live-status");
const root = document.getElementById("meeting-root");
const asset = (path) => new URL(`./sdk/${path}`, import.meta.url).href;
let active = true;
let view;
let client;
let notify;
const listeners = [];
const loads = new Set();
let joined = false, subscribing = false, lastSubscription = -Infinity;
let subscriptionRetry;
const workflow = createWorkflowMonitor({ emit: (event) => notify?.(event) });
const interact = (event) => {
  workflow.input(event);
  if (event.isTrusted && document.visibilityState === "visible") void subscribeMedia();
};
document.addEventListener("pointerdown", interact);
document.addEventListener("keydown", interact);

function connection(value) {
  const connected = view === "component" ? value?.state === "Connected" : value?.status === 2;
  if (!joined || connected) return;
  joined = false;
  workflow.stop();
  notify?.({ type: "error", code: "invalid_state" });
}

async function subscribeMedia() {
  if (!active || !joined) return;
  if (subscribing || performance.now() - lastSubscription < 15000) {
    if (!subscriptionRetry) subscriptionRetry = setTimeout(() => {
      subscriptionRetry = undefined;
      void subscribeMedia();
    }, Math.max(1000, 15000 - (performance.now() - lastSubscription)));
    return;
  }
  subscribing = true;
  lastSubscription = performance.now();
  let timer;
  const subscribe = async (audio) => {
    const args = { audio, video: true, share: true };
    if (view === "component") {
      // This pinned method resolves the serialized options, unlike init/join.
      if (await client.subscribeStatisticData(args) !== JSON.stringify(args)) throw new Error("QoS unavailable");
    } else await callbackCall(client.subscribeStatisticData.bind(client), args);
  };
  try {
    await Promise.race([
      (async () => {
        try { await subscribe(true); }
        catch { if (active && joined) await subscribe(false); }
      })(),
      new Promise((_, reject) => { timer = setTimeout(() => reject(new Error("QoS unavailable")), 5000); }),
    ]);
  } catch { /* Missing QoS never supplies workflow evidence. */ }
  finally { clearTimeout(timer); subscribing = false; }
}

function localScript(path) {
  return new Promise((resolve, reject) => {
    const script = document.createElement("script");
    let timer;
    function finish(ok) {
      clearTimeout(timer);
      loads.delete(cancel);
      script.onload = null;
      script.onerror = null;
      if (ok && active) resolve();
      else { script.remove(); reject(new Error("Local SDK asset unavailable")); }
    }
    const cancel = () => finish(false);
    loads.add(cancel);
    script.src = asset(path);
    script.referrerPolicy = "no-referrer";
    script.onload = () => finish(true);
    script.onerror = cancel;
    timer = setTimeout(cancel, 15000);
    document.head.append(script);
  });
}

function callbackCall(method, args) {
  return new Promise((resolve, reject) => {
    const result = method({ ...args, success: () => resolve(), error: () => reject(new Error("SDK operation unavailable")) });
    if (result && typeof result.catch === "function") result.catch(() => reject(new Error("SDK operation unavailable")));
  });
}

function recording(value) {
  notify?.({ type: "recording", state: recordingState(view, value) });
}

function participant(value, connected) {
  for (const person of Array.isArray(value) ? value : [value]) {
    if (!person || typeof person !== "object") continue;
    notify?.({ type: "participant", user_id: person.userId,
      participant_uuid: typeof person.participantUUID === "string" ? person.participantUUID : null, connected });
  }
}

const adapter = {
  async initialize(selected, emit) {
    view = selected;
    notify = emit;
    status.textContent = "Preparing the classroom view.";
    try {
      if (!storage) throw new Error("Storage containment unavailable");
      const style = document.createElement("link");
      style.rel = "stylesheet";
      style.href = asset("ui/zoom-meetingsdk.css");
      document.head.append(style);
      for (const peer of ["react", "react-dom", "redux", "redux-thunk", "react-redux", "lodash"]) {
        if (!active) throw new Error("Disposed");
        await localScript(`lib/vendor/${peer}.min.js`);
      }
      if (window.React?.version !== "18.3.1" || window.ReactDOM?.version !== "18.3.1-next-f1338f8080-20240426") throw new Error("Unsupported peer graph");
      await localScript(`${view}-view.umd.min.js`);
      if (!active) throw new Error("Disposed");
      if (view === "component") {
        client = window.ZoomMtgEmbedded.createClient();
        const result = await client.init({ zoomAppRoot: root, assetPath: asset("lib/av"), language: "en-US",
          debug: false, patchJsMedia: false, leaveOnPageUnload: false });
        if (!sdkSucceeded(result)) throw new Error("SDK initialization unavailable");
        if (!active) return;
        for (const [name, handler] of [["recording-change", recording],
          ["user-added", (value) => participant(value, true)], ["user-removed", (value) => participant(value, false)],
          ["connection-change", connection], ["user-updated", () => void subscribeMedia()],
          ...["audio", "video", "share"].map((kind) => [`${kind}-statistic-data-change`, (value) => workflow.sample(view, kind, value)])]) {
          client.on(name, handler); listeners.push([name, handler]);
        }
      } else {
        client = window.ZoomMtg;
        client.setZoomJSLib(asset("lib"), "/av");
        client.preLoadWasm();
        client.prepareWebSDK();
        await client.i18n.load("en-US");
        client.i18n.reload("en-US");
        if (!active) return;
        await callbackCall(client.init.bind(client), { debug: false, patchJsMedia: false, leaveOnPageUnload: false,
          leaveUrl: new URL("./frame.html", import.meta.url).href, helper: asset("helper.html"),
          disableInvite: true, disableCallOut: true });
        if (!active) return;
        client.inMeetingServiceListener("onRecordingChange", recording);
        client.inMeetingServiceListener("onUserJoin", (value) => participant(value, true));
        client.inMeetingServiceListener("onUserLeave", (value) => participant(value, false));
        client.inMeetingServiceListener("onMeetingStatus", connection);
        client.inMeetingServiceListener("onUserUpdate", () => void subscribeMedia());
        for (const kind of ["audio", "video", "share"]) {
          client.inMeetingServiceListener(`on${kind[0].toUpperCase() + kind.slice(1)}Qos`, (value) => workflow.sample(view, kind, value));
        }
      }
      if (active) status.textContent = "Classroom view ready. Admission is required to join.";
    } catch {
      if (active) status.textContent = "The classroom view is unavailable. Return to the course and try again.";
      throw new Error("SDK initialization unavailable");
    }
  },
  async join(credentials) {
    if (!active || !client) throw new Error("Disposed");
    const fields = { signature: credentials.signature, sdkKey: credentials.sdk_key,
      meetingNumber: credentials.meeting_number, userName: credentials.user_name, userEmail: credentials.user_email,
      tk: credentials.registrant_token ?? undefined, zak: credentials.zak ?? undefined };
    try {
      if (view === "component") {
        if (!sdkSucceeded(await client.join({ ...fields, password: credentials.password }))) throw new Error("SDK join unavailable");
      }
      else await callbackCall(client.join.bind(client), { ...fields, passWord: credentials.password });
      if (active) {
        joined = true;
        workflow.start();
        void subscribeMedia();
        status.textContent = "Classroom connection established.";
      }
    } catch {
      if (active) status.textContent = "The classroom connection could not be confirmed. Return to the course.";
      throw new Error("SDK join unavailable");
    }
  },
  async expel(userId) {
    if (!active || !client) return false;
    if (view === "component") return sdkSucceeded(await client.expel(userId));
    else await callbackCall(client.expel.bind(client), { userId });
    return true;
  },
  async dispose() {
    active = false;
    joined = false;
    clearTimeout(subscriptionRetry);
    workflow.dispose();
    document.removeEventListener("pointerdown", interact);
    document.removeEventListener("keydown", interact);
    notify = undefined;
    storage?.dispose();
    for (const cancel of [...loads]) cancel();
    try {
      if (view === "component" && client) for (const [name, handler] of listeners) client.off(name, handler);
    } finally {
      listeners.length = 0;
      // SDK destruction invokes leave; the parent removes this document instead.
      client = undefined;
      root.replaceChildren();
      document.getElementById("zmmtg-root").replaceChildren();
      status.textContent = "Classroom view closed. This does not confirm the meeting has ended.";
    }
  },
};

attachBridge({ window, adapter });
