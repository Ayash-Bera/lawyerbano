import { afterEach, expect, it, vi } from "vitest";
import { createApiClient } from "./api";
import { createSessionController } from "./session";

const now = Date.parse("2026-11-16T12:00:00Z");
const stamp = (minutes: number) =>
  new Date(now + minutes * 60_000).toISOString();
function me(refresh = -1, csrf = "first-csrf") {
  return {
    account: {
      id: "account-1",
      email: "learner@example.test",
      email_verified: true,
      name: "Local Test",
      phone: "+919876543210",
      phone_verified: false,
      role: "student",
      profile_complete: true,
      revision: 1,
    },
    session: {
      expires_at: stamp(2),
      absolute_expires_at: stamp(480),
      idle_expires_at: stamp(30),
      refresh_after: stamp(refresh),
      csrf_token: csrf,
    },
    permissions: [],
  };
}
function reply(data: unknown, status = 200) {
  return new Response(
    JSON.stringify({
      request_id: "session-test",
      ...(status < 400 ? { data } : { error: data }),
    }),
    { status },
  );
}
afterEach(() => vi.unstubAllGlobals());

async function workflowSession() {
  let clock = now;
  let current = me(13);
  current.session.expires_at = stamp(15);
  const paths: string[] = [];
  vi.stubGlobal("fetch", async (url: URL) => {
    paths.push(url.pathname);
    if (url.pathname === "/auth/activity") {
      current.session.idle_expires_at = new Date(
        clock + 30 * 60_000,
      ).toISOString();
      return reply({ idle_expires_at: current.session.idle_expires_at });
    }
    if (url.pathname === "/auth/refresh") {
      current.session.expires_at = new Date(clock + 15 * 60_000).toISOString();
      current.session.refresh_after = new Date(
        clock + 13 * 60_000,
      ).toISOString();
    }
    return reply(current);
  });
  const controller = createSessionController({
    client: createApiClient("http://localhost:8080"),
    now: () => clock,
  });
  await controller.bootstrap();
  const binding = () => ({
    account_id: current.account.id,
    role: current.account.role as "student",
    revision: current.account.revision,
    instance: {},
  });
  return {
    controller,
    paths,
    binding,
    advance: (ms: number) => {
      clock += ms;
    },
    change: (value: typeof current) => {
      current = value;
    },
  };
}

it.each([true, false])(
  "keeps a qualified live workflow active for two hours with visible=%s",
  async (visible) => {
    const h = await workflowSession();
    if (!visible) {
      const instructor = me(13);
      instructor.account.role = "instructor";
      instructor.session.expires_at = stamp(15);
      h.change(instructor);
      await h.controller.bootstrap();
    }
    const workflow = h.controller.beginWorkflow(h.binding());
    for (let step = 0; step < 480; step++) {
      await workflow.signal(visible ? "interaction" : "media");
      await h.controller.tick(visible);
      h.advance(15_000);
    }
    expect(h.controller.getSnapshot().status).toBe("authenticated");
    expect(h.paths.filter((path) => path === "/auth/activity")).toHaveLength(
      120,
    );
    expect(
      h.paths.filter((path) => path === "/auth/refresh").length,
    ).toBeGreaterThan(8);
  },
);

it("does not renew from a joined flag, expired lease, disposed handle or previous frame", async () => {
  const h = await workflowSession();
  const old = h.controller.beginWorkflow(h.binding());
  const current = h.controller.beginWorkflow(h.binding());
  await old.signal("media");
  expect(h.paths).toEqual(["/v1/me"]);
  await current.signal("media");
  h.advance(13 * 60_000);
  await h.controller.tick(false);
  expect(h.paths).not.toContain("/auth/refresh");
  current.dispose();
  await current.signal("media");
  await h.controller.tick(true);
  expect(h.paths).not.toContain("/auth/refresh");
  h.advance(2 * 60_000);
  await h.controller.tick(false);
  expect(h.controller.getSnapshot().status).toBe("reauthentication_required");
});

it.each(["id", "role", "revision"] as const)(
  "revokes a live activity handle after account %s changes",
  async (field) => {
    const h = await workflowSession();
    const old = h.controller.beginWorkflow(h.binding());
    const changed = me(13);
    changed.session.expires_at = stamp(15);
    if (field === "revision") changed.account.revision++;
    else changed.account[field] = field === "id" ? "account-2" : "instructor";
    h.change(changed);
    await h.controller.bootstrap();
    await old.signal("media");
    expect(h.paths).not.toContain("/auth/activity");
  },
);

it("does not let live workflow evidence bypass the absolute session deadline", async () => {
  const h = await workflowSession();
  const current = me(13);
  current.session.expires_at = stamp(15);
  current.session.absolute_expires_at = stamp(1);
  h.change(current);
  await h.controller.bootstrap();
  const workflow = h.controller.beginWorkflow(h.binding());
  await workflow.signal("media");
  h.advance(60_000);
  await workflow.signal("media");
  expect(h.paths.filter((path) => path === "/auth/activity")).toHaveLength(1);
  expect(h.controller.getSnapshot().status).toBe("reauthentication_required");
});

it("allows an unfocused tick to renew only during the current workflow lease", async () => {
  const h = await workflowSession();
  const workflow = h.controller.beginWorkflow(h.binding());
  h.advance(13 * 60_000 - 5000);
  await workflow.signal("media");
  expect(h.paths).not.toContain("/auth/refresh");
  h.advance(5000);
  await h.controller.tick(false);
  expect(h.paths.filter((path) => path === "/auth/refresh")).toHaveLength(1);
  workflow.dispose();
  h.advance(13 * 60_000);
  await h.controller.tick(false);
  expect(h.paths.filter((path) => path === "/auth/refresh")).toHaveLength(1);
});

it("fences disposed workflow activity across the asynchronous ready handoff", async () => {
  const h = await workflowSession();
  const workflow = h.controller.beginWorkflow(h.binding());
  const signal = workflow.signal("media");
  workflow.dispose();
  await signal;
  expect(h.paths).not.toContain("/auth/activity");
});

it("rejects a wrong binding and cannot revive the same disposed frame instance", async () => {
  const h = await workflowSession();
  const wrong = h.controller.beginWorkflow({ ...h.binding(), revision: 99 });
  await wrong.signal("media");
  const binding = h.binding();
  h.controller.beginWorkflow(binding).dispose();
  await h.controller.beginWorkflow(binding).signal("media");
  expect(h.paths).not.toContain("/auth/activity");
});

it("expires workflow renewal permission at 45 seconds and never derives activity from polling", async () => {
  const h = await workflowSession();
  const handle = h.controller.beginWorkflow(h.binding());
  h.advance(13 * 60_000 - 45_000);
  await handle.signal("media");
  h.advance(45_000);
  await h.controller.bootstrap();
  await h.controller.tick(false);
  expect(h.paths.filter((path) => path === "/auth/activity")).toHaveLength(1);
  expect(h.paths).not.toContain("/auth/refresh");
});

it("revokes the workflow lease after an activity failure without retrying the mutation", async () => {
  const h = await workflowSession();
  const handle = h.controller.beginWorkflow(h.binding());
  const fetcher = vi.fn(async () =>
    reply({ code: "identity_unavailable", message: "Unavailable" }, 503),
  );
  vi.stubGlobal("fetch", fetcher);
  await handle.signal("media");
  await handle.signal("media");
  expect(fetcher).toHaveBeenCalledTimes(1);
});

async function waitingWorkflow(
  stage: "lock" | "me" | "refresh",
  trigger: "signal" | "tick",
) {
  let clock = now;
  let waiting = false;
  let enter = () => {};
  let release = () => {};
  const entered = new Promise<void>((resolve) => {
    enter = resolve;
  });
  const gate = new Promise<void>((resolve) => {
    release = resolve;
  });
  const posts: { path: string; csrf: string | null }[] = [];
  const pause = async () => {
    enter();
    await gate;
  };
  vi.stubGlobal("fetch", async (url: URL, init: RequestInit) => {
    if (url.pathname === "/v1/me") {
      if (waiting && stage === "me") await pause();
      return reply(me(1 / 60));
    }
    posts.push({
      path: url.pathname,
      csrf: new Headers(init.headers).get("X-CSRF-Token"),
    });
    if (url.pathname === "/auth/refresh") {
      if (waiting && stage === "refresh") await pause();
      return reply(me(13, "renewed-csrf"));
    }
    return reply({ idle_expires_at: stamp(30) });
  });
  const client = createApiClient("http://localhost:8080");
  const controller = createSessionController({
    client,
    now: () => clock,
    withLock: async (work) => {
      if (waiting && stage === "lock") await pause();
      return work();
    },
  });
  await controller.bootstrap();
  const workflow = controller.beginWorkflow({
    account_id: "account-1",
    role: "student",
    revision: 1,
    instance: {},
  });
  if (trigger === "tick") await workflow.signal("media");
  posts.length = 0;
  clock += 1000;
  waiting = true;
  const pending =
    trigger === "tick" ? controller.tick(false) : workflow.signal("media");
  await entered;
  return {
    controller,
    client,
    workflow,
    posts,
    pending,
    release,
    expire: () => {
      clock = now + 45_000 + (trigger === "signal" ? 1000 : 0);
    },
  };
}

it.each(
  (["lock", "me"] as const).flatMap((stage) =>
    (["signal", "tick"] as const).flatMap((trigger) =>
      (["dispose", "expiry", "live"] as const).map((outcome) => ({
        stage,
        trigger,
        outcome,
      })),
    ),
  ),
)(
  "rechecks a $trigger workflow after $stage waits: $outcome",
  async ({ stage, trigger, outcome }) => {
    const h = await waitingWorkflow(stage, trigger);
    if (outcome === "dispose") h.workflow.dispose();
    if (outcome === "expiry") h.expire();
    h.release();
    await h.pending;
    expect(h.posts.map((post) => post.path)).toEqual(
      outcome === "live"
        ? trigger === "signal"
          ? ["/auth/refresh", "/auth/activity"]
          : ["/auth/refresh"]
        : [],
    );
    expect(h.controller.getSnapshot().status).toBe("authenticated");
  },
);

it.each(
  (["lock", "me"] as const).flatMap((stage) =>
    (["dispose", "expiry"] as const).map((outcome) => ({ stage, outcome })),
  ),
)(
  "preserves explicit request renewal after a workflow $stage wait ends in $outcome",
  async ({ stage, outcome }) => {
    const h = await waitingWorkflow(stage, "signal");
    const explicit = h.controller.request((csrf) => h.client.activity(csrf));
    if (outcome === "dispose") h.workflow.dispose();
    else h.expire();
    h.release();
    await Promise.all([h.pending, explicit]);
    expect(h.posts).toEqual([
      { path: "/auth/refresh", csrf: "first-csrf" },
      { path: "/auth/activity", csrf: "renewed-csrf" },
    ]);
  },
);

it("requires fresh evidence after lease expiry but accepts a later qualified signal", async () => {
  const h = await waitingWorkflow("me", "signal");
  h.expire();
  h.release();
  await h.pending;
  expect(h.posts).toEqual([]);
  await h.controller.tick(false);
  expect(h.posts).toEqual([]);
  await h.workflow.signal("media");
  expect(h.posts.map((post) => post.path)).toEqual([
    "/auth/refresh",
    "/auth/activity",
  ]);
});

it.each(["dispose", "expiry"])(
  "does not send activity after a dispatched renewal returns following %s",
  async (outcome) => {
    const h = await waitingWorkflow("refresh", "signal");
    if (outcome === "dispose") h.workflow.dispose();
    else h.expire();
    h.release();
    await h.pending;
    expect(h.posts).toEqual([{ path: "/auth/refresh", csrf: "first-csrf" }]);
    expect(h.controller.getSnapshot()).toMatchObject({
      status: "authenticated",
      me: { session: { csrf_token: "renewed-csrf" } },
    });
  },
);

it("revokes the handle when a dispatched activity fails after its lease expires", async () => {
  const h = await workflowSession();
  const handle = h.controller.beginWorkflow(h.binding());
  let enter = () => {};
  let release = () => {};
  const entered = new Promise<void>((resolve) => {
    enter = resolve;
  });
  const gate = new Promise<void>((resolve) => {
    release = resolve;
  });
  const fetcher = vi.fn(async () => {
    enter();
    await gate;
    return reply({ code: "identity_unavailable", message: "Unavailable" }, 503);
  });
  vi.stubGlobal("fetch", fetcher);
  const pending = handle.signal("media");
  await entered;
  h.advance(45_000);
  release();
  await pending;
  await handle.signal("media");
  expect(fetcher).toHaveBeenCalledTimes(1);
});

it("never retries a dispatched ambiguous renewal after workflow disposal", async () => {
  let enter = () => {};
  let release = () => {};
  const entered = new Promise<void>((resolve) => {
    enter = resolve;
  });
  const gate = new Promise<void>((resolve) => {
    release = resolve;
  });
  const posts: string[] = [];
  vi.stubGlobal("fetch", async (url: URL) => {
    if (url.pathname === "/v1/me") return reply(me());
    posts.push(url.pathname);
    enter();
    await gate;
    throw new TypeError("Lost response");
  });
  const client = createApiClient("http://localhost:8080");
  const controller = createSessionController({ client, now: () => now });
  await controller.bootstrap();
  const workflow = controller.beginWorkflow({
    account_id: "account-1",
    role: "student",
    revision: 1,
    instance: {},
  });
  const pending = workflow.signal("media");
  await entered;
  workflow.dispose();
  const explicit = controller.request((csrf) => client.activity(csrf));
  const rejected = expect(explicit).rejects.toMatchObject({
    code: "authentication_required",
  });
  release();
  await Promise.all([pending, rejected]);
  expect(posts).toEqual(["/auth/refresh"]);
  expect(controller.getSnapshot().status).toBe("reauthentication_required");
});

it("bootstraps once with credentials and no-store, sharing the resulting session", async () => {
  const requests: RequestInit[] = [];
  vi.stubGlobal("fetch", async (_url: unknown, init: RequestInit) => {
    requests.push(init);
    return reply(me(10));
  });
  const controller = createSessionController({
    client: createApiClient("http://localhost:8080"),
    now: () => now,
  });
  await Promise.all([controller.bootstrap(), controller.bootstrap()]);
  expect(requests).toHaveLength(1);
  expect(requests[0]).toMatchObject({
    credentials: "include",
    cache: "no-store",
  });
  expect(controller.getSnapshot()).toMatchObject({
    status: "authenticated",
    me: { account: { id: "account-1" } },
  });
});

it("serializes concurrent renewals and rechecks the current session inside the lock", async () => {
  const requests: { path: string; init: RequestInit }[] = [];
  let locked = false;
  vi.stubGlobal("fetch", async (url: URL, init: RequestInit) => {
    requests.push({ path: url.pathname, init });
    if (requests.length > 1) expect(locked).toBe(true);
    return reply(
      url.pathname === "/auth/refresh" ? me(13, "rotated-csrf") : me(),
    );
  });
  const controller = createSessionController({
    client: createApiClient("http://localhost:8080"),
    now: () => now,
    withLock: async (work) => {
      locked = true;
      try {
        return await work();
      } finally {
        locked = false;
      }
    },
  });
  await controller.bootstrap();
  await Promise.all([
    controller.refresh(),
    controller.refresh(),
    controller.refresh(),
  ]);
  expect(requests.map((request) => request.path)).toEqual([
    "/v1/me",
    "/v1/me",
    "/auth/refresh",
  ]);
  expect(new Headers(requests[2].init.headers).get("X-CSRF-Token")).toBe(
    "first-csrf",
  );
  expect(controller.getSnapshot()).toMatchObject({
    status: "authenticated",
    me: { session: { csrf_token: "rotated-csrf" } },
  });
});

it("adopts another tab's fresh session instead of rotating again", async () => {
  const paths: string[] = [];
  vi.stubGlobal("fetch", async (url: URL) => {
    paths.push(url.pathname);
    return reply(paths.length === 1 ? me() : me(13, "other-tab-csrf"));
  });
  const controller = createSessionController({
    client: createApiClient("http://localhost:8080"),
    now: () => now,
  });
  await controller.bootstrap();
  await controller.refresh();
  expect(paths).toEqual(["/v1/me", "/v1/me"]);
  expect(controller.getSnapshot()).toMatchObject({
    me: { session: { csrf_token: "other-tab-csrf" } },
  });
});

it.each(["success", "error"])(
  "keeps the rotated session when a pre-renewal bootstrap returns delayed %s",
  async (outcome) => {
    let reads = 0;
    let finishOld: (response: Response) => void = () => {};
    const winner = me(13, "winner-csrf");
    winner.session.expires_at = stamp(15);
    const mutationTokens: string[] = [];
    vi.stubGlobal("fetch", async (url: URL, init: RequestInit) => {
      if (url.pathname === "/v1/me") {
        reads++;
        if (reads === 2)
          return new Promise<Response>((resolve) => {
            finishOld = resolve;
          });
        return reply(me());
      }
      if (url.pathname === "/auth/refresh") return reply(winner);
      mutationTokens.push(new Headers(init.headers).get("X-CSRF-Token") ?? "");
      return reply({ idle_expires_at: stamp(30) });
    });
    const client = createApiClient("http://localhost:8080");
    const controller = createSessionController({ client, now: () => now });
    await controller.bootstrap();
    const old = controller.bootstrap();
    await controller.request((csrf) => client.activity(csrf));
    finishOld(
      outcome === "success"
        ? reply(me())
        : reply({ code: "identity_unavailable", message: "Unavailable" }, 503),
    );
    await old;
    expect(controller.getSnapshot()).toMatchObject({
      status: "authenticated",
      me: winner,
    });
    expect(mutationTokens).toEqual(["winner-csrf"]);
  },
);

it("rereads a stale rotation once without retrying the old refresh", async () => {
  const paths: string[] = [];
  vi.stubGlobal("fetch", async (url: URL) => {
    paths.push(url.pathname);
    if (url.pathname === "/auth/refresh")
      return reply({ code: "session_stale", message: "Session changed" }, 401);
    return reply(paths.length === 4 ? me(13, "winner-csrf") : me());
  });
  const controller = createSessionController({
    client: createApiClient("http://localhost:8080"),
    now: () => now,
  });
  await controller.bootstrap();
  await controller.refresh();
  expect(paths).toEqual(["/v1/me", "/v1/me", "/auth/refresh", "/v1/me"]);
  expect(controller.getSnapshot()).toMatchObject({
    status: "authenticated",
    me: { session: { csrf_token: "winner-csrf" } },
  });
});

it.each(["network", "reauthentication_required"])(
  "requires managed sign-in after %s during rotation",
  async (failure) => {
    let posts = 0;
    vi.stubGlobal("fetch", async (url: URL) => {
      if (url.pathname === "/auth/refresh") {
        posts++;
        if (failure === "network") throw new TypeError("Lost response");
        return reply({ code: failure, message: "Sign in again" }, 401);
      }
      return reply(me());
    });
    const controller = createSessionController({
      client: createApiClient("http://localhost:8080"),
      now: () => now,
    });
    await controller.bootstrap();
    await controller.refresh();
    await controller.refresh();
    expect(posts).toBe(1);
    expect(controller.getSnapshot()).toEqual({
      status: "reauthentication_required",
    });
  },
);

it("never refreshes an expired session or sends passive activity", async () => {
  let time = now;
  const paths: string[] = [];
  vi.stubGlobal("fetch", async (url: URL) => {
    paths.push(url.pathname);
    return reply(me());
  });
  const controller = createSessionController({
    client: createApiClient("http://localhost:8080"),
    now: () => time,
  });
  await controller.bootstrap();
  await controller.tick(true);
  expect(paths).toEqual(["/v1/me"]);
  time += 3 * 60_000;
  await controller.refresh();
  expect(paths).toEqual(["/v1/me"]);
  expect(controller.getSnapshot()).toEqual({
    status: "reauthentication_required",
  });
});

it("coalesces explicit activity and renews a due session before its activity request", async () => {
  const paths: string[] = [];
  vi.stubGlobal("fetch", async (url: URL) => {
    paths.push(url.pathname);
    if (url.pathname === "/auth/activity")
      return reply({ idle_expires_at: stamp(30) });
    return reply(url.pathname === "/auth/refresh" ? me(13) : me());
  });
  const controller = createSessionController({
    client: createApiClient("http://localhost:8080"),
    now: () => now,
  });
  await controller.bootstrap();
  await Promise.all([controller.activity(), controller.activity()]);
  expect(paths).toEqual([
    "/v1/me",
    "/v1/me",
    "/auth/refresh",
    "/auth/activity",
  ]);
});

it("clears private state immediately on logout and fences an older bootstrap response", async () => {
  let resolveOld: (response: Response) => void = () => {};
  let calls = 0;
  vi.stubGlobal("fetch", async (url: URL) => {
    calls++;
    if (calls === 2)
      return new Promise<Response>((resolve) => {
        resolveOld = resolve;
      });
    return reply(
      url.pathname === "/auth/logout" ? { signed_out: true } : me(13),
    );
  });
  const controller = createSessionController({
    client: createApiClient("http://localhost:8080"),
    now: () => now,
  });
  await controller.bootstrap();
  const old = controller.bootstrap();
  const logout = controller.logout();
  expect(controller.getSnapshot()).toEqual({ status: "signing_out" });
  await logout;
  resolveOld(reply(me(13)));
  await old;
  expect(controller.getSnapshot()).toEqual({ status: "signed_out" });
});

it.each(["identity_unavailable", "recovery_unavailable"])(
  "uses memory CSRF to attempt local logout when the session lookup returns %s",
  async (code) => {
    let reads = 0;
    let locked = false;
    const posts: string[] = [];
    vi.stubGlobal("fetch", async (url: URL, init: RequestInit) => {
      if (url.pathname === "/v1/me") {
        reads++;
        return reads === 1
          ? reply(me(13))
          : reply({ code, message: "Unavailable" }, 503);
      }
      expect(locked).toBe(true);
      posts.push(new Headers(init.headers).get("X-CSRF-Token") ?? "");
      return reply({ signed_out: true });
    });
    const controller = createSessionController({
      client: createApiClient("http://localhost:8080"),
      now: () => now,
      withLock: async (work) => {
        locked = true;
        try {
          return await work();
        } finally {
          locked = false;
        }
      },
    });
    await controller.bootstrap();
    await controller.logout();
    expect(posts).toEqual(["first-csrf"]);
    expect(controller.getSnapshot()).toEqual({ status: "signed_out" });
  },
);

it("does not repeat an ambiguous local logout after an unavailable session lookup", async () => {
  let reads = 0;
  let posts = 0;
  vi.stubGlobal("fetch", async (url: URL) => {
    if (url.pathname === "/v1/me") {
      reads++;
      return reads === 1
        ? reply(me(13))
        : reply({ code: "identity_unavailable", message: "Unavailable" }, 503);
    }
    posts++;
    throw new TypeError("Logout response lost");
  });
  const controller = createSessionController({
    client: createApiClient("http://localhost:8080"),
    now: () => now,
  });
  await controller.bootstrap();
  await Promise.all([controller.logout(), controller.logout()]);
  await controller.tick(true);
  expect(posts).toBe(1);
  expect(controller.getSnapshot()).toEqual({
    status: "unavailable",
    code: "logout_unconfirmed",
  });
});

it("does not claim a stale logout revoked the winning session", async () => {
  let posts = 0;
  vi.stubGlobal("fetch", async (url: URL) => {
    if (url.pathname === "/v1/me") return reply(me(13));
    posts++;
    return reply({ code: "session_stale", message: "Changed session" }, 401);
  });
  const controller = createSessionController({
    client: createApiClient("http://localhost:8080"),
    now: () => now,
  });
  await controller.bootstrap();
  await controller.logout();
  expect(posts).toBe(1);
  expect(controller.getSnapshot()).toEqual({
    status: "unavailable",
    code: "logout_unconfirmed",
  });
});

it("rejects an older private response after the account changes", async () => {
  let identity = me(13);
  let finish: (value: string[]) => void = () => {};
  vi.stubGlobal("fetch", async () => reply(identity));
  const controller = createSessionController({
    client: createApiClient("http://localhost:8080"),
    now: () => now,
  });
  await controller.bootstrap();
  const privateRead = controller.request(
    () =>
      new Promise<string[]>((resolve) => {
        finish = resolve;
      }),
  );
  await Promise.resolve();
  identity = {
    ...me(13),
    account: { ...identity.account, id: "another-account" },
  };
  await controller.bootstrap();
  finish(["old private contact"]);
  await expect(privateRead).rejects.toMatchObject({ code: "session_changed" });
  expect(controller.getSnapshot()).toMatchObject({
    status: "authenticated",
    me: { account: { id: "another-account" } },
  });
});

it("does not bootstrap a foreground session while logout is still pending", async () => {
  let finishLogout: (response: Response) => void = () => {};
  let reads = 0;
  vi.stubGlobal("fetch", async (url: URL) => {
    if (url.pathname === "/auth/logout")
      return new Promise<Response>((resolve) => {
        finishLogout = resolve;
      });
    reads++;
    return reply(me(13));
  });
  const controller = createSessionController({
    client: createApiClient("http://localhost:8080"),
    now: () => now,
  });
  await controller.bootstrap();
  const logout = controller.logout();
  await vi.waitFor(() => expect(reads).toBe(2));
  const foreground = controller.bootstrap();
  await Promise.resolve();
  expect(controller.getSnapshot()).toEqual({ status: "signing_out" });
  expect(reads).toBe(2);
  finishLogout(reply({ signed_out: true }));
  await Promise.all([logout, foreground]);
  expect(controller.getSnapshot()).toEqual({ status: "signed_out" });
});

it("does not dispatch private work when sign-out happens during the ready handoff", async () => {
  vi.stubGlobal("fetch", async () => reply(me(13)));
  const controller = createSessionController({
    client: createApiClient("http://localhost:8080"),
    now: () => now,
  });
  await controller.bootstrap();
  const work = vi.fn(async () => ["private contact"]);
  const pending = controller.request(work);
  controller.forget();
  await expect(pending).rejects.toMatchObject({ code: "session_changed" });
  expect(work).not.toHaveBeenCalled();
  expect(controller.getSnapshot()).toEqual({ status: "signed_out" });
});

it("rechecks a stale protected mutation without repeating that mutation", async () => {
  let reads = 0;
  let mutations = 0;
  vi.stubGlobal("fetch", async (url: URL) => {
    if (url.pathname === "/v1/me") {
      reads++;
      return reply(me(13, reads > 1 ? "winner-csrf" : "old-csrf"));
    }
    mutations++;
    return reply({ code: "session_stale", message: "Changed session" }, 401);
  });
  const client = createApiClient("http://localhost:8080");
  const controller = createSessionController({ client, now: () => now });
  await controller.bootstrap();
  await expect(
    controller.request((csrf) => client.activity(csrf)),
  ).rejects.toMatchObject({ code: "session_stale" });
  expect(reads).toBe(2);
  expect(mutations).toBe(1);
  expect(controller.getSnapshot()).toMatchObject({
    status: "authenticated",
    me: { session: { csrf_token: "winner-csrf" } },
  });
});
