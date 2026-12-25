"""Screen CLI contract tests using fake app, download and network commands."""

import json
import os
from pathlib import Path
import shlex
import subprocess
import sys
import tempfile
import unittest


FIXTURE = r"""
import json
import os
from pathlib import Path
import shutil
import sys

root = Path(os.environ["SCREEN_FIXTURE"])
command = Path(sys.argv[0]).name
args = sys.argv[1:]
with (root / "log").open("a") as log:
    log.write(command + " " + " ".join(args) + "\n")

def install_binary(app, name):
    dest = app / "Contents" / "MacOS"
    dest.mkdir(parents=True)
    shutil.copyfile(__file__, dest / name)
    (dest / name).chmod(0o755)

if command == "curl":
    if args[-1].startswith("https://"):
        Path(args[args.index("--output") + 1]).write_text("archive")
    elif args[-1].endswith("/api/status"):
        status = root / "host.json"
        if not status.exists():
            sys.exit(7)
        print(status.read_text())
    else:
        sys.exit(7)
elif command == "shasum":
    sys.stdin.read()
    sys.exit((root / "bad-hash").exists())
elif command == "hdiutil" and args[0] == "attach":
    payload = Path(args[args.index("-mountpoint") + 1])
    install_binary(payload / "TailRemote.app", "TailRemote")
elif command == "ditto":
    shutil.copytree(args[-2], args[-1])
elif command == "codesign":
    sys.exit((root / "bad-signature").exists())
elif command == "Tailscale":
    if args[0] == "status":
        print((root / "tailnet.json").read_text())
    else:
        print((root / "serve.json").read_text())
elif command == "TailRemote":
    if args[0] == "start" and (root / "serve-after-start.json").exists():
        shutil.copyfile(root / "serve-after-start.json", root / "serve.json")
    print("https://192.0.2.1:7444/?token=lan-token")
"""

HOST = "my-mac.tail1234.ts.net"
URL = f"https://{HOST}:7443"
SERVE = {
    "TCP": {"7443": {"HTTPS": True}},
    "Web": {f"{HOST}:7443": {"Handlers": {"/": {"Proxy": "http://127.0.0.1:17581"}}}},
}


@unittest.skipUnless(sys.platform == "darwin", "uses the platform JSON parser")
class ScreenTest(unittest.TestCase):
    def setUp(self):
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.root = Path(work.name)
        self.apps = self.root / "Applications"
        self.apps.mkdir()
        self.stubs = self.root / "bin"
        self.stubs.mkdir()
        self.fixture = f"#!{sys.executable}\n" + FIXTURE
        for name in ("curl", "hdiutil", "ditto", "shasum", "codesign", "spctl"):
            self.executable(self.stubs / name, self.fixture)
        self.executable(self.stubs / "uname", "#!/bin/sh\necho Darwin\n")
        self.executable(self.stubs / "sysctl", "#!/bin/sh\necho 1\n")
        self.executable(self.stubs / "id", "#!/bin/sh\necho 501\n")
        self.env = {
            **os.environ,
            "PATH": f"{self.stubs}:/usr/bin:/bin:/usr/sbin:/sbin",
            "HOME": str(self.root),
            "BREANS_HOME": str(self.root),
            "SCREEN_FIXTURE": str(self.root),
            "LC_ALL": "C",
        }
        source = Path(__file__).with_name("breans.sh").read_text()
        self.cli = self.root / "breans.sh"
        self.cli.write_text(
            source.replace("screen_system_apps=/Applications", f"screen_system_apps={shlex.quote(str(self.apps))}")
            .replace("/opt/homebrew/bin/tailscale /usr/local/bin/tailscale", "/nonexistent/tailscale")
        )
        self.write_json("tailnet", {
            "BackendState": "Running", "TUN": True,
            "Self": {"DNSName": f"{HOST}.", "Online": True},
            "CertDomains": [HOST],
        })
        self.write_json("host", {
            "platform": "macos", "url": URL, "screenRecording": True, "accessibility": True,
            "displays": [{}], "direct": {"enabled": False, "listening": False, "token": "lan-token"},
        })
        self.write_json("serve", SERVE)

    def executable(self, path, source):
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(source)
        path.chmod(0o755)

    def write_json(self, name, data):
        (self.root / (name + ".json")).write_text(json.dumps(data))

    def existing_apps(self):
        for name in ("TailRemote", "Tailscale"):
            self.executable(self.apps / f"{name}.app" / "Contents" / "MacOS" / name, self.fixture)

    def run_screen(self, action):
        result = subprocess.run(
            ["/bin/sh", self.cli, "screen", action], env=self.env, text=True, capture_output=True, timeout=15
        )
        self.assertNotIn("lan-token", result.stdout + result.stderr)
        return result

    def test_first_prepare_verifies_tailremote_without_tailscale_or_app_launch(self):
        (self.root / "host.json").unlink()
        result = self.run_screen("prepare")
        self.assertEqual((result.returncode, result.stdout), (0, "installed\n"), result.stderr)
        log = (self.root / "log").read_text()
        self.assertIn("/v2.2.0/TailRemote-arm64.dmg", log)
        self.assertLess(log.index("shasum"), log.index("hdiutil attach"))
        self.assertLess(log.index("codesign"), log.index("spctl"))
        self.assertEqual({app.name for app in self.apps.iterdir()}, {"TailRemote.app"})
        self.assertNotIn("Tailscale", log)
        self.assertNotIn("TailRemote start", log)
        self.assertEqual(self.run_screen("install").stdout, "installed\n")
        self.assertEqual((self.root / "log").read_text().count("--location"), 1)

    def test_prepare_uses_only_an_existing_private_ready_url(self):
        self.existing_apps()
        self.assertEqual(self.run_screen("prepare").stdout, URL + "\n")
        host = json.loads((self.root / "host.json").read_text())
        self.write_json("host", {**host, "direct": {"enabled": True, "token": "lan-token"}})
        self.assertEqual(self.run_screen("prepare").stdout, "installed\n")
        log = (self.root / "log").read_text()
        self.assertNotIn("Tailscale", log)
        self.assertNotIn("TailRemote start", log)

    def test_start_reuses_only_an_existing_active_tailscale_connection(self):
        self.existing_apps()
        self.write_json("serve", {})
        self.write_json("serve-after-start", SERVE)
        result = self.run_screen("start")
        self.assertEqual((result.returncode, result.stdout), (0, URL + "\n"), result.stderr)
        log = (self.root / "log").read_text()
        self.assertLess(log.index("TailRemote direct off"), log.index("TailRemote start --headless"))
        self.assertEqual(self.run_screen("status").stdout, URL + "\n")
        self.assertNotIn("--location", (self.root / "log").read_text())

    def test_start_does_not_install_tailscale(self):
        result = self.run_screen("start")
        self.assertEqual((result.returncode, result.stdout), (1, ""))
        self.assertIn("existing VPN", result.stderr)
        self.assertEqual({app.name for app in self.apps.iterdir()}, {"TailRemote.app"})
        log = (self.root / "log").read_text()
        self.assertNotIn("Tailscale", log)
        self.assertNotIn("TailRemote start", log)

    def test_bad_archive_and_bad_signature_abort_install(self):
        for marker in ("bad-hash", "bad-signature"):
            with self.subTest(marker=marker):
                (self.root / marker).touch()
                result = self.run_screen("start")
                self.assertEqual(result.returncode, 1)
                self.assertEqual(list(self.apps.iterdir()), [])
                (self.root / marker).unlink()
        self.assertNotIn("TailRemote start", (self.root / "log").read_text())

    def test_public_or_conflicting_route_blocks_start(self):
        self.existing_apps()
        public = {**SERVE, "AllowFunnel": {f"{HOST}:7443": True}}
        other = {"TCP": {"7443": {"TCPForward": "127.0.0.1:9999"}}}
        for config in (public, other, {"Foreground": {"session": public}}):
            with self.subTest(config=config):
                self.write_json("serve", config)
                result = self.run_screen("start")
                self.assertEqual((result.returncode, result.stdout), (1, ""))
                self.assertIn("private port 7443", result.stderr)
        self.assertNotIn("TailRemote start", (self.root / "log").read_text())

    def test_post_start_serve_conflict_stops_host(self):
        self.existing_apps()
        self.write_json("serve", {})
        self.write_json("serve-after-start", {**SERVE, "AllowFunnel": {f"{HOST}:7443": True}})
        result = self.run_screen("start")
        self.assertEqual((result.returncode, result.stdout), (1, ""))
        self.assertIn("TailRemote stop", (self.root / "log").read_text())

    def test_status_reports_owner_actions_and_rejects_bad_urls(self):
        self.existing_apps()
        host = json.loads((self.root / "host.json").read_text())
        self.write_json("host", {**host, "screenRecording": False})
        result = self.run_screen("status")
        self.assertEqual((result.returncode, result.stdout), (1, ""))
        self.assertIn("Accessibility", result.stderr)
        for changed in (
            {"url": "https://my-mac.tail1234.ts.net:7443/?token=lan-token"},
            {"direct": {"enabled": True, "listening": True}},
        ):
            self.write_json("host", {**host, **changed})
            result = self.run_screen("status")
            self.assertEqual((result.returncode, result.stdout), (1, ""))
        self.write_json("tailnet", {"BackendState": "NeedsLogin", "AuthURL": "https://example.com/secret"})
        result = self.run_screen("start")
        self.assertIn("No active Tailscale connection", result.stderr)
        self.assertNotIn("https://example.com/secret", result.stderr)

    def test_stop_does_not_install_or_change_tailscale(self):
        self.assertEqual(self.run_screen("stop").returncode, 0)
        self.assertFalse((self.root / "log").exists())
        self.existing_apps()
        result = self.run_screen("stop")
        self.assertEqual(result.returncode, 0, result.stderr)
        log = (self.root / "log").read_text()
        self.assertIn("TailRemote stop", log)
        self.assertNotIn("Tailscale", log)
