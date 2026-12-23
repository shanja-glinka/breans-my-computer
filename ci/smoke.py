#!/usr/bin/env python3
"""Exercise a real WorkCore over a private Unix socket, with all executors disabled."""
from contextlib import contextmanager
import json
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import time


def check(condition, message):
    if not condition:
        raise RuntimeError(message)


def exercise(binary, root):
    data = root / "state"
    data.mkdir(mode=0o700)
    env = {"HOME": str(root), "WORKCORE_DATA_DIR": str(data),
           "TMPDIR": str(root), "PATH": "/usr/bin:/bin"}
    fixture = {
        "id": "demo", "owner_id": "owner", "representative_id": "rep",
        "local_cooperator_id": "lead", "config_revision": "v1",
        "participants": [
            {"id": actor, "agent_id": f"agent-{actor}", "roles": ["worker"], "default_role": "worker"}
            for actor in ("rep", "lead", "first", "second")
        ],
        "limits": {"max_parallel_per_participant": 1, "max_attempts": 2},
    }
    source = root / "fixture.json"
    source.write_text(json.dumps(fixture), encoding="utf-8")
    message = "Check the table and return the total – “naïve” café. Don’t share it."

    @contextmanager
    def server():
        with (root / "server.log").open("wb") as log:
            process = subprocess.Popen([binary, "serve", "--executor=none"], env=env, cwd=root,
                                       stdin=subprocess.DEVNULL, stdout=log, stderr=log)
            try:
                for _ in range(300):
                    if process.poll() is not None:
                        raise RuntimeError(f"server exited with {process.returncode}")
                    if (data / "workcore.sock").is_socket():
                        break
                    time.sleep(0.05)
                else:
                    raise RuntimeError("server startup timed out")
                yield
            finally:
                if process.poll() is None:
                    process.terminate()
                try:
                    code = process.wait(12)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait()
                    raise
                check(code in (0, -signal.SIGTERM), f"unexpected server exit {code}")

    def cli(*args):
        result = subprocess.run([binary, *args], env=env, cwd=root, stdin=subprocess.DEVNULL,
                                stdout=subprocess.PIPE, timeout=20, check=True)
        return json.loads(result.stdout)

    def inspect():
        state = cli("state", "--work", "demo")["state"]
        items = state["items"]
        check(len(items) == 1 and items[0]["id"] == "task1", "expected exactly one task")
        check(not state["attempts"], "an executor unexpectedly started")
        messages = cli("messages", "--work", "demo")["messages"]["messages"]
        check(len(messages) == 1 and messages[0]["item_id"] == "task1"
              and messages[0]["id"] == "source1", "expected exactly one source message")
        result = cli("message", "--work", "demo", "--id", "source1")
        check(result["message"]["text"] == message, "original message changed")
        return items[0]["state"]

    send = ["send", "--work", "demo", "--to", "lead", "--actor", "owner",
            "--command-id", "send1", "--item-id", "task1", "--message-id", "source1",
            "--text", message]
    with server():
        cli("register", "--file", str(source), "--command-id", "register1")
        cli(*send)
        cli(*send)
        initial = inspect()
        check(initial != "stopped", "unexpected initial state")
    with server():
        check(inspect() == initial, "restart changed the task")
        cli(*send)
        check(inspect() == initial, "retry changed the task")
        cli("stop", "--work", "demo", "--actor", "owner", "--item", "task1", "--command-id", "stop1")
        check(inspect() == "stopped", "stop did not persist")
    with server():
        check(inspect() == "stopped", "restart revived a stopped task")
    print(f"{binary.name}: three submissions, one task, one message, two restarts, stop retained")


if __name__ == "__main__":
    # Keep the socket name below the macOS Unix domain socket limit.
    with tempfile.TemporaryDirectory(prefix="breans-", dir="/tmp") as work:
        exercise(Path(sys.argv[1]).resolve(strict=True), Path(work))
