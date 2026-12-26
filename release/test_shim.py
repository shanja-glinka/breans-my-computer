"""Shell tests of bin/breans (shim.sh) with a fake worker (IMPL-059 B15b).

Run from release: python3 -m unittest test_shim -v

Each test builds a home directory with bin/breans (the real shim.sh) and versions whose breans.sh is a
fake: it records each start, pops its exit code from a file named codes, and traps TERM and INT when hang exists.
"""

import base64
import hashlib
import json
import os
import platform
import plistlib
import pty
import select
import shutil
import signal
import subprocess
import tempfile
import termios
import threading
import time
import unittest
from pathlib import Path

import isolation_guard  # noqa: F401  (points HOME and the program at a temporary directory before any test)

HERE = os.path.dirname(os.path.abspath(__file__))
SHIM = os.path.join(HERE, "shim.sh")

FAKE = r"""#!/bin/sh
d=$(dirname "$0")
case "${1:-}" in
  start) ;;
  update)
    echo update >> "$d/commands"
    # A newer release that the program stages and switches to, as personalupdate.Activate does (the fake names it in forward).
    if [ -f "$d/forward" ]; then
      read -r target label serial < "$d/forward"
      python3 -I -c 'import os, sys; t = sys.argv[1] + "/.fake-current"; os.symlink("versions/" + sys.argv[2], t); os.replace(t, sys.argv[1] + "/current")' "$BREANS_HOME" "$target"
      printf '%s %s 0\n' "$label" "$serial" > "$BREANS_HOME/state/pending"
    fi
    echo "command ${*}"; exit 0 ;;
  *) echo "command ${*}"; exit 0 ;;
esac
# A real worker makes itself the leader of its process group when the shim started it (cmd/hostworker leadShimGroup).
# The fake does the same through python, which keeps the process id, and then runs this script again.
if [ "${BREANS_SHIM:-}" = 1 ] && [ -z "${FAKE_LEAD_DONE:-}" ]; then
  echo "$BREANS_SHIM" >> "$d/shim-env"
  export FAKE_LEAD_DONE=1
  exec python3 -I -c 'import os, sys; os.setpgid(0, 0); os.execv("/bin/sh", ["sh"] + sys.argv[1:])' "$0" start
fi
echo "$$ $(ps -o pgid= -p $$ | tr -d ' ')" >> "$d/leader"
echo start >> "$d/starts"
if [ -f "$d/leave" ]; then sleep 300 >/dev/null 2>&1 & echo $! >> "$d/children"; fi
if [ -f "$d/stubborn" ]; then sh -c 'trap "" TERM; exec sleep 300' >/dev/null 2>&1 & echo $! >> "$d/children"; fi
if [ -s "$d/codes" ]; then
  code=$(head -n 1 "$d/codes")
  tail -n +2 "$d/codes" > "$d/codes.new" && mv "$d/codes.new" "$d/codes"
else
  code=0
fi
if [ -f "$d/hang" ]; then
  trap 'echo term >> "$d/signals"; kill $! 2>/dev/null; exit 143' TERM
  trap 'echo int >> "$d/signals"; kill $! 2>/dev/null; exit 130' INT
  sleep 60 &
  wait $!
  exit 0
fi
exit "$code"
"""

LABEL = "0123456789ab"
OTHER = "ba9876543210"


def origin_id(text):
    """The directory id of a feed address, as personalupdate and shim.sh compute it (D-175)."""
    return hashlib.sha256(text.strip().rstrip("/").lower().encode()).hexdigest()[:16]


def alive(pid):
    """Reports whether a process runs; a zombie has finished."""
    out = subprocess.run(["ps", "-o", "stat=", "-p", str(pid)], capture_output=True, text=True).stdout.strip()
    return bool(out) and not out.startswith("Z")


class Home:
    """A temporary home directory of the program with the real shim installed."""

    def __init__(self, test):
        self.test = test
        self.root = tempfile.mkdtemp(prefix="shim-test-")
        test.addCleanup(shutil.rmtree, self.root, True)
        self.home = os.path.join(self.root, "home")
        os.makedirs(os.path.join(self.home, "bin"))
        os.makedirs(os.path.join(self.home, "state"))
        os.makedirs(os.path.join(self.home, "versions"))
        self.shim = os.path.join(self.home, "bin", "breans")
        shutil.copy(SHIM, self.shim)
        os.chmod(self.shim, 0o755)

    def version(self, name, codes=(), complete=True, hang=False, leave=False, stubborn=False):
        d = os.path.join(self.home, "versions", name)
        os.makedirs(d)
        with open(os.path.join(d, "breans.sh"), "w") as f:
            f.write(FAKE)
        # The work core of the release (IMPL-067 B5c) lives in the same version directory as the worker.
        with open(os.path.join(d, "workcore"), "w") as f:
            f.write(f"workcore of {name}\n")
        with open(os.path.join(d, "codes"), "w") as f:
            f.write("".join(f"{c}\n" for c in codes))
        if hang:
            open(os.path.join(d, "hang"), "w").close()
        if leave:
            open(os.path.join(d, "leave"), "w").close()
        if stubborn:
            open(os.path.join(d, "stubborn"), "w").close()
        if complete:
            open(os.path.join(d, "complete"), "w").close()
        return d

    def link(self, name, target):
        os.symlink(os.path.join("versions", target), os.path.join(self.home, name))

    def make_read_only(self, name):
        """Makes a directory of the home read-only, so that every write into it fails (root is not stopped by modes)."""
        if os.geteuid() == 0:
            self.test.skipTest("root writes into read-only directories")
        path = os.path.join(self.home, name)
        os.chmod(path, 0o555)
        self.test.addCleanup(os.chmod, path, 0o755)

    def write_state(self, name, text):
        with open(os.path.join(self.home, "state", name), "w") as f:
            f.write(text)

    def read_state(self, name):
        path = os.path.join(self.home, "state", name)
        if not os.path.exists(path):
            return None
        with open(path) as f:
            return f.read()

    def origin_dir(self, origin):
        return os.path.join("origins", origin_id(origin))

    def starts(self, name):
        path = os.path.join(self.home, "versions", name, "starts")
        if not os.path.exists(path):
            return 0
        with open(path) as f:
            return len(f.read().split())

    def current(self):
        return os.path.basename(os.readlink(os.path.join(self.home, "current")))

    def commands(self, name):
        """The commands (besides start) that the shim ran through the fake program of a version."""
        path = os.path.join(self.home, "versions", name, "commands")
        if not os.path.exists(path):
            return []
        with open(path) as f:
            return f.read().split()

    def forward(self, name, target, label, serial):
        """Makes the fake update of a version switch current to the version directory target with that pending record."""
        with open(os.path.join(self.home, "versions", name, "forward"), "w") as f:
            f.write(f"{target} {label} {serial}\n")

    def children(self, name):
        """The pids of the background processes that the fake worker of a version left behind."""
        path = os.path.join(self.home, "versions", name, "children")
        if not os.path.exists(path):
            return []
        with open(path) as f:
            return [int(x) for x in f.read().split()]

    def leader(self, name):
        """The process id and the process group id that the fake worker of a version recorded for its last start."""
        path = os.path.join(self.home, "versions", name, "leader")
        with open(path) as f:
            pid, pgid = f.read().split()[-2:]
        return int(pid), int(pgid)

    def shim_env(self, name):
        """The BREANS_SHIM values that the shim gave the fake worker of a version, one per start."""
        path = os.path.join(self.home, "versions", name, "shim-env")
        if not os.path.exists(path):
            return []
        with open(path) as f:
            return f.read().split()

    def env(self, stop_wait=0):
        env = dict(os.environ)
        env["BREANS_SHIM_PAUSE"] = "0"
        env["BREANS_SHIM_STOP_WAIT"] = str(stop_wait)
        return env

    def run(self, *args, timeout=60, shell="sh", stop_wait=0):
        return subprocess.run([shell, self.shim, *args], capture_output=True, text=True, timeout=timeout, env=self.env(stop_wait))


class ShimTest(unittest.TestCase):
    def setUp(self):
        self.h = Home(self)

    def test_three_failed_starts_never_move_current_back_and_ask_for_a_newer_release(self):
        # IMPL-084 A14: the program has no downgrade and the server admits only the release of its feed, so a release that does not
        # start stays current (last-good is older than the serial floor); the shim logs it, asks for a newer release and tries again.
        bad = f"{LABEL}-2"
        good = f"{OTHER}-1"
        self.h.version(bad, codes=[1, 1, 1, 1])
        self.h.version(good, codes=[])
        self.h.link("current", bad)
        self.h.link("last-good", good)
        self.h.write_state("pending", f"{LABEL} 2 0\n")
        self.h.write_state("max-serial", "2\n")

        result = self.h.run("start")

        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.h.starts(bad), 5, "three failed starts, then it is tried again where it is")
        self.assertEqual(self.h.starts(good), 0, "last-good is never started")
        self.assertEqual(self.h.current(), bad)
        self.assertIsNone(self.h.read_state("rejected"), "nothing is rejected: the release is not left")
        self.assertEqual(self.h.read_state("max-serial"), "2\n")
        self.assertEqual(self.h.read_state("pending"), f"{LABEL} 2 5\n")
        self.assertIn("no downgrade", result.stderr)
        self.assertEqual(self.h.commands(bad), ["update"], "a newer release is asked for once, at the first failure after the third")
        with open(os.path.join(self.h.home, "current", "workcore")) as f:
            self.assertEqual(f.read(), f"workcore of {bad}\n")

    def test_a_newer_release_that_the_program_installs_replaces_the_failing_one(self):
        bad = f"{LABEL}-2"
        newer = f"{OTHER}-3"
        self.h.version(bad, codes=[1, 1, 1, 1])
        self.h.version(newer, codes=[])
        self.h.link("current", bad)
        self.h.write_state("pending", f"{LABEL} 2 0\n")
        self.h.write_state("max-serial", "2\n")
        self.h.forward(bad, newer, OTHER, 3)

        result = self.h.run("start")

        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.h.starts(bad), 3, "the third failure is the last start of the failing release")
        self.assertEqual(self.h.starts(newer), 1)
        self.assertEqual(self.h.current(), newer)
        self.assertEqual(self.h.read_state("pending"), f"{OTHER} 3 0\n", "the newer release is pending until it confirms")

    def test_pending_release_that_started_and_confirmed_stays(self):
        new = f"{LABEL}-2"
        self.h.version(f"{OTHER}-1")
        self.h.version(new, codes=[])
        self.h.link("current", f"{OTHER}-1")
        self.h.write_state("pending", f"{LABEL} 2 0\n")

        result = self.h.run("start")

        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.h.current(), new)
        self.assertEqual(self.h.starts(new), 1)
        self.assertEqual(self.h.read_state("pending"), f"{LABEL} 2 1\n")

    def test_interrupted_switch_is_rolled_forward_before_anything_runs(self):
        old = f"{OTHER}-1"
        new = f"{LABEL}-2"
        self.h.version(old)
        self.h.version(new)
        self.h.link("current", old)
        self.h.write_state("pending", f"{LABEL} 2 0\n")
        self.h.write_state("max-serial", "1\n")

        result = self.h.run("version")

        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.h.current(), new)
        self.assertEqual(self.h.read_state("max-serial").strip(), "2")
        self.assertIn("command version", result.stdout)

    def test_a_rejected_pending_release_stays_current_and_only_its_record_goes(self):
        last = f"{OTHER}-1"
        bad = f"{LABEL}-2"
        self.h.version(last)
        self.h.version(bad)
        self.h.link("current", bad)
        self.h.link("last-good", last)
        self.h.write_state("rejected", "2\n")
        self.h.write_state("pending", f"{LABEL} 2 0\n")

        result = self.h.run("version")

        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.h.current(), bad, "the program has no downgrade")
        self.assertIsNone(self.h.read_state("pending"))
        self.assertIn("no downgrade", result.stderr)

    def test_roll_forward_does_not_switch_when_max_serial_cannot_be_written(self):
        old = f"{OTHER}-1"
        new = f"{LABEL}-2"
        self.h.version(old)
        self.h.version(new)
        self.h.link("current", old)
        self.h.write_state("pending", f"{LABEL} 2 0\n")
        self.h.write_state("max-serial", "1\n")
        self.h.make_read_only("state")

        result = self.h.run("version")

        self.assertNotEqual(result.returncode, 0, "a failed max-serial write stops the start")
        self.assertEqual(self.h.current(), old, "current must not switch before max-serial is recorded")
        self.assertEqual(self.h.starts(new), 0)
        self.assertEqual(self.h.read_state("pending"), f"{LABEL} 2 0\n")
        self.assertEqual(self.h.read_state("max-serial"), "1\n")

    def test_roll_forward_records_the_serial_under_the_origin_of_state_origin(self):
        old = f"{OTHER}-1"
        new = f"{LABEL}-2"
        self.h.version(old)
        self.h.version(new)
        self.h.link("current", old)
        # The address is written the way a program may leave it: upper case and a trailing slash change nothing.
        self.h.write_state("origin", "HTTPS://Threads.Staging.Example/\n")
        self.h.write_state("pending", f"{LABEL} 2 0\n")
        scope = self.h.origin_dir("https://threads.staging.example")
        os.makedirs(os.path.join(self.h.home, "state", scope))
        self.h.write_state(os.path.join(scope, "max-serial"), "1\n")

        result = self.h.run("version")

        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.h.current(), new)
        self.assertEqual(self.h.read_state(os.path.join(scope, "max-serial")).strip(), "2")
        self.assertIsNone(self.h.read_state("max-serial"), "with an origin the serial is not kept in state/ itself")

    def test_a_serial_of_another_origin_does_not_count_when_the_shim_recovers(self):
        # State of a computer that moved from staging (18001) to the local stand (serial 2 in flight): the staging
        # record must neither block the roll-forward nor be raised by it.
        old = f"{OTHER}-1"
        new = f"{LABEL}-2"
        self.h.version(old)
        self.h.version(new)
        self.h.link("current", old)
        self.h.write_state("origin", "http://localhost:18610\n")
        self.h.write_state("pending", f"{LABEL} 2 0\n")
        staging = self.h.origin_dir("https://threads.staging.example")
        os.makedirs(os.path.join(self.h.home, "state", staging))
        self.h.write_state(os.path.join(staging, "max-serial"), "18001\n")

        result = self.h.run("version")

        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.h.current(), new)
        self.assertEqual(self.h.read_state(os.path.join(staging, "max-serial")).strip(), "18001")
        local = self.h.origin_dir("http://localhost:18610")
        self.assertEqual(self.h.read_state(os.path.join(local, "max-serial")).strip(), "2", "the directory of the origin is created")

    def test_a_rejection_of_another_origin_does_not_roll_back_this_release(self):
        last = f"{OTHER}-1"
        cand = f"{LABEL}-2"
        self.h.version(last)
        self.h.version(cand)
        self.h.link("current", cand)
        self.h.link("last-good", last)
        self.h.write_state("origin", "http://localhost:18610\n")
        self.h.write_state("pending", f"{LABEL} 2 0\n")
        staging = self.h.origin_dir("https://threads.staging.example")
        os.makedirs(os.path.join(self.h.home, "state", staging))
        self.h.write_state(os.path.join(staging, "rejected"), "2\n")

        result = self.h.run("version")

        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.h.current(), cand, "serial 2 of staging was rejected, not serial 2 of the local stand")
        self.assertEqual(self.h.read_state("pending"), f"{LABEL} 2 0\n")

    def test_a_roll_forward_records_the_serial_under_the_origin_of_the_pending_release(self):
        old = f"{OTHER}-1"
        new = f"{LABEL}-2"
        self.h.version(old)
        self.h.version(new)
        self.h.link("current", old)
        self.h.write_state("origin", "http://localhost:18610\n")
        self.h.write_state("pending", f"{LABEL} 2 0\n")
        self.h.write_state("pending-origin", f"{LABEL} 2 https://threads.staging.example\n")

        result = self.h.run("version")

        self.assertEqual(result.returncode, 0, result.stderr)
        staging = self.h.origin_dir("https://threads.staging.example")
        local = self.h.origin_dir("http://localhost:18610")
        self.assertEqual(self.h.read_state(os.path.join(staging, "max-serial")).strip(), "2")
        self.assertIsNone(self.h.read_state(os.path.join(local, "max-serial")))

    def test_an_uncountable_start_keeps_pending_and_starts_nothing(self):
        bad = f"{LABEL}-2"
        good = f"{OTHER}-1"
        self.h.version(bad, codes=[1, 1, 1, 1])
        self.h.version(good)
        self.h.link("current", bad)
        self.h.link("last-good", good)
        self.h.write_state("pending", f"{LABEL} 2 3\n")
        self.h.write_state("max-serial", "2\n")
        self.h.make_read_only("state")

        result = self.h.run("start")

        self.assertNotEqual(result.returncode, 0, "the service manager retries a start that could not be counted")
        self.assertEqual(self.h.starts(bad), 0, "the failing candidate is not started")
        self.assertEqual(self.h.starts(good), 0)
        self.assertEqual(self.h.current(), bad)
        self.assertEqual(self.h.read_state("pending"), f"{LABEL} 2 3\n")

    def test_linked_complete_marker_is_not_a_complete_release(self):
        old = f"{OTHER}-1"
        new = f"{LABEL}-2"
        self.h.version(old)
        partial = self.h.version(new, complete=False)
        # The marker is a link to a marker of another release: it must not count as complete.
        os.symlink(os.path.join(self.h.home, "versions", old, "complete"), os.path.join(partial, "complete"))
        self.h.link("current", old)
        self.h.write_state("pending", f"{LABEL} 2 0\n")

        result = self.h.run("version")

        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.h.current(), old)
        self.assertIsNone(self.h.read_state("pending"))
        self.assertFalse(os.path.exists(partial))

    def test_incomplete_pending_candidate_is_dropped(self):
        old = f"{OTHER}-1"
        partial = f"{LABEL}-2"
        self.h.version(old)
        self.h.version(partial, complete=False)
        self.h.link("current", old)
        self.h.write_state("pending", f"{LABEL} 2 0\n")

        result = self.h.run("version")

        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.h.current(), old)
        self.assertIsNone(self.h.read_state("pending"))
        self.assertFalse(os.path.exists(os.path.join(self.h.home, "versions", partial)))

    def test_exit_75_restarts_without_pending(self):
        d = f"{LABEL}-1"
        self.h.version(d, codes=[75, 0])
        self.h.link("current", d)

        result = self.h.run("start")

        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.h.starts(d), 2)

    def test_other_exit_codes_without_pending_are_returned(self):
        d = f"{LABEL}-1"
        self.h.version(d, codes=[3])
        self.h.link("current", d)

        result = self.h.run("start")

        self.assertEqual(result.returncode, 3)
        self.assertEqual(self.h.starts(d), 1)

    def test_any_exit_with_pending_is_retried_and_counted(self):
        d = f"{LABEL}-1"
        self.h.version(d, codes=[2, 0])
        self.h.link("current", d)
        self.h.write_state("pending", f"{LABEL} 1 0\n")

        result = self.h.run("start")

        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.h.starts(d), 2)
        self.assertEqual(self.h.read_state("pending"), f"{LABEL} 1 2\n")

    def test_a_failed_start_leaves_no_process_behind_before_the_retry(self):
        d = f"{LABEL}-1"
        self.h.version(d, codes=[1, 0], leave=True)
        self.h.link("current", d)
        self.h.write_state("pending", f"{LABEL} 1 0\n")

        result = self.h.run("start")

        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.h.starts(d), 2)
        pids = self.h.children(d)
        self.assertEqual(len(pids), 2, "each start left one background process")
        for pid in pids:
            self.assertFalse(alive(pid), f"process {pid} of a finished start is still running")

    def test_term_and_int_are_forwarded_to_the_worker(self):
        # INT reaches the worker as TERM (see shim.sh), so both signals end in the worker's TERM trap.
        for sig in (signal.SIGTERM, signal.SIGINT):
            with self.subTest(signal=sig.name):
                h = Home(self)
                d = h.version(f"{LABEL}-1", hang=True)
                h.link("current", f"{LABEL}-1")
                proc = subprocess.Popen(["sh", h.shim, "start"], env=h.env(), stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
                deadline = time.time() + 20
                while h.starts(f"{LABEL}-1") == 0 and time.time() < deadline:
                    time.sleep(0.05)
                time.sleep(0.2)
                proc.send_signal(sig)
                try:
                    proc.wait(timeout=20)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    self.fail("the shim did not stop after the signal")
                with open(os.path.join(d, "signals")) as f:
                    self.assertIn("term", f.read().split())
                self.assertEqual(proc.returncode, 143)

    def test_missing_program_is_reported(self):
        result = self.h.run("version")
        self.assertEqual(result.returncode, 1)
        self.assertIn("not installed", result.stderr)


def have_shell(name):
    """Reports whether the shell runs here; sh is always taken as installed."""
    return name == "sh" or shutil.which(name) is not None


class GroupEndTest(unittest.TestCase):
    """The shim ends the worker's process group with what the worker started in it, under sh and under dash (Debian's
    /bin/sh, where a shell without a terminal turns job control off). The worker leads its group itself, because the
    shim cannot rely on job control (cmd/hostworker leadShimGroup)."""

    SHELLS = ("sh", "dash")

    def test_worker_leads_a_group_of_its_own_and_is_told_so(self):
        for shell in self.SHELLS:
            with self.subTest(shell=shell):
                if not have_shell(shell):
                    self.skipTest(f"{shell} is not installed")
                h = Home(self)
                name = f"{LABEL}-1"
                h.version(name, codes=[0])
                h.link("current", name)
                result = h.run("start", shell=shell)
                self.assertEqual(result.returncode, 0, result.stderr)
                pid, pgid = h.leader(name)
                self.assertEqual(pid, pgid, "the worker is not the leader of its process group")
                self.assertEqual(h.shim_env(name), ["1"])

    def test_group_is_ended_when_the_worker_exits(self):
        for shell in self.SHELLS:
            with self.subTest(shell=shell):
                if not have_shell(shell):
                    self.skipTest(f"{shell} is not installed")
                h = Home(self)
                name = f"{LABEL}-1"
                h.version(name, codes=[3], leave=True)
                h.link("current", name)
                result = h.run("start", shell=shell)
                self.assertEqual(result.returncode, 3, result.stderr)
                pids = h.children(name)
                self.assertEqual(len(pids), 1)
                self.assertFalse(alive(pids[0]), "a process that the worker started survived the shim's stop")

    def test_a_retry_leaves_no_process_behind(self):
        for shell in self.SHELLS:
            with self.subTest(shell=shell):
                if not have_shell(shell):
                    self.skipTest(f"{shell} is not installed")
                h = Home(self)
                name = f"{LABEL}-1"
                h.version(name, codes=[1, 0], leave=True)
                h.link("current", name)
                h.write_state("pending", f"{LABEL} 1 0\n")
                result = h.run("start", shell=shell)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(h.starts(name), 2)
                pids = h.children(name)
                self.assertEqual(len(pids), 2)
                for pid in pids:
                    self.assertFalse(alive(pid), f"process {pid} of a finished start is still running")

    def test_a_group_that_ignores_term_is_killed_after_the_wait(self):
        h = Home(self)
        name = f"{LABEL}-1"
        h.version(name, codes=[3], stubborn=True)
        h.link("current", name)
        started = time.monotonic()
        result = h.run("start", stop_wait=1)
        elapsed = time.monotonic() - started
        self.assertEqual(result.returncode, 3, result.stderr)
        pids = h.children(name)
        self.assertEqual(len(pids), 1)
        self.assertFalse(alive(pids[0]), "a process that ignores TERM survived the shim's stop")
        self.assertGreaterEqual(elapsed, 0.9, "the group was KILLed before the wait for TERM")


INSTALL = os.path.join(HERE, "install.sh")


def origin_accepted(text):
    """Runs valid_origin of install.sh on text (no network) and reports whether it accepts the address."""
    with open(INSTALL) as f:
        src = f.read()
    start = src.index("valid_origin() {")
    end = src.index("\n}\n", start) + len("\n}\n")
    result = subprocess.run(["sh", "-c", src[start:end] + '\nvalid_origin "$1"\n', "sh", text], capture_output=True, text=True)
    return result.returncode == 0


class InstallOriginTest(unittest.TestCase):
    """install.sh checks the feed address by the rules of personalupdate.ParseOrigin before any request or change."""

    def test_accepted_addresses(self):
        for text in [
            "https://threads.example",
            "https://threads.example:8443",
            "https://[2001:db8::1]:443",
            "http://127.0.0.1:18080",
            "http://127.255.0.9",
            "http://localhost:3000",
            "http://[::1]:8080",
        ]:
            with self.subTest(text=text):
                self.assertTrue(origin_accepted(text))

    def test_refused_addresses(self):
        for text in [
            "http://threads.example",
            "ftp://threads.example",
            "https://u:p@threads.example",
            "https://u@threads.example",
            "https://threads.example/path",
            "https://threads.example//",
            "https://threads.example?x=1",
            "https://threads.example#frag",
            "https://",
            "https://:443",
            "https://threads.example:",
            "threads.example",
            "https://threads example",
            "http://127.evil.com",
            "http://127.0.0.256",
            "http://127.0.0.1.nip.io",
            "http://10.0.0.5",
        ]:
            with self.subTest(text=text):
                self.assertFalse(origin_accepted(text))

    def test_refusal_happens_before_any_change(self):
        root = tempfile.mkdtemp(prefix="install-origin-")
        self.addCleanup(shutil.rmtree, root, True)
        home = os.path.join(root, "home")
        env = dict(os.environ, BREANS_HOME=home)
        result = subprocess.run(["sh", INSTALL, "http://threads.example/path"], capture_output=True, text=True, env=env, timeout=60)
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertFalse(os.path.exists(home), "a refused address must leave nothing behind")


BREANS_SH = os.path.join(HERE, "breans.sh")

# A stand-in for the signed program that install.sh runs first: verify-install installs the feed as version fake-1 (the
# real program checks the signature; these tests check the shell steps around it), and origin records the address.
FAKE_HOSTWORKER = r"""#!/bin/sh
action= home= feed= value= origin=
while [ $# -gt 0 ]; do
  case $1 in
    -action) action=$2; shift ;;
    -origin) origin=$2; shift ;;
    -home) home=$2; shift ;;
    -feed) feed=$2; shift ;;
    -value) value=$2; shift ;;
  esac
  shift
done
case $action in
  verify-install)
    # FAKE_REFUSE: the signed program refuses the feed in the scratch home (the check before anything changes); FAKE_REFUSE_REAL: it
    # refuses only the real home, as a release the updater finds stale would.
    case $home in
      */scratch-home) [ -z "${FAKE_REFUSE:-}" ] || { echo "the signature does not match" >&2; exit 1; } ;;
      *) [ -z "${FAKE_REFUSE_REAL:-}" ] || { echo "the release is stale" >&2; exit 1; } ;;
    esac
    v=$home/versions/fake-1
    mkdir -p "$v"
    cp "$feed/breans.sh" "$feed/shim.sh" "$v/"
    cp "$0" "$v/hostworker"
    for f in "$feed"/hostpair-*; do cp "$f" "$v/hostpair"; done
    for f in "$feed"/workcore-*; do
      [ -f "$f" ] || continue
      case ${f##*/} in
        workcore-guide-*) cp "$f" "$v/WORKCORE.md" ;;
        workcore-*) cp "$f" "$v/workcore" ;;
      esac
    done
    : > "$v/complete"
    ln -sfn versions/fake-1 "$home/current"
    ln -sfn versions/fake-1 "$home/last-good"
    # The real program records the address itself, under its lock (D-175); install.sh makes no separate write.
    mkdir -p "$home/state"
    printf '%s\n' "$origin" > "$home/state/origin"
    echo "installed fake-1"
    ;;
  origin)
    mkdir -p "$home/state"
    printf '%s\n' "$value" > "$home/state/origin"
    ;;
  *) echo "unknown action $action" >&2; exit 2 ;;
esac
"""

FAKE_HOSTPAIR = "#!/bin/sh\nif [ -f \"$4/device-key.json\" ]; then [ \"$2\" = public ] || exit 1; fi\necho '{\"identity\":\"fake\"}'\n"

# A stand-in for curl: it serves the names of the feed directory and logs each request.
FAKE_CURL = r"""#!/bin/sh
out= url=
while [ $# -gt 0 ]; do
  case $1 in
    -o) out=$2; shift ;;
    -w) shift ;;
    -*) ;;
    *) url=$1 ;;
  esac
  shift
done
name=${url#*/personal/}
echo "$name" >> "$FAKE_FEED_LOG"
if [ -f "$FAKE_FEED/$name" ]; then cp "$FAKE_FEED/$name" "$out"; printf 200; else printf 404; fi
"""


# A stand-in for uname: the system name is the one given; the machine is the real one (install.sh reads both).
UNAME_STUB = """#!/bin/sh
if [ "$1" = -m ]; then exec "{real}" -m; fi
echo {name}
"""


class InstallFixture:
    """A feed directory with the files of this platform, a fake curl that serves it, and an empty home directory."""

    def __init__(self, test, keys=0, workcore=False, os_name=None):
        self.root = tempfile.mkdtemp(prefix="install-test-")
        test.addCleanup(shutil.rmtree, self.root, True)
        self.feed = os.path.join(self.root, "feed")
        self.bin = os.path.join(self.root, "fakebin")
        self.home = os.path.join(self.root, "home")
        self.log = os.path.join(self.root, "requests.log")
        self.default_home = os.path.join(self.root, "data", "breans-my-computer")
        os.makedirs(self.feed)
        os.makedirs(self.bin)
        osname = os_name or platform.system().lower()
        machine = platform.machine().lower()
        arch = {"x86_64": "amd64", "amd64": "amd64", "arm64": "arm64", "aarch64": "arm64"}[machine]
        self._write_fake(os.path.join(self.bin, "curl"), FAKE_CURL)
        if os_name:
            self._write_fake(os.path.join(self.bin, "uname"), UNAME_STUB.format(name=os_name.capitalize(), real=shutil.which("uname")))
        files = {
            f"hostworker-{osname}-{arch}-0123456789abcdef": FAKE_HOSTWORKER,
            f"hostpair-{osname}-{arch}-fedcba9876543210": FAKE_HOSTPAIR,
            "breans.sh": Path(BREANS_SH).read_text(encoding="utf-8"),
            "shim.sh": Path(SHIM).read_text(encoding="utf-8"),
        }
        other = "linux" if osname == "darwin" else "darwin"
        if workcore:
            # The work core of this platform, its shared guide, and one other platform's binary.
            files[f"workcore-{osname}-{arch}-00112233aabbccdd"] = "#!/bin/sh\necho workcore\n"
            files[f"workcore-{other}-{arch}-ddccbbaa33221100"] = "#!/bin/sh\necho other\n"
            files["workcore-guide-0123456789abcdef"] = "# WorkCore guide\n"
        self.platform = (osname, arch, other)
        entries = []
        for name, content in files.items():
            self._write_fake(os.path.join(self.feed, name), content)
            digest = hashlib.sha256(content.encode()).hexdigest()
            entries.append({"name": name, "sha256": digest, "size": len(content.encode())})
        os.makedirs(os.path.join(self.feed, "keys"), exist_ok=True)
        for n in range(2, keys + 2):
            with open(os.path.join(self.feed, "keys", f"{n}.json"), "w") as f:
                f.write("{}\n")
            with open(os.path.join(self.feed, "keys", f"{n}.json.sig"), "w") as f:
                f.write("unsigned fake\n")
        with open(os.path.join(self.feed, "release.json"), "w") as f:
            json.dump({"release": "fake", "serial": 1, "files": entries}, f)
        with open(os.path.join(self.feed, "release.json.sig"), "w") as f:
            f.write("unsigned fake\n")

    @staticmethod
    def _write_fake(path, content):
        with open(path, "w") as f:
            f.write(content)
        os.chmod(path, 0o755)

    def install(self, origin="http://127.0.0.1:18080"):
        env = dict(os.environ)
        env.update(
            PATH=self.bin + os.pathsep + os.environ.get("PATH", ""),
            BREANS_HOME=self.home,
            FAKE_FEED=self.feed,
            FAKE_FEED_LOG=self.log,
            TMPDIR=self.root,
            HOME=self.root,
            LANG="C",
        )
        return subprocess.run(["sh", INSTALL, origin], capture_output=True, text=True, env=env, timeout=120)

    def install_at(self, home=None, origin="http://127.0.0.1:18080", extra_env=None):
        """Runs install.sh with BREANS_HOME set to home, or with no BREANS_HOME when home is None: the home is then the one under
        XDG_DATA_HOME of the temporary HOME, as the owner's install runs it."""
        env = dict(os.environ)
        env.pop("BREANS_HOME", None)
        env.update(
            PATH=self.bin + os.pathsep + os.environ.get("PATH", ""),
            FAKE_FEED=self.feed,
            FAKE_FEED_LOG=self.log,
            TMPDIR=self.root,
            HOME=self.root,
            LANG="C",
            XDG_DATA_HOME=os.path.join(self.root, "data"),
            XDG_CONFIG_HOME=os.path.join(self.root, "config"),
        )
        if home is not None:
            env["BREANS_HOME"] = home
        if extra_env:
            env.update(extra_env)
        return subprocess.run(["sh", INSTALL, origin], capture_output=True, text=True, env=env, timeout=120)

    def requests(self):
        if not os.path.exists(self.log):
            return []
        with open(self.log) as f:
            return f.read().split()


class InstallTest(unittest.TestCase):
    """install.sh with a fake feed: the shell steps around the signed program (shim, links, legacy files, key chain)."""

    def test_install_checks_process_identity_support_before_writing_or_downloading(self):
        fx = InstallFixture(self)
        fx._write_fake(os.path.join(fx.bin, "ps"), "#!/bin/sh\nexit 1\n")
        result = fx.install()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("procps", result.stderr)
        self.assertEqual(fx.requests(), [])
        self.assertFalse(os.path.exists(os.path.join(fx.home, "computer")))
        self.assertFalse(os.path.lexists(os.path.join(fx.home, "current")))

    def test_fresh_install_writes_the_shim_and_the_identity(self):
        fx = InstallFixture(self)
        result = fx.install()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(os.path.isfile(os.path.join(fx.home, "computer", "identity.json")))
        with open(os.path.join(fx.home, "bin", "breans"), "rb") as shim, open(SHIM, "rb") as src:
            self.assertEqual(shim.read(), src.read())

    def test_install_recovers_the_public_identity_after_interrupted_generation(self):
        fx = InstallFixture(self)
        computer = Path(fx.home, "computer")
        (computer / "machine").mkdir(parents=True)
        (computer / "host-id").write_text("fixture-host\n")
        key = computer / "machine/device-key.json"
        key.write_text("sealed")
        result = fx.install()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((computer / "host-id").read_text().strip(), "fixture-host")
        self.assertEqual(key.read_text(), "sealed")
        self.assertTrue((computer / "identity.json").exists())

    def test_the_address_is_recorded_by_the_program_that_verifies_the_feed_and_not_by_a_second_call(self):
        fx = InstallFixture(self)
        result = fx.install("http://127.0.0.1:18080")
        self.assertEqual(result.returncode, 0, result.stderr)
        with open(os.path.join(fx.home, "state", "origin")) as f:
            self.assertEqual(f.read().strip(), "http://127.0.0.1:18080")
        with open(INSTALL) as f:
            script = f.read()
        self.assertIn('-action verify-install -feed "$feed" -origin "$origin"', script)
        self.assertNotIn("-action origin", script, "a separate unlocked write of the address is a window with the old release pending")

    def test_legacy_helpers_stay_in_place_for_sessions_that_run_them(self):
        fx = InstallFixture(self)
        bin_dir = os.path.join(fx.home, "bin")
        os.makedirs(bin_dir)
        legacy = "#!/bin/sh\necho legacy-helper\n"
        for name in ("hostworker", "hostpair"):
            fx._write_fake(os.path.join(bin_dir, name), legacy)

        result = fx.install()

        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse(os.path.exists(os.path.join(fx.home, "legacy")), "the old programs were moved")
        for name in ("hostworker", "hostpair"):
            with open(os.path.join(bin_dir, name)) as f:
                self.assertEqual(f.read(), legacy, f"bin/{name} changed")
        helper = subprocess.run([os.path.join(bin_dir, "hostworker")], capture_output=True, text=True)
        self.assertEqual(helper.stdout.strip(), "legacy-helper", "the helper path no longer runs")

    def test_a_link_where_the_shim_goes_is_refused_and_the_key_is_untouched(self):
        fx = InstallFixture(self)
        computer = os.path.join(fx.home, "computer")
        os.makedirs(computer)
        key = os.path.join(computer, "vault.key")
        with open(key, "w") as f:
            f.write("SECRET\n")
        os.makedirs(os.path.join(fx.home, "bin"))
        os.symlink(key, os.path.join(fx.home, "bin", "breans"))

        result = fx.install()

        self.assertNotEqual(result.returncode, 0)
        self.assertIn("link", result.stderr)
        with open(key) as f:
            self.assertEqual(f.read(), "SECRET\n", "the key was written through a link")
        self.assertEqual(fx.requests(), [], "a refused install must not download anything")

    def test_a_reinstall_leaves_the_computer_folder_alone(self):
        fx = InstallFixture(self)
        self.assertEqual(fx.install().returncode, 0)
        computer = os.path.join(fx.home, "computer")
        self.assertFalse(Path(computer, "vault.key").exists())
        before = {name: Path(computer, name).read_bytes() for name in os.listdir(computer) if os.path.isfile(os.path.join(computer, name))}

        result = fx.install()

        self.assertEqual(result.returncode, 0, result.stderr)
        after = {name: Path(computer, name).read_bytes() for name in before}
        self.assertEqual(before, after)

    def test_the_work_core_of_this_platform_is_downloaded_and_installed(self):
        fx = InstallFixture(self, workcore=True)
        result = fx.install()
        self.assertEqual(result.returncode, 0, result.stderr)
        osname, arch, other = fx.platform
        self.assertIn(f"workcore-{osname}-{arch}-00112233aabbccdd", fx.requests())
        self.assertNotIn(f"workcore-{other}-{arch}-ddccbbaa33221100", fx.requests(), "the work core of another platform was downloaded")
        self.assertTrue(os.path.isfile(os.path.join(fx.home, "current", "workcore")))

    def test_the_signed_workcore_guide_is_downloaded_and_installed_beside_the_core(self):
        fx = InstallFixture(self, workcore=True)
        result = fx.install()
        self.assertEqual(result.returncode, 0, result.stderr)
        guide = "workcore-guide-0123456789abcdef"
        self.assertIn(guide, fx.requests())
        self.assertNotIn("workcore-guide", fx.requests())
        guide_path = os.path.join(fx.home, "current", "WORKCORE.md")
        core_path = os.path.join(fx.home, "current", "workcore")
        with open(guide_path) as f:
            self.assertEqual(f.read(), "# WorkCore guide\n")
        self.assertEqual(os.path.dirname(os.path.realpath(guide_path)), os.path.dirname(os.path.realpath(core_path)))
        self.assertEqual(os.stat(guide_path).st_mode & 0o777, 0o644)

    def test_a_tampered_workcore_guide_fails_the_manifest_checksum_before_install(self):
        fx = InstallFixture(self, workcore=True)
        with open(os.path.join(fx.feed, "workcore-guide-0123456789abcdef"), "a") as f:
            f.write("changed")
        result = fx.install()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("checksum", result.stderr)
        self.assertFalse(os.path.exists(os.path.join(fx.home, "current")))
        self.assertIn("workcore-guide-0123456789abcdef", fx.requests())

    def test_a_release_without_a_work_core_installs_as_before(self):
        fx = InstallFixture(self)
        result = fx.install()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse(any(name.startswith("workcore-") for name in fx.requests()))
        self.assertFalse(os.path.exists(os.path.join(fx.home, "current", "workcore")))

    def test_the_key_chain_is_read_past_sixteen_transitions(self):
        fx = InstallFixture(self, keys=17)
        result = fx.install()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("keys/18.json", fx.requests())
        self.assertIn("keys/19.json", fx.requests(), "the chain must end at the first missing transition")


# A stand-in for hostworker run by breans.sh: start records its arguments and WORKCORE_DATA_DIR; the action
# verify-workcore prints the path of the work core of its directory, or refuses when the file verify-refused exists (the
# real program checks the work core against the signed release of its version).
RECORDING_HOSTWORKER = r"""#!/bin/sh
d=$(dirname "$0")
if [ "${1:-}" = -action ]; then
  echo "$*" >> "$d/actions"
  if [ "$2" = scope ]; then
    # The approved providers the server would answer: the file scope, or no answer (a server that cannot be reached).
    [ -f "$d/scope" ] || exit 1
    cat "$d/scope"
    exit 0
  fi
  [ "$2" = verify-workcore ] || exit 2
  if [ -f "$d/verify-refused" ]; then echo "hostworker: workcore differs from the release" >&2; exit 1; fi
  printf '%s\n' "$d/workcore"
  exit 0
fi
printf '%s\n' "$*" > "$d/args"
printf '%s\n' "${WORKCORE_DATA_DIR:-unset}" > "$d/workdir"
printf '%s\n' "${HOST_PERSONAL_EXECUTOR:-unset}" > "$d/executors"
"""

# A stand-in for workcore run by breans.sh workcore: it records its arguments and the work data folder.
RECORDING_WORKCORE = r"""#!/bin/sh
d=$(dirname "$0")
printf '%s\n' "$*" > "$d/workcore-args"
printf '%s\n' "${WORKCORE_DATA_DIR:-unset}" > "$d/workcore-workdir"
"""


class WorkSwitchTest(unittest.TestCase):
    """breans.sh: the owner's Work switch decides whether the worker starts the work core (IMPL-067 B5c). The home
    of the program is not the standard one, so that the work data could not be denied by its place under ~/.local."""

    def setUp(self):
        self.root = tempfile.mkdtemp(prefix="work-switch-")
        self.addCleanup(shutil.rmtree, self.root, True)
        self.home = os.path.join(self.root, "BreansPersonal")
        self.version = self.make_version(f"{LABEL}-2", Path(BREANS_SH).read_text(encoding="utf-8"))
        os.symlink(os.path.join("versions", f"{LABEL}-2"), os.path.join(self.home, "current"))
        computer = os.path.join(self.home, "computer")
        os.makedirs(computer, mode=0o700)
        for name, text in (("host-id", "my-computer-ab12cd"), ("vault.key", "dGVzdA=="), ("orch-url", "https://orch.example"), ("executor", "codex")):
            with open(os.path.join(computer, name), "w") as f:
                f.write(text + "\n")

    def make_version(self, name, script):
        version = os.path.join(self.home, "versions", name)
        os.makedirs(version)
        with open(os.path.join(version, "breans.sh"), "w") as f:
            f.write(script)
        for prog, content in (("hostworker", RECORDING_HOSTWORKER), ("workcore", RECORDING_WORKCORE)):
            path = os.path.join(version, prog)
            with open(path, "w") as f:
                f.write(content)
            os.chmod(path, 0o755)
        return version

    def point_current(self, name):
        link = os.path.join(self.home, "current")
        os.remove(link)
        os.symlink(os.path.join("versions", name), link)

    def run_program(self, *args):
        env = dict(os.environ)
        env.pop("WORKCORE_DATA_DIR", None)
        env.update(BREANS_HOME=self.home, LANG="C", BREANS_WORK_SESSIONS="false")
        return subprocess.run(["sh", os.path.join(self.home, "current", "breans.sh"), *args], capture_output=True, text=True, env=env, timeout=60)

    def recorded(self, name, version=None):
        path = os.path.join(version or self.version, name)
        if not os.path.exists(path):
            return None
        with open(path) as f:
            return f.read().strip()

    def test_without_the_switch_the_worker_starts_as_before(self):
        result = self.run_program("start")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.recorded("args"), "")
        self.assertEqual(self.recorded("workdir"), "unset")

    def test_work_on_starts_the_work_core_beside_the_worker_and_off_stops_it(self):
        result = self.run_program("work", "on")
        self.assertEqual(result.returncode, 0, result.stderr)
        with open(os.path.join(self.home, "computer", "work")) as f:
            self.assertEqual(f.read(), "on\n")
        self.assertEqual(self.run_program("start").returncode, 0)
        # One switch gives both: the work core and the readiness for the cooperation (R-008); nothing else is passed.
        self.assertEqual(self.recorded("args"), "-workcore -workcoop")
        # The work data stays in the standard folder that every worker denies (Sol B5c r1 F2): the script sets no other.
        self.assertEqual(self.recorded("workdir"), "unset")

        self.assertEqual(self.run_program("work", "off").returncode, 0)
        self.assertEqual(self.run_program("start").returncode, 0)
        self.assertEqual(self.recorded("args"), "")
        self.assertEqual(self.recorded("workdir"), "unset")

    def test_work_on_is_the_one_switch_of_the_core_and_the_readiness_for_the_cooperation(self):
        # R-008: no second hidden step. The one choice is kept in one file and the messages say both.
        on = self.run_program("work", "on")
        self.assertEqual(on.returncode, 0, on.stderr)
        self.assertIn("cooperation", on.stdout)
        self.assertEqual(sorted(n for n in os.listdir(os.path.join(self.home, "computer")) if n.startswith("work")), ["work"])
        off = self.run_program("work", "off")
        self.assertEqual(off.returncode, 0, off.stderr)
        self.assertIn("cooperation", off.stdout)
        self.assertEqual(self.run_program("start").returncode, 0)
        self.assertNotIn("-workcoop", self.recorded("args"), "work off must switch the readiness for the cooperation off with the core")
        # Without a choice at all the worker starts as before: neither flag.
        os.remove(os.path.join(self.home, "computer", "work"))
        self.assertEqual(self.run_program("start").returncode, 0)
        self.assertEqual(self.recorded("args"), "")

    def test_work_messages_name_the_data_folder_the_worker_uses(self):
        # Sol r2 F5: the standard folder by default, the owner's WORKCORE_DATA_DIR when it is set, with the autostart note.
        result = self.run_program("work", "on")
        self.assertIn(os.path.join(os.environ.get("HOME", ""), ".breans", "workcore"), result.stdout)
        env = dict(os.environ, BREANS_HOME=self.home, LANG="C", WORKCORE_DATA_DIR="/srv/own-work")
        result = subprocess.run(["sh", os.path.join(self.home, "current", "breans.sh"), "work", "off"], capture_output=True, text=True, env=env, timeout=60)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("/srv/own-work", result.stdout)
        self.assertIn("autostart does not see it", result.stdout)

    def set_connected(self, executors):
        with open(os.path.join(self.home, "computer", "executor"), "w") as f:
            f.write(executors + "\n")

    def start_with(self, **extra):
        env = dict(os.environ)
        env.pop("WORKCORE_DATA_DIR", None)
        env.pop("HOST_PERSONAL_EXECUTOR", None)
        env.pop("BREANS_EXECUTORS", None)
        env.update(BREANS_HOME=self.home, LANG="C", BREANS_WORK_SESSIONS="false", **extra)
        return subprocess.run(["sh", os.path.join(self.home, "current", "breans.sh"), "start"], capture_output=True, text=True, env=env, timeout=60)

    def test_the_worker_runs_the_connected_executor_set(self):
        # IMPL-067 F-023: a computer connected for both providers runs both; one connected for one runs that one.
        self.set_connected("codex,claude")
        result = self.start_with()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.recorded("executors"), "codex,claude")
        self.set_connected("claude")
        self.assertEqual(self.start_with().returncode, 0)
        self.assertEqual(self.recorded("executors"), "claude")

    def test_a_chosen_executor_outside_the_connected_set_is_left_out_with_a_warning(self):
        # The Orchestrator refuses the whole computer for an executor outside its set: the script narrows and says why.
        self.set_connected("codex")
        result = self.start_with(BREANS_EXECUTORS="codex,claude")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.recorded("executors"), "codex")
        self.assertIn("connected for codex only; claude is left out", result.stderr)
        self.assertIn("Add claude in the computer settings in Breans.", result.stderr)
        # HOST_PERSONAL_EXECUTOR is read the same way, and a choice of none of the connected keeps the connected set.
        result = self.start_with(HOST_PERSONAL_EXECUTOR="claude")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.recorded("executors"), "codex")
        self.assertIn("none of the chosen executors is connected", result.stderr)

    def test_a_chosen_part_of_the_connected_set_keeps_its_order(self):
        self.set_connected("codex,claude")
        result = self.start_with(BREANS_EXECUTORS="claude")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.recorded("executors"), "claude")
        result = self.start_with(BREANS_EXECUTORS="claude,codex,future")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.recorded("executors"), "codex,claude")
        self.assertIn('"future" is unknown', result.stderr)

    def test_api_executors_stay_in_the_connected_scope(self):
        self.set_connected("codex,gemini,deepseek")
        result = self.start_with(BREANS_EXECUTORS="deepseek,gemini")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.recorded("executors"), "gemini,deepseek")
        self.assertNotIn("the gemini program was not found", result.stderr)
        self.assertNotIn("the deepseek program was not found", result.stderr)

    def set_approved(self, text):
        with open(os.path.join(self.version, "scope"), "w") as f:
            f.write(text + "\n")

    def test_the_program_takes_the_providers_the_server_approves_now(self):
        # D-173: a provider added on the page «Breans — My Computer» needs no new pairing; the next start runs the server's set and keeps it.
        self.set_connected("none")
        self.set_approved("codex,claude")
        result = self.start_with()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.recorded("executors"), "codex,claude")
        self.assertIn("-action scope", self.recorded("actions"))
        with open(os.path.join(self.home, "computer", "executor")) as f:
            self.assertEqual(f.read().strip(), "codex,claude")
        # A provider the owner removed is gone at the next start.
        self.set_approved("claude")
        self.assertEqual(self.start_with().returncode, 0)
        self.assertEqual(self.recorded("executors"), "claude")

    def test_a_computer_with_no_provider_starts_and_says_it_runs_nothing(self):
        self.set_connected("codex")
        self.set_approved("none")
        result = self.start_with(BREANS_EXECUTORS="codex")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.recorded("executors"), "none")
        self.assertIn("connected with no provider", result.stderr)
        self.assertNotIn("was not found", result.stderr)

    def test_a_server_that_cannot_be_read_keeps_the_last_known_set(self):
        self.set_connected("codex,claude")
        result = self.start_with()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.recorded("executors"), "codex,claude")
        self.assertIn("could not read the providers of the computer", result.stderr)
        # An answer that is not a set is not taken either.
        self.set_approved("future")
        self.assertEqual(self.start_with().returncode, 0)
        self.assertEqual(self.recorded("executors"), "codex,claude")

    def test_a_damaged_executor_file_stops_the_start(self):
        self.set_connected("codex,codex")
        result = self.start_with()
        self.assertNotEqual(result.returncode, 0)
        self.assertIsNone(self.recorded("args"))

    def test_work_takes_only_on_or_off(self):
        result = self.run_program("work", "maybe")
        self.assertNotEqual(result.returncode, 0)
        self.assertFalse(os.path.exists(os.path.join(self.home, "computer", "work")))

    def test_workcore_commands_run_the_checked_work_core_only(self):
        result = self.run_program("workcore", "folder", "show", "--work", "w1")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("-action verify-workcore", self.recorded("actions"))
        self.assertEqual(self.recorded("workcore-args"), "folder show --work w1")
        self.assertEqual(self.recorded("workcore-workdir"), "unset")

    def test_folder_write_and_readonly_call_the_checked_work_core(self):
        for command in ("write", "readonly"):
            with self.subTest(command=command):
                result = self.run_program("folders", command, "Prices 2026")
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertIn("-action verify-workcore", self.recorded("actions"))
                self.assertEqual(self.recorded("workcore-args"), f"file {command} Prices 2026")

    def test_workcore_that_fails_its_check_is_not_run(self):
        open(os.path.join(self.version, "verify-refused"), "w").close()
        result = self.run_program("workcore", "works")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("differs from the release", result.stderr)
        self.assertIsNone(self.recorded("workcore-args"), "a work core that failed its check ran")


class EnrollAutostartTest(unittest.TestCase):
    """breans.sh enroll: after the pairing the program switches autostart on and says it runs in the background
    (IMPL-077 Г11); the user service passes the owner's provider config folders, so the existing sign-in is used (D-165).
    uname, systemctl and hostpair are stand-ins on PATH and in the version: nothing touches the real service manager."""

    def setUp(self):
        self.root = tempfile.mkdtemp(prefix="enroll-autostart-")
        self.addCleanup(shutil.rmtree, self.root, True)
        self.home = os.path.join(self.root, "BreansPersonal")
        version = os.path.join(self.home, "versions", "v1")
        os.makedirs(version)
        shutil.copy(BREANS_SH, os.path.join(version, "breans.sh"))
        self.version = version
        self.write_exe(os.path.join(version, "hostpair"), '#!/bin/sh\necho "$*" >> "$(dirname "$0")/hostpair-args"\ncat > "$(dirname "$0")/hostpair-stdin"\n')
        os.symlink(os.path.join("versions", "v1"), os.path.join(self.home, "current"))
        computer = os.path.join(self.home, "computer")
        os.makedirs(computer, mode=0o700)
        for name, text in (("host-id", "my-computer-ab12cd"), ("identity.json", "{}")):
            with open(os.path.join(computer, name), "w") as f:
                f.write(text + "\n")
        self.stubs = os.path.join(self.root, "stubs")
        os.makedirs(self.stubs)
        self.write_exe(os.path.join(self.stubs, "uname"), "#!/bin/sh\necho Linux\n")
        self.calls = os.path.join(self.root, "systemctl-calls")
        self.set_systemctl(0)
        self.user_home = os.path.join(self.root, "user")
        os.makedirs(self.user_home)

    @staticmethod
    def write_exe(path, text):
        with open(path, "w") as f:
            f.write(text)
        os.chmod(path, 0o755)

    def set_systemctl(self, code):
        self.write_exe(os.path.join(self.stubs, "systemctl"), f'#!/bin/sh\necho "$*" >> "{self.calls}"\nexit {code}\n')

    def enroll_env(self, **extra):
        env = {k: v for k, v in os.environ.items() if k not in ("CODEX_HOME", "CLAUDE_CONFIG_DIR", "HOST_CLAUDE_BIN", "XDG_CONFIG_HOME")}
        env.update(BREANS_HOME=self.home, LANG="C", HOME=self.user_home, PATH=self.stubs + os.pathsep + env.get("PATH", ""), **extra)
        return env

    @staticmethod
    def code(executors="codex"):
        payload = f"https://orch.example\n{executors}\n" + json.dumps({"v": 1, "id": "c1"})
        return "at1." + base64.b64encode(payload.encode()).decode()

    def enroll(self, *flags, code=None, **extra):
        return subprocess.run(["sh", os.path.join(self.home, "current", "breans.sh"), "enroll", *flags], input=(code or self.code()) + "\n", capture_output=True, text=True, env=self.enroll_env(**extra), timeout=60)

    def enroll_in_terminal(self, answers, code=None):
        """Runs enroll with a terminal on its input: the code, then the given answer lines to «use my sign-in»; None closes the input."""
        master, slave = pty.openpty()
        proc = subprocess.Popen(["sh", os.path.join(self.home, "current", "breans.sh"), "enroll"], stdin=slave, stdout=subprocess.PIPE, stderr=subprocess.PIPE, env=self.enroll_env(), start_new_session=True)
        os.close(slave)
        err = b""
        # The terminal's own output (the echo) is read away all the time: a terminal whose output nobody reads keeps the
        # program from ending.
        echo = threading.Thread(target=self.drain_terminal, args=(master,), daemon=True)
        echo.start()

        def wait_for(text, count):
            # Each line is written only after its prompt: the terminal settings change between the code and the question.
            nonlocal err
            deadline = time.monotonic() + 30
            while err.count(text) < count:
                ready, _, _ = select.select([proc.stderr], [], [], max(0.0, deadline - time.monotonic()))
                if not ready:
                    raise AssertionError(f"no prompt {text!r}: {err!r}")
                chunk = os.read(proc.stderr.fileno(), 4096)
                if not chunk:
                    raise AssertionError(f"the program ended before {text!r}: {err!r}")
                err += chunk

        try:
            wait_for(b"Paste the connection code", 1)
            os.write(master, ((code or self.code()) + "\n").encode())
            for i, answer in enumerate(answers, 1):
                wait_for(b"Use your sign-in", i)
                os.write(master, b"\x04" if answer is None else (answer + "\n").encode())
            out, rest = proc.communicate(timeout=60)
        finally:
            if proc.poll() is None:
                proc.kill()
                proc.wait()
            os.close(master)
        return proc.returncode, out.decode(), (err + rest).decode()

    @staticmethod
    def drain_terminal(master):
        try:
            while os.read(master, 4096):
                pass
        except OSError:
            pass

    def own_login_arg(self):
        # The stub appends one line per call: the latest enroll is the last line.
        with open(os.path.join(self.version, "hostpair-args")) as f:
            args = f.read().splitlines()[-1]
        return "yes" if "-own-login yes" in args else "no" if "-own-login no" in args else None

    def unit(self):
        with open(os.path.join(self.user_home, ".config", "systemd", "user", "breans-my-computer-worker.service")) as f:
            return f.read()

    def test_enroll_switches_autostart_on_and_passes_the_provider_folders(self):
        result = self.enroll(CODEX_HOME=os.path.join(self.user_home, "my codex"), CLAUDE_CONFIG_DIR='/x/"q"%')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("will run in the background", result.stdout)
        self.assertNotIn("Now run", result.stdout)
        with open(self.calls) as f:
            self.assertIn("enable --now breans-my-computer-worker.service", f.read())
        unit = self.unit()
        self.assertIn(f'Environment="CODEX_HOME={self.user_home}/my codex"', unit)
        self.assertIn('Environment="CLAUDE_CONFIG_DIR=/x/\\"q\\"%%"', unit)
        with open(os.path.join(self.home, "computer", "orch-url")) as f:
            self.assertEqual(f.read().strip(), "https://orch.example")
        # The approval reaches hostpair on stdin; no pairing file is ever written (review r1-computer F13).
        with open(os.path.join(self.version, "hostpair-args")) as f:
            args = f.read()
        self.assertIn("-challenge-file -", args)
        # D-165 item 1, review r4-computer U01: without a terminal and without the flag there is no answer, which is no consent.
        self.assertIn("-own-login no", args)
        with open(os.path.join(self.version, "hostpair-stdin")) as f:
            self.assertEqual(json.loads(f.read()), {"v": 1, "id": "c1"})
        self.assertFalse(os.path.exists(os.path.join(self.home, "computer", "pairing.json")))

    def test_a_computer_can_connect_with_api_providers(self):
        result = self.enroll(code=self.code("gemini,deepseek"))
        self.assertEqual(result.returncode, 0, result.stderr)
        with open(os.path.join(self.home, "computer", "executor")) as f:
            self.assertEqual(f.read().strip(), "gemini,deepseek")

    def test_api_only_pairing_never_prompts_for_a_cli_login(self):
        rc, out, err = self.enroll_in_terminal([], code=self.code("gemini,deepseek"))
        self.assertEqual(rc, 0, err)
        self.assertEqual(self.own_login_arg(), "no")
        self.assertNotIn("Use your sign-in", err)
        self.assertNotIn("is not used until you confirm", out + err)
        result = self.enroll("--use-my-login", code=self.code("gemini"))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.own_login_arg(), "no")

    def provider_key_shim(self):
        bindir = os.path.join(self.home, "bin")
        os.makedirs(bindir)
        shim = os.path.join(bindir, "breans")
        shutil.copy(SHIM, shim)
        self.write_exe(os.path.join(self.version, "hostpair"), r'''#!/bin/sh
d=$(dirname "$0")
printf '%s\n' "$*" >> "$d/hostpair-args"
case "$*" in *-remove-provider-key*) exit 0 ;; esac
IFS= read -r line || exit 1
[ "$line" = "synthetic-stdin-key" ] || exit 1
: > "$d/received-key-on-stdin"
''')
        return shim

    def test_provider_key_command_forwards_stdin_and_aliases_without_a_service_restart(self):
        shim = self.provider_key_shim()
        marker = os.path.join(self.version, "received-key-on-stdin")
        argsfile = os.path.join(self.version, "hostpair-args")
        for spelling, expected in (("gemini", "gemini"), ("deepseek", "deepseek"),
                                   ("GEMINI_API_KEY", "gemini"), ("DEEPSEEK_API_KEY", "deepseek")):
            saved = subprocess.run(["sh", shim, "provider-key", spelling], input="synthetic-stdin-key\n",
                                   capture_output=True, text=True, env=self.enroll_env(), timeout=5)
            self.assertEqual(saved.returncode, 0, saved.stderr)
            self.assertTrue(os.path.isfile(marker))
            os.remove(marker)
            self.assertIn("breans restart", saved.stdout)
            self.assertNotIn("synthetic-stdin-key", saved.stdout + saved.stderr)
            with open(argsfile) as f:
                self.assertTrue(f.read().splitlines()[-1].endswith("-provider " + expected))
            removed = subprocess.run(["sh", shim, "provider-key", spelling, "--remove"], input="synthetic-stdin-key\n",
                                     capture_output=True, text=True, env=self.enroll_env(), timeout=5)
            self.assertEqual(removed.returncode, 0, removed.stderr)
            self.assertIn("breans restart", removed.stdout)
            self.assertFalse(os.path.exists(marker))
        invalid = subprocess.run(["sh", shim, "provider-key", "gemini", "synthetic-stdin-key"],
                                 capture_output=True, text=True, env=self.enroll_env(), timeout=5)
        self.assertNotEqual(invalid.returncode, 0)
        self.assertNotIn("synthetic-stdin-key", invalid.stderr)
        with open(argsfile) as f:
            args = f.read()
        self.assertEqual(args.count("-remove-provider-key"), 4)
        self.assertNotIn("synthetic-stdin-key", args)
        self.assertFalse(os.path.exists(self.calls), "save and remove must leave service restart to the owner")

    def test_provider_key_turns_off_terminal_echo_and_restores_it_after_read(self):
        shim = self.provider_key_shim()
        master, slave = pty.openpty()
        initial = termios.tcgetattr(slave)
        proc = subprocess.Popen(["sh", shim, "provider-key", "GEMINI_API_KEY"],
                                stdin=slave, stdout=subprocess.PIPE, stderr=subprocess.PIPE, env=self.enroll_env())
        try:
            self.assertTrue(select.select([proc.stderr], [], [], 5)[0], "no hidden-input prompt")
            prompt = os.read(proc.stderr.fileno(), 4096)
            self.assertIn(b"Input is hidden", prompt)
            self.assertEqual(termios.tcgetattr(slave)[3] & termios.ECHO, 0)
            os.write(master, b"synthetic-stdin-key\n")
            out, err = proc.communicate(timeout=5)
            self.assertEqual(proc.returncode, 0, err)
            self.assertEqual(termios.tcgetattr(slave), initial)
            self.assertNotIn(b"synthetic-stdin-key", out + err)
            self.assertFalse(select.select([master], [], [], 0)[0], "terminal echoed the credential")
        finally:
            if proc.poll() is None:
                proc.kill()
                proc.wait()
            os.close(slave)
            os.close(master)

    def test_a_code_without_providers_connects_the_computer_with_its_program_alone(self):
        # D-173: the second line of the code is empty (or "none"): the computer is connected, no provider is chosen, and the
        # executor file keeps "none" until the program reads the set the owner adds later.
        for line in ("", "none"):
            result = self.enroll(code=self.code(line))
            self.assertEqual(result.returncode, 0, result.stderr)
            with open(os.path.join(self.home, "computer", "executor")) as f:
                self.assertEqual(f.read().strip(), "none")
        self.assertNotEqual(self.enroll(code=self.code("future")).returncode, 0)

    def test_a_computer_with_no_provider_is_not_asked_for_the_sign_in_consent(self):
        # D-173: no provider, no sign-in to use: a terminal is not asked, and the flag of the command does not store a yes.
        code, out, err = self.enroll_in_terminal([], code=self.code("none"))
        self.assertEqual(code, 0, err)
        self.assertNotIn("Use your sign-in", err)
        self.assertEqual(self.own_login_arg(), "no")
        self.assertNotIn("is not used until you confirm", err + out)
        result = self.enroll("--use-my-login", code=self.code("none"))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.own_login_arg(), "no")
        self.assertNotIn("is not used until you confirm", result.stderr + result.stdout)

    def connect(self, token="ci1.abcDEF_-123", orch="https://orch.example", **extra):
        env = self.enroll_env(**extra)
        if token is not None:
            env["BREANS_CONNECT"] = token
        if orch is not None:
            env["BREANS_ORCH"] = orch
        return subprocess.run(["sh", os.path.join(self.home, "current", "breans.sh"), "connect"], capture_output=True, text=True, env=env, stdin=subprocess.DEVNULL, timeout=60)

    def device_hostpair(self, start_code=0, wait_code=0, wait_message="the network is down"):
        # A stand-in for the two actions of the one-command connection: install-start answers with the request and its code and
        # keeps the token it read on stdin; install-wait answers with an enrolled computer.
        self.write_exe(os.path.join(self.version, "hostpair"), f'''#!/bin/sh
[ "$HOST_PROVIDER_VAULT_KEY_ID" = device-v2 ] || exit 4
[ -z "$HOST_PROVIDER_VAULT_KEY$HOST_PROVIDER_VAULT_PREVIOUS_KEYS" ] || exit 5
echo "$*" >> "$(dirname "$0")/hostpair-args"
case "$*" in
  *install-start*)
    cat > "$(dirname "$0")/hostpair-token"
    [ {start_code} -eq 0 ] || {{ echo "the connection request was refused" >&2; exit {start_code}; }}
    echo '{{"id":"req-1","userCode":"ABCD-EFGH","expiresAt":"2026-11-24T12:10:00Z"}}' ;;
  *install-wait*)
    [ {wait_code} -eq 0 ] || {{ echo "{wait_message}" >&2; exit {wait_code}; }}
    echo '{{"hostId":"my-computer-ab12cd","state":"active"}}' ;;
esac
''')

    def hostpair_calls(self):
        with open(os.path.join(self.version, "hostpair-args")) as f:
            return f.read().splitlines()

    def test_legacy_pairing_needs_explicit_migration(self):
        self.device_hostpair()
        legacy = Path(self.home, "computer", "vault.key")
        legacy.write_text("synthetic")
        result = self.connect()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("breans secure", result.stderr)
        self.assertEqual(legacy.read_text(), "synthetic")

    def test_connect_pairs_with_one_command_and_shows_the_code_to_compare(self):
        # D-177: the token comes in the environment and reaches hostpair on its stdin only; the code is printed; the computer is
        # connected with its program alone and runs in the background.
        self.device_hostpair()
        result = self.connect()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("ABCD-EFGH", result.stdout)
        self.assertIn("will run in the background", result.stdout)
        with open(os.path.join(self.version, "hostpair-token")) as f:
            self.assertEqual(f.read().strip(), "ci1.abcDEF_-123")
        calls = self.hostpair_calls()
        self.assertEqual(len(calls), 2, calls)
        self.assertIn("-action install-start", calls[0])
        self.assertIn("-challenge-file -", calls[0])
        self.assertIn("-action install-wait -install-id req-1", calls[1])
        self.assertTrue(all("ci1." not in call for call in calls), "the token must not be on a command line")
        with open(os.path.join(self.home, "computer", "executor")) as f:
            self.assertEqual(f.read().strip(), "none")
        with open(os.path.join(self.home, "computer", "orch-url")) as f:
            self.assertEqual(f.read().strip(), "https://orch.example")
        with open(self.calls) as f:
            self.assertIn("enable --now breans-my-computer-worker.service", f.read())

    def test_connect_continues_a_started_request_after_a_failed_wait(self):
        # D-177: the window was closed or the answer of the enrollment was lost; the record of the request lets the next
        # `connect` (with no token, which was spent) follow the same request, and the server says whether it is enrolled.
        self.device_hostpair(wait_code=1)
        first = self.connect()
        self.assertNotEqual(first.returncode, 0)
        record = os.path.join(self.home, "computer", "install-request")
        with open(record) as f:
            self.assertEqual(f.read().strip(), "https://orch.example req-1")
        self.assertIn("connect", first.stderr)
        self.device_hostpair()
        second = self.connect(token=None, orch=None)
        self.assertEqual(second.returncode, 0, second.stderr)
        calls = self.hostpair_calls()
        self.assertEqual(len([c for c in calls if "install-start" in c]), 1, calls)
        self.assertIn("-action install-wait -install-id req-1", calls[-1])
        self.assertFalse(os.path.exists(record), "the record goes once the computer is connected")
        with open(os.path.join(self.home, "computer", "orch-url")) as f:
            self.assertEqual(f.read().strip(), "https://orch.example")

    def test_connect_keeps_the_record_until_the_pairing_files_are_saved(self):
        # An enrolled machine must not lose the way back: the record goes only after orch-url and executor are written.
        self.device_hostpair()
        computer = os.path.join(self.home, "computer")
        record = os.path.join(computer, "install-request")
        # orch-url cannot be written (a directory stands in its place): the enrollment succeeded, the files did not.
        os.mkdir(os.path.join(computer, "orch-url"))
        failed = self.connect()
        self.assertNotEqual(failed.returncode, 0)
        self.assertTrue(os.path.exists(record), "the record was dropped before the files were saved")
        os.rmdir(os.path.join(computer, "orch-url"))
        again = self.connect(token=None, orch=None)
        self.assertEqual(again.returncode, 0, again.stderr)
        self.assertFalse(os.path.exists(record))
        self.assertTrue(os.path.exists(os.path.join(computer, "orch-url")))

    def test_connect_drops_the_record_of_an_expired_request(self):
        self.device_hostpair(wait_code=1, wait_message="the connection request expired: start again from the page")
        self.assertNotEqual(self.connect().returncode, 0)
        self.assertFalse(os.path.exists(os.path.join(self.home, "computer", "install-request")))

    def test_connect_refuses_what_the_command_does_not_carry(self):
        self.device_hostpair()
        for kwargs in ({"token": None}, {"token": "at1.abc"}, {"token": "ci1."}, {"token": "ci1.a b"}, {"token": "ci1.a;b"}, {"orch": None}, {"orch": "ftp://orch.example"}, {"orch": "https://orch.example/x y"}):
            result = self.connect(**kwargs)
            self.assertNotEqual(result.returncode, 0, kwargs)
        self.assertFalse(os.path.exists(os.path.join(self.version, "hostpair-args")), "nothing is sent for a command that is wrong")
        self.assertFalse(os.path.exists(os.path.join(self.home, "computer", "orch-url")))

    def test_connect_leaves_the_computer_unconnected_when_the_request_fails(self):
        for start_code, wait_code in ((1, 0), (0, 1)):
            self.device_hostpair(start_code=start_code, wait_code=wait_code)
            result = self.connect()
            self.assertNotEqual(result.returncode, 0)
            self.assertFalse(os.path.exists(os.path.join(self.home, "computer", "orch-url")), (start_code, wait_code))
            self.assertFalse(os.path.exists(os.path.join(self.home, "computer", "executor")))

    def test_the_flag_in_the_command_is_the_consent(self):
        # review r4-computer U01: the SSH command of the page carries --use-my-login visibly; it answers yes without a terminal.
        result = self.enroll("--use-my-login")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.own_login_arg(), "yes")
        self.assertNotEqual(self.enroll("--use-my-loginx").returncode, 0)

    def test_the_terminal_answer_is_read_exactly(self):
        # review r4-computer U01: Enter is yes; yes and no are read in any case with spaces around; an unclear answer is asked
        # again; the end of the input or three unclear answers are no.
        for answers, want in (([""], "yes"), (["Y"], "yes"), ([" да "], "yes"), (["ДА"], "yes"), (["нет"], "no"), (["нет "], "no"),
                              (["nO"], "no"), (["НЕТ"], "no"), (["maybe", "n"], "no"), (["maybe", "yes"], "yes"),
                              (["a", "b", "c"], "no"), ([None], "no")):
            code, out, err = self.enroll_in_terminal(answers)
            self.assertEqual(code, 0, err)
            self.assertEqual(self.own_login_arg(), want, answers)

    def test_without_provider_folders_the_unit_names_none(self):
        self.assertEqual(self.enroll().returncode, 0)
        unit = self.unit()
        self.assertNotIn("CODEX_HOME", unit)
        self.assertNotIn("CLAUDE_CONFIG_DIR", unit)
        self.assertNotIn("HOST_CLAUDE_BIN", unit)

    def test_autostart_keeps_the_selected_claude_work_path(self):
        profile = os.path.join(self.user_home, "private cli", "claude-work")
        result = self.enroll(HOST_CLAUDE_BIN=profile)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn(f'Environment="HOST_CLAUDE_BIN={profile}"', self.unit())
        refreshed = subprocess.run(
            ["sh", os.path.join(self.home, "current", "breans.sh"), "autostart", "refresh"],
            capture_output=True, text=True, env=self.enroll_env(), timeout=20,
        )
        self.assertEqual(refreshed.returncode, 0, refreshed.stderr)
        self.assertIn(f'Environment="HOST_CLAUDE_BIN={profile}"', self.unit())
        self.write_exe(os.path.join(self.stubs, "uname"), '#!/bin/sh\ncase "$1" in -s) echo Darwin ;; *) /usr/bin/uname "$@" ;; esac\n')
        refreshed = subprocess.run(
            ["sh", os.path.join(self.home, "current", "breans.sh"), "autostart", "refresh"],
            capture_output=True, text=True, env=self.enroll_env(), timeout=20,
        )
        self.assertEqual(refreshed.returncode, 0, refreshed.stderr)
        plist = os.path.join(self.user_home, "Library", "LaunchAgents", "com.breans-my-computer.worker.plist")
        with open(plist, "rb") as f:
            self.assertEqual(plistlib.load(f)["EnvironmentVariables"]["HOST_CLAUDE_BIN"], profile)

    def test_a_provider_folder_with_a_control_character_is_refused_with_the_reason(self):
        # review r1-computer F14: a value that cannot be carried exactly is refused, never written changed.
        for value in ("/home/u/co\ndex", "/home/u/cl\raude"):
            result = self.enroll(CODEX_HOME=value)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn("autostart could not be switched on", result.stdout)
            self.assertIn("CODEX_HOME contains a control character", result.stdout)
            self.assertFalse(os.path.exists(os.path.join(self.user_home, ".config", "systemd", "user", "breans-my-computer-worker.service")))

    def test_a_failed_autostart_falls_back_to_the_window(self):
        self.set_systemctl(1)
        result = self.enroll()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("autostart could not be switched on", result.stdout)
        self.assertIn("breans start", result.stdout)

def service_stub(tool, calls, legacy):
    """A stand-in for launchctl or systemctl: each call is logged with whether the home of the previous name exists then."""
    return (
        "#!/bin/sh\n"
        f'echo "{tool} $* legacy-home=$([ -d "{legacy}" ] && echo yes || echo no)" >> "{calls}"\n'
        "exit 0\n"
    )


def read_calls(path):
    """The service calls a stand-in logged, one per line; none when nothing was called."""
    if not os.path.exists(path):
        return []
    with open(path) as f:
        return f.read().splitlines()


class PreviousNameInstallTest(unittest.TestCase):
    """IMPL-084: install.sh moves a computer installed under the previous name (agent-threads) into the new home. Its autostart
    is stopped and removed before the move and loaded again for the new home when it was on. The keys and the state move with
    the home, and no program of the previous release runs. launchctl and systemctl are stand-ins on the PATH of the install."""

    def arrange(self, os_name, autostart=True):
        fx = InstallFixture(self, os_name=os_name)
        legacy = os.path.join(fx.root, "data", "agent-threads")
        version = os.path.join(legacy, "versions", "v1")
        os.makedirs(version)
        marker = os.path.join(fx.root, "previous-program-ran")
        InstallFixture._write_fake(os.path.join(version, "breans.sh"), f'#!/bin/sh\ntouch "{marker}"\nexit 0\n')
        os.symlink(os.path.join("versions", "v1"), os.path.join(legacy, "current"))
        os.makedirs(os.path.join(legacy, "bin"))
        InstallFixture._write_fake(os.path.join(legacy, "bin", "agent-threads"), "#!/bin/sh\nexit 1\n")
        os.makedirs(os.path.join(legacy, "state"))
        with open(os.path.join(legacy, "state", "origin"), "w") as f:
            f.write("https://orch.example\n")
        computer = os.path.join(legacy, "computer")
        os.makedirs(computer, mode=0o700)
        for name, text in (("host-id", "my-computer-ab12cd\n"), ("vault.key", "SECRET\n"),
                           ("identity.json", '{"id": "c1"}\n'), ("orch-url", "https://orch.example\n")):
            with open(os.path.join(computer, name), "w") as f:
                f.write(text)
        calls = os.path.join(fx.root, "service-calls")
        if os_name == "darwin":
            service = os.path.join(fx.root, "Library", "LaunchAgents", "com.agent-threads.worker.plist")
            InstallFixture._write_fake(os.path.join(fx.bin, "launchctl"), service_stub("launchctl", calls, legacy))
        else:
            service = os.path.join(fx.root, "config", "systemd", "user", "agent-threads.service")
            InstallFixture._write_fake(os.path.join(fx.bin, "systemctl"), service_stub("systemctl", calls, legacy))
        if autostart:
            os.makedirs(os.path.dirname(service))
            with open(service, "w") as f:
                f.write("legacy\n")
        return fx, legacy, marker, calls, service

    def assert_keys_moved_files(self, home):
        with open(os.path.join(home, "computer", "vault.key")) as f:
            self.assertEqual(f.read(), "SECRET\n", "the key did not move with the home")
        self.assertTrue(os.path.isfile(os.path.join(home, "computer", "orch-url")))

    def assert_keys_moved(self, home):
        with open(os.path.join(home, "computer", "vault.key")) as f:
            self.assertEqual(f.read(), "SECRET\n", "the key did not move with the home")
        self.assertTrue(os.path.isfile(os.path.join(home, "computer", "identity.json")))
        self.assertTrue(os.path.isfile(os.path.join(home, "computer", "orch-url")))
        self.assertFalse(os.path.exists(os.path.join(home, "bin", "agent-threads")), "the previous shim was kept")
        with open(os.path.join(home, "bin", "breans"), "rb") as shim, open(SHIM, "rb") as src:
            self.assertEqual(shim.read(), src.read(), "bin/breans is not the shim of this release")

    def test_a_darwin_home_of_the_previous_name_moves_with_its_keys_and_autostart_follows(self):
        fx, legacy, marker, calls, plist = self.arrange("darwin")
        result = fx.install_at()
        self.assertEqual(result.returncode, 0, result.stderr)
        home = fx.default_home
        self.assertFalse(os.path.exists(legacy), "the home of the previous name is still there")
        self.assertFalse(os.path.exists(marker), "a program of the previous release ran")
        self.assertFalse(os.path.exists(plist), "the autostart of the previous name is still there")
        self.assert_keys_moved(home)
        lines = read_calls(calls)
        bootout = [i for i, line in enumerate(lines) if line == f"launchctl bootout gui/{os.getuid()}/com.agent-threads.worker legacy-home=yes"]
        bootstrap = [i for i, line in enumerate(lines)
                     if line.startswith("launchctl bootstrap ") and "com.breans-my-computer.worker.plist" in line and line.endswith("legacy-home=no")]
        self.assertEqual(len(bootout), 1, lines)
        self.assertEqual(len(bootstrap), 1, lines)
        self.assertLess(bootout[0], bootstrap[0], lines)
        new_plist = os.path.join(fx.root, "Library", "LaunchAgents", "com.breans-my-computer.worker.plist")
        with open(new_plist) as f:
            self.assertIn(os.path.join(home, "bin", "breans"), f.read(), "the new autostart does not start the new shim")

    def test_a_linux_home_of_the_previous_name_moves_and_its_unit_is_replaced(self):
        fx, legacy, marker, calls, unit = self.arrange("linux")
        result = fx.install_at()
        self.assertEqual(result.returncode, 0, result.stderr)
        home = fx.default_home
        self.assertFalse(os.path.exists(legacy), "the home of the previous name is still there")
        self.assertFalse(os.path.exists(marker), "a program of the previous release ran")
        self.assertFalse(os.path.exists(unit), "the unit of the previous name is still there")
        self.assert_keys_moved(home)
        lines = read_calls(calls)
        disable = [i for i, line in enumerate(lines) if line == "systemctl --user disable --now agent-threads.service legacy-home=yes"]
        enable = [i for i, line in enumerate(lines) if line == "systemctl --user enable --now breans-my-computer-worker.service legacy-home=no"]
        self.assertEqual(len(disable), 1, lines)
        self.assertEqual(len(enable), 1, lines)
        self.assertLess(disable[0], enable[0], lines)
        new_unit = os.path.join(fx.root, "config", "systemd", "user", "breans-my-computer-worker.service")
        with open(new_unit) as f:
            self.assertIn(os.path.join(home, "bin", "breans"), f.read(), "the new unit does not start the new shim")

    def test_a_home_whose_autostart_was_off_moves_and_stays_off(self):
        fx, legacy, marker, calls, service = self.arrange("darwin", autostart=False)
        result = fx.install_at()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse(os.path.exists(legacy), "the home of the previous name is still there")
        self.assert_keys_moved(fx.default_home)
        self.assertFalse(any("bootstrap" in line for line in read_calls(calls)), "autostart was switched on")
        self.assertFalse(os.path.exists(os.path.join(fx.root, "Library", "LaunchAgents", "com.breans-my-computer.worker.plist")))

    def test_a_feed_that_fails_a_check_changes_neither_the_service_nor_the_home(self):
        # IMPL-084 A15: the download, the checksums and the signature are verified before the autostart is removed or the home moves.
        for os_name in ("darwin", "linux"):
            for label, tamper, extra in (("a checksum that does not match", True, None), ("a signature the program refuses", False, {"FAKE_REFUSE": "1"})):
                with self.subTest(os_name=os_name, case=label):
                    fx, legacy, marker, calls, service = self.arrange(os_name)
                    if tamper:
                        name = [n for n in os.listdir(fx.feed) if n.startswith("hostpair-")][0]
                        with open(os.path.join(fx.feed, name), "a") as f:
                            f.write("tampered\n")
                    result = fx.install_at(extra_env=extra)
                    self.assertNotEqual(result.returncode, 0, result.stdout)
                    self.assertTrue(os.path.isfile(os.path.join(legacy, "computer", "vault.key")), "the home was moved")
                    self.assertTrue(os.path.isfile(service), "the autostart was removed")
                    self.assertFalse(os.path.exists(calls), "the service manager was called")
                    self.assertFalse(os.path.exists(os.path.join(legacy, ".restore-autostart")))
                    self.assertFalse(os.path.exists(fx.default_home), "the new home was created")

    def test_a_failed_install_after_the_move_is_finished_by_the_retry_and_the_autostart_comes_back(self):
        # IMPL-084 A15: the wish to restore the autostart is durable, so a retry after a failed first install restores it.
        for os_name in ("darwin", "linux"):
            with self.subTest(os_name=os_name):
                fx, legacy, marker, calls, service = self.arrange(os_name)
                first = fx.install_at(extra_env={"FAKE_REFUSE_REAL": "1"})
                self.assertNotEqual(first.returncode, 0, first.stdout)
                home = fx.default_home
                mark = os.path.join(home, ".restore-autostart")
                self.assertFalse(os.path.exists(legacy), "the home was not moved")
                self.assertTrue(os.path.isfile(mark), "the wish to restore the autostart was not kept")
                self.assertFalse(os.path.exists(service), "the previous autostart is still there")
                self.assertFalse(any("bootstrap" in line or "enable" in line for line in read_calls(calls)), read_calls(calls))
                self.assert_keys_moved_files(home)

                retry = fx.install_at()

                self.assertEqual(retry.returncode, 0, retry.stderr)
                self.assertFalse(os.path.exists(mark), "the record stays after the autostart is on again")
                lines = read_calls(calls)
                started = [line for line in lines if ("bootstrap" in line and "com.breans-my-computer.worker.plist" in line)
                           or "enable --now breans-my-computer-worker.service" in line]
                self.assertEqual(len(started), 1, lines)
                self.assert_keys_moved(home)

    def test_an_install_that_found_no_autostart_leaves_no_record(self):
        fx, legacy, marker, calls, service = self.arrange("linux", autostart=False)
        result = fx.install_at()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse(os.path.exists(os.path.join(fx.default_home, ".restore-autostart")))

    def assert_refused_untouched(self, fx, legacy, calls, service, result):
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIn("is a link", result.stderr + result.stdout)
        self.assertTrue(os.path.isfile(os.path.join(legacy, "computer", "vault.key")), "the home was moved")
        self.assertTrue(os.path.isfile(service), "the autostart was removed")
        self.assertFalse(os.path.exists(calls), "the service manager was called")
        self.assertFalse(os.path.exists(fx.default_home), "the new home was created")

    def test_a_marker_that_is_a_link_is_refused_and_nothing_is_written_through_it(self):
        # IMPL-084 R2-05: an existing .restore-autostart link must not redirect the write of the marker.
        for os_name in ("darwin", "linux"):
            with self.subTest(os_name=os_name):
                fx, legacy, marker, calls, service = self.arrange(os_name)
                victim = os.path.join(fx.root, "victim-file")
                with open(victim, "w") as f:
                    f.write("do not truncate\n")
                os.symlink(victim, os.path.join(legacy, ".restore-autostart"))
                result = fx.install_at()
                self.assert_refused_untouched(fx, legacy, calls, service, result)
                with open(victim) as f:
                    self.assertEqual(f.read(), "do not truncate\n", "the victim was written through the link")

    def test_a_legacy_bin_that_is_a_link_is_refused_before_anything_changes(self):
        # IMPL-084 R2-05: the old tree is validated before the move; a bin link would let the removal of the old shim reach another folder.
        for os_name in ("darwin", "linux"):
            with self.subTest(os_name=os_name):
                fx, legacy, marker, calls, service = self.arrange(os_name)
                outside = os.path.join(fx.root, "outside-bin")
                os.makedirs(outside)
                InstallFixture._write_fake(os.path.join(outside, "agent-threads"), "#!/bin/sh\nexit 1\n")
                import shutil
                shutil.rmtree(os.path.join(legacy, "bin"))
                os.symlink(outside, os.path.join(legacy, "bin"))
                result = fx.install_at()
                self.assert_refused_untouched(fx, legacy, calls, service, result)
                self.assertTrue(os.path.isfile(os.path.join(outside, "agent-threads")), "a file outside the home was removed")

    def test_a_legacy_shim_entry_that_links_to_a_folder_is_refused_before_anything_changes(self):
        # IMPL-084 R3 (C-R3-02): bin/breans linked to a folder would take the new shim into that folder after the move and leave no launcher.
        for os_name in ("darwin", "linux"):
            with self.subTest(os_name=os_name):
                fx, legacy, marker, calls, service = self.arrange(os_name)
                outside = os.path.join(fx.root, "outside-dir-" + os_name)
                os.makedirs(outside)
                os.symlink(outside, os.path.join(legacy, "bin", "breans"))
                result = fx.install_at()
                self.assert_refused_untouched(fx, legacy, calls, service, result)
                self.assertEqual(os.listdir(outside), [], "the shim went into a folder outside the home")

    def test_a_legacy_shim_entry_that_is_a_folder_is_refused_before_anything_changes(self):
        fx, legacy, marker, calls, service = self.arrange("linux")
        os.makedirs(os.path.join(legacy, "bin", "breans"))
        result = fx.install_at()
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIn("is a folder", result.stderr + result.stdout)
        self.assertTrue(os.path.isfile(service), "the autostart was removed")
        self.assertFalse(os.path.exists(fx.default_home), "the new home was created")

    def test_the_marker_is_created_through_a_new_file_and_leaves_no_temporary_one(self):
        fx, legacy, marker, calls, service = self.arrange("linux")
        first = fx.install_at(extra_env={"FAKE_REFUSE_REAL": "1"})
        self.assertNotEqual(first.returncode, 0, first.stdout)
        home = fx.default_home
        mark = os.path.join(home, ".restore-autostart")
        self.assertTrue(os.path.isfile(mark) and not os.path.islink(mark))
        self.assertEqual(os.stat(mark).st_mode & 0o077, 0, "the marker is readable by others")
        self.assertEqual([n for n in os.listdir(home) if n.startswith(".restore-autostart.")], [], "a temporary marker file is left")

    def test_a_fresh_machine_installs_in_the_new_home_and_touches_no_service(self):
        fx = InstallFixture(self, os_name="darwin")
        calls = os.path.join(fx.root, "service-calls")
        legacy = os.path.join(fx.root, "data", "agent-threads")
        for tool in ("launchctl", "systemctl"):
            InstallFixture._write_fake(os.path.join(fx.bin, tool), service_stub(tool, calls, legacy))
        result = fx.install_at()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(os.path.isfile(os.path.join(fx.default_home, "computer", "identity.json")))
        self.assertTrue(os.path.isfile(os.path.join(fx.default_home, "bin", "breans")))
        self.assertFalse(os.path.exists(calls), "a fresh install called the service manager")

    def test_an_explicit_home_never_moves_the_home_of_the_previous_name(self):
        fx, legacy, marker, calls, service = self.arrange("darwin")
        result = fx.install_at(fx.home)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(os.path.isfile(os.path.join(legacy, "computer", "vault.key")), "the home of the previous name was moved")
        self.assertTrue(os.path.isfile(service), "the autostart of the previous name was removed")
        self.assertFalse(os.path.exists(calls), "a run with BREANS_HOME called the service manager")
        self.assertFalse(os.path.exists(marker), "a program of the previous release ran")

    def test_a_home_of_the_new_name_that_exists_is_not_overwritten(self):
        fx, legacy, marker, calls, service = self.arrange("darwin")
        os.makedirs(fx.default_home)
        keep = os.path.join(fx.default_home, "keep")
        with open(keep, "w") as f:
            f.write("kept\n")
        result = fx.install_at()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(os.path.isfile(keep), "the existing home was changed")
        self.assertTrue(os.path.isfile(os.path.join(legacy, "computer", "vault.key")), "the home of the previous name was moved over an existing home")
        self.assertFalse(os.path.exists(calls), "the autostart of the previous name was touched")


if __name__ == "__main__":
    unittest.main()
