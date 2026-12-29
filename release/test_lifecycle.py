import errno
import fcntl
import json
import os
from pathlib import Path
import pty
import select
import shutil
import signal
import subprocess
import tempfile
import time
import unittest


HERE = Path(__file__).parent
RELEASE = "0123456789ab-42"

SYSTEMCTL = """#!/bin/sh
[ "$1" = --user ] || exit 2
printf '%s\n' "$*" >> "$CALLS"
shift
case "$1" in
  show)
    if [ -f "$ACTIVE" ]; then echo ActiveState=active; else echo ActiveState=inactive; fi
    if [ -f "$UNIT" ]; then echo "FragmentPath=$UNIT"; else echo FragmentPath=; fi ;;
  is-enabled)
    if [ -f "$ENABLED" ]; then echo enabled; else echo disabled; exit 1; fi ;;
  stop) [ -z "${STOP_FAIL:-}" ] && rm -f "$ACTIVE" ;;
  disable) [ -z "${STOP_FAIL:-}" ] && rm -f "$ACTIVE" "$ENABLED" ;;
  enable) : > "$ACTIVE"; : > "$ENABLED" ;;
  daemon-reload) ;;
  *) exit 2 ;;
esac
"""

LAUNCHCTL = """#!/bin/sh
printf '%s\n' "$*" >> "$CALLS"
case "$1" in
  print)
    if [ -f "$ACTIVE" ]; then printf '\tpath = %s\n' "$UNIT"
    else echo "Could not find service"; exit 1; fi ;;
  bootout) [ -z "${STOP_FAIL:-}" ] && rm -f "$ACTIVE" ;;
  *) exit 2 ;;
esac
"""


class LifecycleTest(unittest.TestCase):
    def setUp(self):
        scratch = tempfile.TemporaryDirectory(prefix="breans-lifecycle-")
        self.addCleanup(scratch.cleanup)
        self.base = Path(scratch.name).resolve()
        self.app = self.base / "data" / "breans-my-computer"
        self.version = self.app / "versions" / RELEASE
        self.version.mkdir(parents=True)
        self.computer = self.app / "computer"
        self.computer.mkdir()
        (self.computer / "machine").mkdir()
        (self.app / "bin").mkdir()
        (self.app / "state").mkdir()
        (self.app / "current").symlink_to(f"versions/{RELEASE}")
        (self.app / "last-good").symlink_to(f"versions/{RELEASE}")
        (self.version / "complete").write_text(f"{RELEASE}\n")
        (self.version / "release.json").write_text("{}\n")
        (self.version / "release.json.sig").write_text("fixture\n")
        self.launcher = self.app / "bin" / "breans"
        shutil.copyfile(HERE / "shim.sh", self.launcher)
        self.launcher.chmod(0o755)
        shutil.copyfile(HERE / "shim.sh", self.version / "shim.sh")
        shutil.copyfile(HERE / "breans.sh", self.version / "breans.sh")
        self.stub_bin = self.base / "stub-bin"
        self.stub_bin.mkdir()
        self.env = {
            "HOME": str(self.base),
            "XDG_DATA_HOME": str(self.base / "data"),
            "XDG_CONFIG_HOME": str(self.base / "config"),
            "PATH": f"{self.stub_bin}:/usr/bin:/bin",
            "LC_ALL": "C",
            "BREANS_WORK_SESSIONS": "false",
            "BREANS_SHIM_STOP_WAIT": "0",
            "CALLS": str(self.base / "calls"),
            "ACTIVE": str(self.base / "active"),
            "ENABLED": str(self.base / "enabled"),
        }
        self.stub("systemctl", SYSTEMCTL)
        self.stub("launchctl", LAUNCHCTL)
        self.pick_os("Linux")

    def pick_os(self, name):
        self.stub("uname", f"#!/bin/sh\necho {name}\n")
        if name == "Linux":
            self.unit = self.base / "config/systemd/user/breans-my-computer-worker.service"
            self.definition = f'[Service]\nExecStart="{self.launcher}" start\n'
        else:
            self.unit = self.base / "Library/LaunchAgents/com.breans-my-computer.worker.plist"
            self.definition = f"<key>ProgramArguments</key><array><string>{self.launcher}</string><string>start</string></array>\n"
        self.env["UNIT"] = str(self.unit)

    def stub(self, name, body):
        path = self.stub_bin / name
        path.write_text(body)
        path.chmod(0o755)

    def service(self):
        self.unit.parent.mkdir(parents=True, exist_ok=True)
        self.unit.write_text(self.definition)
        Path(self.env["ACTIVE"]).touch()
        Path(self.env["ENABLED"]).touch()

    def run_command(self, *args):
        return subprocess.run([self.launcher, *args], env=self.env, cwd=self.base, capture_output=True,
                              text=True, timeout=30, stdin=subprocess.DEVNULL, start_new_session=True)

    def calls(self):
        record = Path(self.env["CALLS"])
        return record.read_text() if record.exists() else ""

    def test_status_is_local_and_does_not_recover_a_pending_switch(self):
        self.service()
        pending = self.app / "state/pending"
        pending.write_text("fedcba987654 43 2\n")
        (self.computer / "orch-url").write_text("https://private-pairing.invalid\n")
        (self.computer / "work").write_text("on\n")
        result = self.run_command("status")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn(f"Selected release: {RELEASE}", result.stdout)
        self.assertIn("Pairing is stored locally", result.stdout)
        self.assertIn("Work is enabled", result.stdout)
        self.assertIn("The switch to fedcba987654-43 is pending.", result.stdout)
        self.assertIn("active. Autostart: yes", result.stdout)
        self.assertNotIn("private-pairing", result.stdout)
        self.assertEqual(pending.read_text(), "fedcba987654 43 2\n")
        self.assertNotIn("stop ", self.calls())

    def test_support_diagnostics_preview_and_consent(self):
        destination = self.base / "report"
        destination.mkdir()
        (self.computer / "orch-url").write_text("https://private-pairing.invalid\n")
        (self.computer / "worker.log").write_text("private chat fixture")
        (self.app / "state/update-requested").write_text("fedcba987654 43 fixture-digest\n")
        preview = self.run_command("diagnostics")
        self.assertEqual(preview.returncode, 0, preview.stderr)
        expected = {
            "schema": 1, "os": "Linux", "selected_release": RELEASE, "update": "waiting",
            "arch": json.loads(preview.stdout)["arch"], "autostart": "no",
            "service": "inactive", "worker_present": "no",
        }
        self.assertEqual(json.loads(preview.stdout), expected)
        self.assertIn(expected["arch"], {"amd64", "arm64", "unknown"})
        cancelled = self.run_command("diagnostics", "--save", destination)
        self.assertIn("Cancelled.", cancelled.stdout)
        self.assertEqual(list(destination.iterdir()), [])

        pid, tty = pty.fork()
        if pid == 0:
            os.execve(self.launcher, [str(self.launcher), "diagnostics", "--save", str(destination)], self.env)
        try:
            text = bytearray()
            deadline = time.monotonic() + 10
            answered = False
            while time.monotonic() < deadline:
                ready, _, _ = select.select([tty], [], [], max(0, deadline - time.monotonic()))
                if not ready:
                    self.fail("diagnostics did not finish")
                try:
                    chunk = os.read(tty, 4096)
                except OSError as error:
                    if error.errno == errno.EIO:
                        break
                    raise
                if not chunk:
                    break
                text.extend(chunk)
                if not answered and b"(y/N)" in text:
                    self.assertIn(b'"schema": 1', text)
                    self.assertEqual(list(destination.iterdir()), [])
                    os.write(tty, b"y\n")
                    answered = True
            else:
                self.fail("diagnostics did not finish")
            self.assertTrue(answered)
            self.assertIn(b"Report saved:", text)
        finally:
            os.close(tty)
            reaped, _ = os.waitpid(pid, os.WNOHANG)
            if not reaped:
                os.kill(pid, signal.SIGKILL)
                os.waitpid(pid, 0)
        report, = destination.iterdir()
        self.assertEqual(json.loads(report.read_text()), expected)
        self.assertEqual(report.stat().st_mode & 0o777, 0o600)

    def test_cancelled_reset_and_uninstall_make_no_local_changes(self):
        self.service()
        key = self.computer / "machine/machine-key.json"
        key.write_text("fixture")
        for command in ("reset", "uninstall"):
            result = self.run_command(command)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn("Cancelled.", result.stdout)
        self.assertEqual(self.calls(), "")
        self.assertTrue(self.unit.is_file())
        self.assertTrue(key.is_file())
        self.assertTrue(self.version.is_dir())

    def test_stop_keeps_autostart_on_linux_and_mac(self):
        for os_name in ("Linux", "Darwin"):
            with self.subTest(os_name=os_name):
                self.pick_os(os_name)
                self.service()
                result = self.run_command("stop")
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertIn("The local worker is stopped", result.stdout)
                self.assertTrue(self.unit.is_file())
                self.assertFalse(Path(self.env["ACTIVE"]).exists())
        self.assertIn(" stop ", self.calls())
        self.assertIn("bootout ", self.calls())

    def test_stop_also_terminates_a_tracked_foreground_worker(self):
        worker_ready = self.base / "worker-ready"
        worker = self.version / "hostworker"
        worker.write_text("""#!/bin/sh
if [ "${1:-}" = -action ]; then echo none; exit; fi
: > "$READY"
trap 'exit 0' TERM
while :; do sleep 0.1; done
""")
        worker.chmod(0o755)
        (self.computer / "orch-url").write_text("https://fixture.invalid\n")
        (self.computer / "host-id").write_text("fixture\n")
        (self.computer / "vault.key").write_text("fixture\n")
        (self.computer / "executor").write_text("none\n")
        with subprocess.Popen([self.launcher, "start"], env=dict(self.env, READY=str(worker_ready)),
                              stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, start_new_session=True) as started:
            try:
                deadline = time.monotonic() + 5
                while not worker_ready.exists() and started.poll() is None and time.monotonic() < deadline:
                    time.sleep(0.05)
                self.assertTrue(worker_ready.exists(), "fixture did not start")
                result = self.run_command("stop")
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertIsNotNone(started.poll(), "foreground shim did not exit")
            finally:
                if started.poll() is None:
                    started.terminate()
                    started.wait(timeout=5)

    def test_reset_erases_only_pairing_after_stop(self):
        self.service()
        key = self.computer / "machine/machine-key.json"
        key.write_text("fixture")
        project = self.computer / "project"
        project.write_text("keep")
        (self.computer / "orch-url").write_text("https://fixture.invalid\n")
        result = self.run_command("reset", "--yes")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse(self.unit.exists())
        self.assertFalse(key.exists())
        self.assertFalse((self.computer / "orch-url").exists())
        self.assertEqual(project.read_text(), "keep")

    def test_uninstall_preserves_all_data_and_the_serial_floor(self):
        self.service()
        project = self.app / "my-project"
        project.write_text("keep")
        data = self.base / ".breans/workcore"
        data.mkdir(parents=True)
        (data / "project.db").write_text("keep")
        key = self.computer / "machine/machine-key.json"
        key.write_text("fixture")
        caches = self.base / ".cache/Breans"
        module = caches / "projects/0f/files/go-mod/m"
        module.mkdir(parents=True)
        (module / "m.go").write_text("package m")
        module.chmod(0o500)  # as Go leaves its modules
        (caches / "other").write_text("keep")
        result = self.run_command("uninstall", "--yes")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse((caches / "projects").exists())
        self.assertEqual((caches / "other").read_text(), "keep")
        self.assertFalse(self.unit.exists())
        self.assertFalse(self.launcher.exists())
        self.assertFalse(self.version.exists())
        self.assertEqual(os.readlink(self.app / "current"), f"versions/{RELEASE}")
        self.assertFalse((self.app / "current").exists())
        self.assertEqual(project.read_text(), "keep")
        self.assertEqual((data / "project.db").read_text(), "keep")
        self.assertTrue(key.is_file())

    def test_uninstall_refuses_ambiguous_release_content_before_stopping(self):
        self.service()
        user_file = self.version / "local-note"
        user_file.write_text("keep")
        result = self.run_command("uninstall", "--yes")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("unclear", result.stderr)
        self.assertEqual(user_file.read_text(), "keep")
        self.assertEqual(self.calls(), "")
        self.assertTrue(self.launcher.is_file())

    def test_uninstall_refuses_a_foreign_service_or_failed_stop(self):
        self.service()
        for foreign in (True, False):
            with self.subTest(foreign=foreign):
                self.unit.write_text(self.definition if not foreign else '[Service]\nExecStart="/bin/false"\n')
                self.env["STOP_FAIL"] = "1"
                result = self.run_command("uninstall", "--yes")
                self.assertNotEqual(result.returncode, 0)
                self.assertTrue(self.unit.is_file())
                self.assertTrue(self.launcher.is_file())
                self.assertTrue(self.version.is_dir())
                self.assertEqual(" disable " in self.calls(), not foreign)

    def test_removal_waits_for_the_lifecycle_lock_and_retries_after_exit(self):
        self.service()
        key = self.computer / "machine/machine-key.json"
        key.write_text("fixture")
        lock_path = self.app / "state/cli-change.lock"
        ready = self.base / "lock-held"
        code = """
import fcntl, sys, time
with open(sys.argv[1], 'a') as lock:
    fcntl.flock(lock, fcntl.LOCK_EX)
    open(sys.argv[2], 'w').close()
    time.sleep(60)
"""
        with subprocess.Popen([shutil.which("python3"), "-c", code, lock_path, ready]) as holder:
            try:
                deadline = time.monotonic() + 5
                while not ready.exists() and holder.poll() is None and time.monotonic() < deadline:
                    time.sleep(0.05)
                self.assertTrue(ready.exists())
                for command in ("reset", "uninstall"):
                    blocked = self.run_command(command, "--yes")
                    self.assertNotEqual(blocked.returncode, 0)
                    self.assertIn("another local operation", blocked.stderr)
                self.assertEqual(self.calls(), "")
                self.assertTrue(key.exists())
            finally:
                holder.kill()
                holder.wait(timeout=5)
        with lock_path.open() as lock:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        reset = self.run_command("reset", "--yes")
        self.assertEqual(reset.returncode, 0, reset.stderr)
        self.assertFalse(key.exists())

    def test_secure_keeps_old_credentials_until_confirmed_and_rewrapped(self):
        for name, value in (("host-id", "fixture-host"), ("identity.json", "old"), ("executor", "none"),
                            ("orch-url", "https://fixture.invalid"), ("vault.key", "synthetic"),
                            ("machine/machine-key.json", "sealed")):
            (self.computer / name).write_text(value + "\n")
        hostpair = self.version / "hostpair"
        hostpair.write_text("""#!/bin/sh
[ "$HOST_PROVIDER_VAULT_KEY_ID" = device-v2 ] || exit 4
[ -z "$HOST_PROVIDER_VAULT_KEY$HOST_PROVIDER_VAULT_PREVIOUS_KEYS" ] || exit 5
case "$2" in
  secure) echo new ;;
  install-start) cat >/dev/null; echo '{"id":"fixture-pair","userCode":"ABCD-EFGH"}' ;;
  install-wait) [ "$ALLOW" = yes ] || exit 2 ;;
  *) exit 2 ;;
esac
""")
        hostpair.chmod(0o700)
        self.service()
        result = self.run_command("secure")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((self.computer / "identity.next").read_text().strip(), "new")
        self.env.update(BREANS_CONNECT="ci1.fixture", BREANS_ORCH="https://fixture.invalid",
                        HOST_PROVIDER_VAULT_KEY="synthetic", HOST_PROVIDER_VAULT_PREVIOUS_KEYS="synthetic")
        result = self.run_command("connect")
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual((self.computer / "identity.json").read_text().strip(), "old")
        self.assertTrue((self.computer / "vault.key").exists())
        self.assertTrue((self.computer / "machine/machine-key.json").exists())
        self.env.pop("BREANS_CONNECT")
        self.env["ALLOW"] = "yes"
        result = self.run_command("connect")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((self.computer / "identity.json").read_text().strip(), "new")
        for name in ("identity.next", "vault.key", "machine/machine-key.json", "install-request"):
            self.assertFalse((self.computer / name).exists())

    def test_resume_completed_replacement_after_install_request_is_gone(self):
        for name, value in (("host-id", "fixture-host"), ("identity.json", "old"), ("executor", "none"),
                            ("orch-url", "https://fixture.invalid"), ("vault.key", "synthetic"),
                            ("machine/machine-key.json", "sealed"), ("identity.next", "staged")):
            (self.computer / name).write_text(value + "\n")
        hostpair = self.version / "hostpair"
        hostpair.write_text("""#!/bin/sh
[ "$2" = resume ] && [ "$HOST_ORCH_URL" = https://fixture.invalid ] && [ "$VERIFIED" = yes ]
""")
        hostpair.chmod(0o700)
        self.service()
        self.assertNotEqual(self.run_command("connect").returncode, 0)
        self.assertTrue((self.computer / "vault.key").exists())
        self.env["VERIFIED"] = "yes"
        result = self.run_command("connect")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse((self.computer / "vault.key").exists())
        self.assertEqual((self.computer / "identity.json").read_text().strip(), "staged")

    def test_reset_preserves_legacy_secrets_until_protected_even_without_enrollment(self):
        hostpair = self.version / "hostpair"
        hostpair.write_text("""#!/bin/sh
[ "$2" = protect ] && [ "$PROTECTED" = yes ]
""")
        hostpair.chmod(0o700)
        for paired in (True, False):
            with self.subTest(paired=paired):
                self.env.pop("PROTECTED", None)
                if paired:
                    (self.computer / "orch-url").write_text("https://fixture.invalid")
                for name in ("host-id", "identity.json", "vault.key", "machine/machine-key.json"):
                    (self.computer / name).write_text("fixture-host")
                result = self.run_command("reset", "--yes")
                self.assertNotEqual(result.returncode, 0)
                self.assertTrue((self.computer / "vault.key").exists())
                self.assertTrue((self.computer / "machine/machine-key.json").exists())
                self.env["PROTECTED"] = "yes"
                result = self.run_command("reset", "--yes")
                self.assertEqual(result.returncode, 0, result.stderr)
                for name in ("host-id", "identity.json", "vault.key", "machine/machine-key.json", "orch-url"):
                    self.assertFalse((self.computer / name).exists())

    def test_browser_pairing_blocks_reset_and_uninstall_until_it_finishes(self):
        (self.computer / "host-id").write_text("fixture-host")
        (self.computer / "identity.json").write_text("{}")
        waiting, approved = self.base / "waiting", self.base / "approved"
        hostpair = self.version / "hostpair"
        hostpair.write_text("""#!/bin/sh
[ "$1" = -action ] || exit 2
case "$2" in
  install-start) cat >/dev/null; echo '{"id":"fixture-pair","userCode":"ABCD-EFGH"}' ;;
  install-wait) : > "$WAITING"; while [ ! -f "$APPROVED" ]; do sleep 0.1; done ;;
  *) exit 2 ;;
esac
""")
        hostpair.chmod(0o700)
        env = dict(self.env, BREANS_CONNECT="ci1.fixture", BREANS_ORCH="https://fixture.invalid",
                   WAITING=str(waiting), APPROVED=str(approved))
        with subprocess.Popen([self.launcher, "connect"], env=env, stdout=subprocess.DEVNULL,
                              stderr=subprocess.DEVNULL, start_new_session=True) as pairing:
            try:
                deadline = time.monotonic() + 5
                while not waiting.exists() and pairing.poll() is None and time.monotonic() < deadline:
                    time.sleep(0.05)
                self.assertTrue(waiting.exists(), "browser-confirmation fixture did not start")
                for command in ("reset", "uninstall"):
                    blocked = self.run_command(command, "--yes")
                    self.assertNotEqual(blocked.returncode, 0)
                    self.assertIn("another local operation", blocked.stderr)
                self.assertFalse((self.computer / "orch-url").exists())
                self.assertEqual(self.calls(), "")
                approved.touch()
                self.assertEqual(pairing.wait(timeout=5), 0)
            finally:
                approved.touch()
                if pairing.poll() is None:
                    pairing.wait(timeout=5)
        self.assertTrue((self.computer / "orch-url").is_file())
        self.assertTrue(self.unit.is_file())
        reset = self.run_command("reset", "--yes")
        self.assertEqual(reset.returncode, 0, reset.stderr)
        self.assertFalse((self.computer / "orch-url").exists())
        self.assertFalse(self.unit.exists())

    def test_uninstall_resumes_after_partial_removal_and_with_supported_staging_files(self):
        state = self.app / "state"
        partial = self.app / "versions/fedcba987654-43.partial"
        partial.mkdir()
        (partial / (".hostworker.part-" + "0" * 24)).write_text("interrupted payload")
        (partial / (".breans-speech.part-" + "0" * 24)).write_text("unfinished")
        (self.version / "breans-speech").write_text("speech")
        incomplete = self.app / "versions/fedcba987654-44"
        incomplete.mkdir()
        (incomplete / "release.json").write_text("{}")
        (incomplete / "release.json.sig").write_text("fixture")
        quarantine = state / "uninstall-files"
        self.assertEqual(self.run_command("uninstall").returncode, 0)
        (self.app / "versions").rename(quarantine)
        (quarantine / RELEASE / "release.json").unlink()
        (quarantine / RELEASE / "complete").unlink()
        result = self.run_command("uninstall", "--yes")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse(self.launcher.exists())
        self.assertEqual(os.readlink(self.app / "current"), f"versions/{RELEASE}")

    def test_uninstall_finishes_after_the_active_script_was_removed(self):
        state = self.app / "state"
        (self.app / "versions").rename(state / "uninstall-files")
        active = state / "uninstall-files" / RELEASE
        for path in active.iterdir():
            path.unlink()
        (state / "uninstall-finish").mkdir()
        result = self.run_command("uninstall", "--yes")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse(self.launcher.exists())
        self.assertFalse((state / "uninstall-files").exists())
        self.assertEqual(os.readlink(self.app / "current"), f"versions/{RELEASE}")


if __name__ == "__main__":
    unittest.main()
