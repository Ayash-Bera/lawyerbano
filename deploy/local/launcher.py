#!/usr/bin/env python3
"""Run an explicitly isolated, retained local database and optional API."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.parse
import urllib.request

IMAGE = "ghcr.io/pgmq/pg18-pgmq@sha256:bfb3537068ce453609744518ece92b178ac89dff53747d47ca6fab91c2fc66a6"
INIT_SHA256 = "715f49180556c59feeb965db4f73427e780513517bb5cb50472733e1f3e9de31"
BOOTSTRAP_SHA256 = "29e387c7d79e56416ef46a441b1193d320655011982b7e3ff4aff0465140b0a0"
EXAMPLE_SHA256 = "cd47568d14b888079080084bc4115640e3d8ee785958bbbbd1c2ebc4a80cf35d"
DOCKER = "/usr/bin/docker"
API_PORT = 48187
APP_DB_PORT = 55487
TEST_DB_PORT = 55488
STOP_REQUESTED = False


class LauncherError(Exception):
    pass


class CustodyError(LauncherError):
    pass


def custody_precondition():
    if not sys.flags.isolated or not sys.flags.no_site:
        raise LauncherError("Start Python with -I -S to isolate imports and environment")
    if signal.getsignal(signal.SIGCHLD) != signal.SIG_DFL:
        raise LauncherError("SIGCHLD must have its default disposition")
    if threading.current_thread() is not threading.main_thread():
        raise LauncherError("Child creation must run on the main thread")
    try:
        tasks = list(Path("/proc/self/task").iterdir())
    except OSError as exc:
        raise LauncherError("Cannot establish sole-reaper custody") from exc
    if len(tasks) != 1:
        raise LauncherError("Competing threads prevent sole-reaper custody")


def digest(path):
    h = hashlib.sha256()
    with open(path, "rb") as stream:
        for block in iter(lambda: stream.read(1024 * 1024), b""):
            h.update(block)
    return h.hexdigest()


def pinned(path, expected):
    if not path.is_file() or digest(path) != expected:
        raise LauncherError("A required input is missing or does not match its pin")


def urls(example, port, database):
    entries = {}
    for line in example.read_text(encoding="utf-8").splitlines():
        if not line or line.lstrip().startswith("#") or "=" not in line:
            continue
        key, value = line.split("=", 1)
        if key in ("DATABASE_URL", "MIGRATION_DATABASE_URL"):
            entries[key] = value
    if set(entries) != {"DATABASE_URL", "MIGRATION_DATABASE_URL"}:
        raise LauncherError("The pinned local example has incomplete database settings")
    result = {}
    users = set()
    for key, value in entries.items():
        parsed = urllib.parse.urlsplit(value)
        if (parsed.scheme not in ("postgres", "postgresql") or parsed.hostname != "127.0.0.1"
                or parsed.port != 55433 or parsed.path != "/lawyerbano" or not parsed.username
                or not parsed.password or parsed.fragment or "@" not in parsed.netloc):
            raise LauncherError("The pinned local example has an unexpected database target")
        users.add(parsed.username)
        userinfo = parsed.netloc.rsplit("@", 1)[0]
        result[key] = urllib.parse.urlunsplit(parsed._replace(
            netloc=f"{userinfo}@127.0.0.1:{port}", path=f"/{database}"))
    if users != {"lawyerbano_app", "lawyerbano_owner"}:
        raise LauncherError("The pinned local example does not contain the expected distinct roles")
    return result


def private_json(path, data):
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    with os.fdopen(fd, "w", encoding="utf-8") as stream:
        json.dump(data, stream)
        stream.write("\n")


def probe_port(port):
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as sock:
        sock.bind(("127.0.0.1", port))


class Child:
    def __init__(self, args, env, capture=False, cleanup=False):
        custody_precondition()
        if STOP_REQUESTED and not cleanup:
            raise LauncherError("Launch cancelled before the next child was admitted")
        # This check is the admission cutoff. A later cancellation may race the
        # spawn, so retain custody and report any potentially initiated effect.
        self.proc = subprocess.Popen(args, env=env, stdin=subprocess.DEVNULL,
                                     stdout=subprocess.PIPE if capture else subprocess.DEVNULL,
                                     stderr=subprocess.DEVNULL, start_new_session=True, cwd=env["HOME"])
        try:
            custody_precondition()
            self.pidfd = os.pidfd_open(self.proc.pid)
            custody_precondition()
        except (OSError, LauncherError) as exc:
            raise CustodyError("Lost child custody after launch; settlement required") from exc
        if STOP_REQUESTED and not cleanup:
            try:
                self.stop()
            except (OSError, LauncherError) as exc:
                raise CustodyError("Cancellation raced child admission; settlement required") from exc
            raise CustodyError("Cancellation raced child admission; effects require inspection")

    def signal(self, sig):
        try:
            signal.pidfd_send_signal(self.pidfd, sig)
        except ProcessLookupError:
            pass
        except OSError as exc:
            raise CustodyError("Unable to signal retained child; settlement required") from exc

    def finish(self, timeout):
        try:
            try:
                out, _ = self.proc.communicate(timeout=timeout)
            except subprocess.TimeoutExpired:
                self.signal(signal.SIGKILL)
                try:
                    out, _ = self.proc.communicate(timeout=5)
                except subprocess.TimeoutExpired as exc:
                    raise CustodyError("Child did not settle; retained custody requires attention") from exc
        except OSError as exc:
            raise CustodyError("Child settlement failed; retained custody requires attention") from exc
        os.close(self.pidfd)
        return self.proc.returncode, out or b""

    def stop(self):
        self.signal(signal.SIGTERM)
        return self.finish(15)[0]


def command(args, env, timeout=20, cleanup=False):
    return Child(args, env, capture=True, cleanup=cleanup).finish(timeout)


def owned_listener(pid, port):
    try:
        sockets = set()
        for fd in Path(f"/proc/{pid}/fd").iterdir():
            try:
                target = os.readlink(fd)
                if target.startswith("socket:["):
                    sockets.add(target[8:-1])
            except OSError:
                continue
        endpoint = f"0100007F:{port:04X}"
        for row in Path(f"/proc/{pid}/net/tcp").read_text().splitlines()[1:]:
            parts = row.split()
            if len(parts) > 9 and parts[1] == endpoint and parts[3] == "0A" and parts[9] in sockets:
                return True
    except OSError:
        return False
    return False


class RejectRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def wait_api(child, timeout=60):
    deadline = time.monotonic() + timeout
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), RejectRedirect())
    while time.monotonic() < deadline and not STOP_REQUESTED:
        if os.waitid(os.P_PID, child.proc.pid, os.WEXITED | os.WNOHANG | os.WNOWAIT) is not None:
            return False
        if owned_listener(child.proc.pid, API_PORT):
            try:
                with opener.open(f"http://127.0.0.1:{API_PORT}/health/ready", timeout=1) as response:
                    body = json.loads(response.read(4096))
                    if response.status == 200 and body.get("data", {}).get("scope") == "public_api":
                        return True
            except urllib.error.HTTPError as exc:
                exc.close()
            except (OSError, ValueError):
                pass
        time.sleep(0.2)
    return False


def request_stop(_signum, _frame):
    global STOP_REQUESTED
    STOP_REQUESTED = True


def main():
    parser = argparse.ArgumentParser(description="Run an owned local development stack in the foreground")
    parser.add_argument("phase", choices=("app", "test-db"))
    parser.add_argument("--source", type=Path, required=True)
    parser.add_argument("--api", type=Path)
    parser.add_argument("--api-sha256")
    parser.add_argument("--seed", type=Path)
    parser.add_argument("--seed-sha256")
    parser.add_argument("--state-parent", type=Path, default=Path("/tmp"))
    parser.add_argument("--ack-local-db-writes", action="store_true")
    args = parser.parse_args()
    if not args.ack_local_db_writes:
        raise LauncherError("Local database initialization and migrations require explicit acknowledgement")
    custody_precondition()
    if not hasattr(os, "pidfd_open") or not hasattr(signal, "pidfd_send_signal"):
        raise LauncherError("Linux pidfd support is required")
    fd = os.pidfd_open(os.getpid())
    os.close(fd)
    source = args.source.resolve(strict=True)
    example = source / ".env.example"
    init = source / "scripts/local-init.sql"
    bootstrap = source / "scripts/queue-bootstrap.sql"
    pinned(example, EXAMPLE_SHA256)
    pinned(init, INIT_SHA256)
    pinned(bootstrap, BOOTSTRAP_SHA256)
    if any("," in str(path) for path in (init, bootstrap)):
        raise LauncherError("The initializer path cannot contain a comma")
    port = APP_DB_PORT if args.phase == "app" else TEST_DB_PORT
    database = "lawyerbano" if args.phase == "app" else "lawyerbano_test"
    settings = urls(example, port, database)
    if args.phase == "app":
        if not all((args.api, args.api_sha256, args.seed, args.seed_sha256)):
            raise LauncherError("App phase requires pinned API and local sample seed binaries")
        pinned(args.api, args.api_sha256)
        pinned(args.seed, args.seed_sha256)
        probe_port(API_PORT)
    probe_port(port)
    if not Path(DOCKER).is_file():
        raise LauncherError("Docker is not installed at the required local path")
    if not {6, 7}.issubset(os.sched_getaffinity(0)):
        raise LauncherError("Admitted CPUs 6 and 7 are unavailable")
    os.sched_setaffinity(0, {6, 7})
    state = Path(tempfile.mkdtemp(prefix="lawyerbano-28-local-", dir=args.state_parent))
    os.chmod(state, 0o700)
    (state / "docker-config").mkdir(mode=0o700)
    env = {"PATH": "/usr/bin:/bin", "HOME": str(state), "LANG": "C.UTF-8",
           "DOCKER_HOST": "unix:///var/run/docker.sock", "DOCKER_CONFIG": str(state / "docker-config"),
           "POSTGRES_PASSWORD": secrets.token_urlsafe(32)}
    app_env = {"PATH": "/usr/bin:/bin", "HOME": str(state), "LANG": "C.UTF-8",
               "APP_ENV": "development", "PORT": str(API_PORT),
               "GOMEMLIMIT": "850MiB", "GOMAXPROCS": "2",
               "ALLOWED_ORIGINS": "http://127.0.0.1:3187", "RATE_LIMIT_HMAC_KEY": secrets.token_hex(32),
               **settings}
    task = secrets.token_hex(12)
    cid = None
    api = None
    debt = False
    for sig in (signal.SIGINT, signal.SIGTERM):
        signal.signal(sig, request_stop)
    print(f"Private state: {state}", flush=True)
    try:
        rc, _ = command([DOCKER, "image", "inspect", IMAGE], env)
        if rc:
            raise LauncherError("Pinned image unavailable locally; no pull attempted")
        if STOP_REQUESTED:
            raise LauncherError("Launch cancelled before container creation")
        create = [DOCKER, "create", "--pull=never", "--name", f"lawyerbano-28-{task}",
                  "--label", "ao.session=lawyerbano-28", "--label", f"lawyerbano.task={task}",
                  "--memory", "1g", "--cpuset-cpus", "6,7", "--publish", f"127.0.0.1:{port}:5432",
                  "--env", "POSTGRES_PASSWORD", "--env", f"POSTGRES_DB={database}",
                  "--mount", f"type=bind,src={init},dst=/docker-entrypoint-initdb.d/00-init.sql,readonly",
                  "--mount", f"type=bind,src={bootstrap},dst=/docker-entrypoint-initdb.d/01-queue-bootstrap.sql,readonly", IMAGE]
        rc, output = command(create, env)
        if rc or not re.fullmatch(rb"[0-9a-f]{64}\s*", output):
            raise CustodyError("Container creation failed or identity was ambiguous; inspect settlement")
        cid = output.decode().strip()
        private_json(state / "ownership.json", {"container_id": cid, "task": task, "phase": args.phase,
                                               "port": port, "database": database, "source": str(source)})
        if STOP_REQUESTED:
            raise LauncherError("Launch cancelled before starting the owned container")
        rc, _ = command([DOCKER, "start", cid], env)
        if rc:
            raise LauncherError("Owned container did not start")
        deadline = time.monotonic() + 60
        ready = False
        while time.monotonic() < deadline and not STOP_REQUESTED:
            rc, _ = command([DOCKER, "exec", cid, "pg_isready", "-h", "127.0.0.1", "-U", "postgres", "-d", database], env, 5)
            if rc == 0:
                ready = True
                break
            time.sleep(0.5)
        if not ready or STOP_REQUESTED:
            raise LauncherError("Owned database did not become ready")
        print(f"Owned database ready at 127.0.0.1:{port}, container {cid}", flush=True)
        if args.phase == "test-db":
            private_json(state / "test-env.json", {"TEST_DATABASE_URL": settings["DATABASE_URL"],
                                                   "TEST_MIGRATION_DATABASE_URL": settings["MIGRATION_DATABASE_URL"]})
            print(f"Private test configuration: {state / 'test-env.json'}", flush=True)
        else:
            rc, _ = command([str(args.seed.resolve()), "--local-sample"], app_env, 90)
            if rc or STOP_REQUESTED:
                raise LauncherError("Local sample initialization failed or was interrupted")
            api = Child([str(args.api.resolve())], app_env)
            if not wait_api(api):
                raise LauncherError("Owned API did not establish public API readiness")
            print(f"Owned API ready at http://127.0.0.1:{API_PORT}; sample data is local only", flush=True)
        while not STOP_REQUESTED:
            if api is not None and os.waitid(os.P_PID, api.proc.pid, os.WEXITED | os.WNOHANG | os.WNOWAIT) is not None:
                raise LauncherError("Owned API exited; retaining local data")
            time.sleep(0.2)
    except CustodyError:
        debt = True
        raise
    finally:
        if api is not None:
            try:
                api.stop()
            except (OSError, LauncherError):
                debt = True
                print("API settlement debt; owned database retained running", file=sys.stderr, flush=True)
        if cid and not debt:
            try:
                rc, _ = command([DOCKER, "stop", "--time", "10", cid], env, 20, cleanup=True)
                if rc:
                    debt = True
                    print("Container settlement debt; retain recorded identity", file=sys.stderr, flush=True)
            except (OSError, LauncherError):
                debt = True
                print("Container settlement debt; retain recorded identity", file=sys.stderr, flush=True)
        if cid:
            print(f"Container and state retained: {cid} {state}", flush=True)
        if debt:
            raise LauncherError("Owned resources did not fully settle")


if __name__ == "__main__":
    try:
        main()
    except (LauncherError, OSError, ValueError) as exc:
        print(f"Local launcher refused or stopped: {exc}", file=sys.stderr)
        sys.exit(1)
