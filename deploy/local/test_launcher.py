import importlib.util
import io
import os
from pathlib import Path
import signal
import subprocess
import tempfile
import types
from email.message import Message
import urllib.response
import unittest
from unittest import mock


spec = importlib.util.spec_from_file_location("local_launcher", Path(__file__).with_name("launcher.py"))
launcher = importlib.util.module_from_spec(spec)
spec.loader.exec_module(launcher)


class LauncherTests(unittest.TestCase):
    def test_database_initializers_match_reviewed_pins(self):
        source = Path(__file__).resolve().parents[2]
        launcher.pinned(source / "scripts/local-init.sql", launcher.INIT_SHA256)
        launcher.pinned(source / "scripts/queue-bootstrap.sql", launcher.BOOTSTRAP_SHA256)

    def example(self, runtime_host="127.0.0.1", owner="lawyerbano_owner"):
        directory = Path(tempfile.mkdtemp(prefix="lawyerbano-local-fixture-"))
        path = directory / "example"
        path.write_text(
            f"DATABASE_URL=postgres://lawyerbano_app:example@{runtime_host}:55433/lawyerbano?sslmode=disable\n"
            f"MIGRATION_DATABASE_URL=postgres://{owner}:example@127.0.0.1:55433/lawyerbano?sslmode=disable\n"
        )
        return path

    def test_urls_are_retargeted_to_the_owned_test_database(self):
        settings = launcher.urls(self.example(), 55488, "lawyerbano_test")
        self.assertIn("@127.0.0.1:55488/lawyerbano_test?", settings["DATABASE_URL"])
        self.assertIn("@127.0.0.1:55488/lawyerbano_test?", settings["MIGRATION_DATABASE_URL"])

    def test_nonlocal_and_shared_identity_are_refused(self):
        with self.assertRaises(launcher.LauncherError):
            launcher.urls(self.example(runtime_host="example.invalid"), 55487, "lawyerbano")
        with self.assertRaises(launcher.LauncherError):
            launcher.urls(self.example(owner="lawyerbano_app"), 55487, "lawyerbano")

    def test_acknowledgement_precedes_any_resource_action(self):
        with mock.patch("sys.argv", ["launcher", "app", "--source", "/nonexistent"]), \
             mock.patch.object(launcher, "command") as command:
            with self.assertRaises(launcher.LauncherError):
                launcher.main()
            command.assert_not_called()

    def test_configuration_file_is_private_and_not_overwritten(self):
        directory = Path(tempfile.mkdtemp(prefix="lawyerbano-local-fixture-"))
        path = directory / "fixture.json"
        launcher.private_json(path, {"synthetic": "fixture"})
        self.assertEqual(os.stat(path).st_mode & 0o777, 0o600)
        with self.assertRaises(FileExistsError):
            launcher.private_json(path, {})

    def test_timeout_signals_only_the_retained_pidfd(self):
        child = launcher.Child.__new__(launcher.Child)
        child.pidfd = 37
        child.proc = mock.Mock()
        child.proc.returncode = -9
        child.proc.communicate.side_effect = [subprocess.TimeoutExpired("fixture", 1), (b"", b"")]
        with mock.patch.object(signal, "pidfd_send_signal") as send, mock.patch.object(os, "close") as close:
            code, _ = child.finish(1)
        self.assertEqual(code, -9)
        send.assert_called_once_with(37, signal.SIGKILL)
        close.assert_called_once_with(37)
        child.proc.kill.assert_not_called()

    def test_child_uses_the_private_working_directory(self):
        proc = mock.Mock(pid=456)
        with mock.patch.object(launcher.subprocess, "Popen", return_value=proc) as popen, \
             mock.patch.object(launcher.os, "pidfd_open", return_value=39):
            child = launcher.Child(["fixture"], {"HOME": "/private-fixture"})
        self.assertEqual(child.pidfd, 39)
        self.assertEqual(popen.call_args.kwargs["cwd"], "/private-fixture")
        self.assertEqual(popen.call_args.kwargs["env"], {"HOME": "/private-fixture"})

    def test_reaper_preconditions_refuse_ignored_sigchld_and_competing_threads(self):
        launcher.custody_precondition()
        with mock.patch.object(signal, "getsignal", return_value=signal.SIG_IGN):
            with self.assertRaises(launcher.LauncherError):
                launcher.custody_precondition()
        with mock.patch.object(Path, "iterdir", return_value=iter([Path("1"), Path("2")])):
            with self.assertRaises(launcher.LauncherError):
                launcher.custody_precondition()
        with mock.patch.object(launcher.sys, "flags", types.SimpleNamespace(isolated=0, no_site=1)):
            with self.assertRaises(launcher.LauncherError):
                launcher.custody_precondition()

    def test_lost_acquisition_does_not_fall_back_to_numeric_signal(self):
        proc = mock.Mock(pid=456)
        with mock.patch.object(launcher.subprocess, "Popen", return_value=proc), \
             mock.patch.object(launcher.os, "pidfd_open", side_effect=OSError("fixture")):
            with self.assertRaises(launcher.CustodyError):
                launcher.Child(["fixture"], {"HOME": "/private-fixture"})
        proc.kill.assert_not_called()
        proc.terminate.assert_not_called()

    def test_cancelled_admission_refuses_spawn_but_allows_cleanup(self):
        proc = mock.Mock(pid=456)
        with mock.patch.object(launcher, "STOP_REQUESTED", True), \
             mock.patch.object(launcher.subprocess, "Popen", return_value=proc) as popen, \
             mock.patch.object(launcher.os, "pidfd_open", return_value=39):
            with self.assertRaises(launcher.LauncherError):
                launcher.Child(["fixture"], {"HOME": "/private-fixture"})
            popen.assert_not_called()
            launcher.Child(["cleanup"], {"HOME": "/private-fixture"}, cleanup=True)
            popen.assert_called_once()

    def test_cancellation_after_admission_holds_possible_effects(self):
        proc = mock.Mock(pid=456)
        def spawn(*_args, **_kwargs):
            launcher.STOP_REQUESTED = True
            return proc
        with mock.patch.object(launcher, "STOP_REQUESTED", False), \
             mock.patch.object(launcher.subprocess, "Popen", side_effect=spawn), \
             mock.patch.object(launcher.os, "pidfd_open", return_value=39), \
             mock.patch.object(launcher.Child, "stop") as stop:
            with self.assertRaises(launcher.CustodyError):
                launcher.Child(["fixture"], {"HOME": "/private-fixture"})
            stop.assert_called_once()

    def test_cancel_on_database_ready_never_admits_seed_or_api(self):
        source = Path(tempfile.mkdtemp(prefix="lawyerbano-local-fixture-source-"))
        calls = []
        def fake_command(args, _env, timeout=20, cleanup=False):
            calls.append((args, cleanup))
            if args[1] == "create":
                return 0, b"a" * 64
            if args[1] == "exec":
                launcher.STOP_REQUESTED = True
            return 0, b""
        argv = ["launcher", "app", "--source", str(source), "--api", "/tmp/api",
                "--api-sha256", "a", "--seed", "/tmp/seed", "--seed-sha256", "b",
                "--ack-local-db-writes"]
        with mock.patch.object(launcher, "STOP_REQUESTED", False), \
             mock.patch("sys.argv", argv), mock.patch.object(launcher, "pinned"), \
             mock.patch.object(launcher, "urls", return_value={"DATABASE_URL": "fixture", "MIGRATION_DATABASE_URL": "fixture"}), \
             mock.patch.object(launcher, "probe_port"), mock.patch.object(launcher.os, "pidfd_open", return_value=39), \
             mock.patch.object(launcher.os, "close"), mock.patch.object(launcher.os, "sched_getaffinity", return_value={6, 7}), \
             mock.patch.object(launcher.os, "sched_setaffinity"), mock.patch.object(launcher.signal, "signal"), \
             mock.patch.object(launcher, "command", side_effect=fake_command), mock.patch.object(launcher, "Child") as child, \
             mock.patch("builtins.print"):
            with self.assertRaises(launcher.LauncherError):
                launcher.main()
        child.assert_not_called()
        self.assertEqual([args[1] for args, _ in calls], ["image", "create", "start", "exec", "stop"])
        create = calls[1][0]
        mounts = [create[i + 1] for i, value in enumerate(create) if value == "--mount"]
        self.assertEqual(mounts, [
            f"type=bind,src={source}/scripts/local-init.sql,dst=/docker-entrypoint-initdb.d/00-init.sql,readonly",
            f"type=bind,src={source}/scripts/queue-bootstrap.sql,dst=/docker-entrypoint-initdb.d/01-queue-bootstrap.sql,readonly",
        ])
        self.assertTrue(calls[-1][1])

    def test_unsettled_seed_never_stops_the_owned_database(self):
        for failure in ("communicate", "signal"):
            with self.subTest(failure=failure):
                source = Path(tempfile.mkdtemp(prefix="lawyerbano-local-fixture-source-"))
                calls = []
                real_command = launcher.command
                proc = mock.Mock(pid=456)
                proc.communicate.side_effect = (OSError("fixture") if failure == "communicate"
                                                else subprocess.TimeoutExpired("fixture", 1))
                def fake_command(args, env, timeout=20, cleanup=False):
                    calls.append((args, cleanup))
                    if args[0] == "/tmp/seed":
                        return real_command(args, env, timeout, cleanup)
                    if args[1] == "create":
                        return 0, b"a" * 64
                    return 0, b""
                argv = ["launcher", "app", "--source", str(source), "--api", "/tmp/api",
                        "--api-sha256", "a", "--seed", "/tmp/seed", "--seed-sha256", "b",
                        "--ack-local-db-writes"]
                with mock.patch.object(launcher, "STOP_REQUESTED", False), \
                     mock.patch("sys.argv", argv), mock.patch.object(launcher, "pinned"), \
                     mock.patch.object(launcher, "urls", return_value={"DATABASE_URL": "fixture", "MIGRATION_DATABASE_URL": "fixture"}), \
                     mock.patch.object(launcher, "probe_port"), mock.patch.object(launcher.os, "pidfd_open", return_value=39), \
                     mock.patch.object(launcher.os, "close"), mock.patch.object(launcher.os, "sched_getaffinity", return_value={6, 7}), \
                     mock.patch.object(launcher.os, "sched_setaffinity"), mock.patch.object(launcher.signal, "signal"), \
                     mock.patch.object(launcher.signal, "pidfd_send_signal", side_effect=PermissionError("fixture")), \
                     mock.patch.object(launcher.subprocess, "Popen", return_value=proc), \
                     mock.patch.object(launcher, "command", side_effect=fake_command), mock.patch("builtins.print"):
                    with self.assertRaisesRegex(launcher.LauncherError, "did not fully settle"):
                        launcher.main()
                self.assertEqual([args[1] for args, _ in calls], ["image", "create", "start", "exec", "--local-sample"])
                proc.kill.assert_not_called()
                proc.terminate.assert_not_called()

    def test_settled_api_stops_only_the_captured_container(self):
        source = Path(tempfile.mkdtemp(prefix="lawyerbano-local-fixture-source-"))
        calls = []
        cid = "b" * 64
        def fake_command(args, _env, timeout=20, cleanup=False):
            calls.append((args, cleanup))
            return (0, cid.encode()) if args[1] == "create" else (0, b"")
        def ready(_child):
            launcher.STOP_REQUESTED = True
            return True
        argv = ["launcher", "app", "--source", str(source), "--api", "/tmp/api",
                "--api-sha256", "a", "--seed", "/tmp/seed", "--seed-sha256", "b",
                "--ack-local-db-writes"]
        with mock.patch.object(launcher, "STOP_REQUESTED", False), \
             mock.patch("sys.argv", argv), mock.patch.object(launcher, "pinned"), \
             mock.patch.object(launcher, "urls", return_value={"DATABASE_URL": "fixture", "MIGRATION_DATABASE_URL": "fixture"}), \
             mock.patch.object(launcher, "probe_port"), mock.patch.object(launcher.os, "pidfd_open", return_value=39), \
             mock.patch.object(launcher.os, "close"), mock.patch.object(launcher.os, "sched_getaffinity", return_value={6, 7}), \
             mock.patch.object(launcher.os, "sched_setaffinity"), mock.patch.object(launcher.signal, "signal"), \
             mock.patch.object(launcher, "command", side_effect=fake_command), mock.patch.object(launcher, "Child") as child, \
             mock.patch.object(launcher, "wait_api", side_effect=ready), mock.patch("builtins.print"):
            launcher.main()
        child.return_value.stop.assert_called_once()
        self.assertEqual(calls[-1][0], [launcher.DOCKER, "stop", "--time", "10", cid])
        self.assertTrue(calls[-1][1])

    def test_unsettled_child_retains_handle_and_reports_debt(self):
        child = launcher.Child.__new__(launcher.Child)
        child.pidfd = 38
        child.proc = mock.Mock()
        child.proc.communicate.side_effect = subprocess.TimeoutExpired("fixture", 1)
        with mock.patch.object(signal, "pidfd_send_signal"), mock.patch.object(os, "close") as close:
            with self.assertRaises(launcher.CustodyError):
                child.finish(1)
        close.assert_not_called()
        child.proc.kill.assert_not_called()

    def test_unowned_listener_is_not_probed(self):
        child = mock.Mock()
        child.proc.pid = 123
        with mock.patch.object(launcher.os, "waitid", return_value=None), \
             mock.patch.object(launcher, "owned_listener", return_value=False), \
             mock.patch.object(launcher.time, "monotonic", side_effect=[0, 0, 2]), \
             mock.patch.object(launcher.time, "sleep"), \
             mock.patch.object(launcher.urllib.request, "build_opener") as opener:
            self.assertFalse(launcher.wait_api(child, timeout=1))
        opener.return_value.open.assert_not_called()

    def test_redirect_is_refused_and_valid_readiness_is_accepted(self):
        handler = launcher.RejectRedirect()
        self.assertIsNone(handler.redirect_request(None, None, 302, "", {}, "https://external.invalid/"))
        child = mock.Mock()
        child.proc.pid = 123
        response = mock.MagicMock()
        response.status = 200
        response.read.return_value = b'{"data":{"status":"ready","scope":"public_api"}}'
        opener = mock.MagicMock()
        opener.open.return_value.__enter__ = mock.Mock(return_value=response)
        opener.open.return_value.__exit__ = mock.Mock(return_value=False)
        with mock.patch.object(launcher.os, "waitid", return_value=None), \
             mock.patch.object(launcher, "owned_listener", return_value=True), \
             mock.patch.object(launcher.urllib.request, "build_opener", return_value=opener) as build:
            self.assertTrue(launcher.wait_api(child, timeout=1))
        self.assertTrue(any(isinstance(x, launcher.RejectRedirect) for x in build.call_args.args))
        opener.open.assert_called_once_with("http://127.0.0.1:48187/health/ready", timeout=1)

    def test_readiness_redirect_never_requests_external_target(self):
        requested = []
        class FixtureTransport(launcher.urllib.request.BaseHandler):
            handler_order = 100
            def http_open(self, request):
                requested.append(request.full_url)
                headers = Message()
                headers["Location"] = "https://external.invalid/"
                response = urllib.response.addinfourl(io.BytesIO(b""), headers, request.full_url, 302)
                response.msg = "Found"
                return response
            def https_open(self, request):
                requested.append(request.full_url)
                raise AssertionError("An external request was attempted")
        opener = launcher.urllib.request.build_opener(
            launcher.urllib.request.ProxyHandler({}), launcher.RejectRedirect(), FixtureTransport())
        child = mock.Mock()
        child.proc.pid = 123
        with mock.patch.object(launcher.os, "waitid", return_value=None), \
             mock.patch.object(launcher, "owned_listener", return_value=True), \
             mock.patch.object(launcher.time, "monotonic", side_effect=[0, 0, 2]), \
             mock.patch.object(launcher.time, "sleep"), \
             mock.patch.object(launcher.urllib.request, "build_opener", return_value=opener):
            self.assertFalse(launcher.wait_api(child, timeout=1))
        self.assertEqual(requested, ["http://127.0.0.1:48187/health/ready"])


if __name__ == "__main__":
    unittest.main()
