import base64
import fcntl
import hashlib
import json
import os
from pathlib import Path
import platform
import runpy
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest

from test_shim import FAKE_HOSTPAIR, FAKE_HOSTWORKER


HERE = Path(__file__).parent
# The signing tool is not public. The proof with real signatures runs where this repository is the submodule of the server.
SERVER = HERE.resolve().parents[2] / "services/main"
LABEL = "0123456789ab"
ORIGIN = "https://fixture.invalid"


class BundleFixture:
    def setUp(self):
        scratch = tempfile.TemporaryDirectory(prefix="breans-release-")
        self.addCleanup(scratch.cleanup)
        self.base = Path(scratch.name).resolve()
        self.feed = self.base / "feed"
        self.feed.mkdir()
        self.archive = self.base / "release.tar.gz"
        self.home = self.base / "home"
        self.home.mkdir()
        self.app = self.home / ".local/share/breans-my-computer"
        self.log = self.base / "executed"
        self.other = self.base / "curl-called"
        self.arch = {"x86_64": "amd64", "amd64": "amd64", "arm64": "arm64", "aarch64": "arm64"}[platform.machine().lower()]
        self.target = f"{platform.system().lower()}-{self.arch}"
        stub_bin = self.base / "bin"
        stub_bin.mkdir()
        fake_curl = stub_bin / "curl"
        fake_curl.write_text('#!/bin/sh\n: > "$CURL_CALLED"\nexit 2\n')
        fake_curl.chmod(0o755)
        self.env = {
            "HOME": str(self.home),
            "TMPDIR": str(self.base),
            "PATH": f"{stub_bin}:/usr/bin:/bin",
            "LC_ALL": "C",
            "CURL_CALLED": str(self.other),
            "EXECUTED": str(self.log),
        }

    def signed_feed_fixture(self):
        installer = (HERE / "install.sh").read_text()
        installer = installer.replace("set -eu\n", 'set -eu\nprintf "installer\\n" >> "$EXECUTED"\n', 1)
        worker = FAKE_HOSTWORKER.replace('action= home= feed= value= origin=', """
printf 'worker\n' >> "$EXECUTED"
action= home= feed= value= origin=
""")
        entries = []
        for name, content in (
            ("install.sh", installer),
            ("breans.sh", (HERE / "breans.sh").read_text()),
            ("shim.sh", (HERE / "shim.sh").read_text()),
            (f"hostworker-{self.target}", worker),
            (f"hostpair-{self.target}", FAKE_HOSTPAIR),
            ("hostworker-linux-arm64" if self.target != "linux-arm64" else "hostworker-darwin-amd64", "other platform"),
        ):
            content = content.encode()
            digest = hashlib.sha256(content).hexdigest()
            if not name.endswith(".sh"):
                name = f"{name}-{digest[:16]}"
            (self.feed / name).write_bytes(content)
            entries.append({"name": name, "sha256": digest, "size": len(content)})
        (self.feed / "release.json").write_text(json.dumps({"release": LABEL, "serial": 1, "files": entries}))
        (self.feed / "release.json.sig").write_text("Fixture signature validated by the worker stub.\n")
        keys = self.feed / "keys"
        keys.mkdir()
        (keys / "3.json").write_text("{}\n")
        (keys / "3.json.sig").write_text("Fixture transition signature.\n")

    def pack(self, target=None, archive=None):
        return subprocess.run([sys.executable, HERE / "pack-release.py", self.feed, target or self.target, archive or self.archive],
                              text=True, capture_output=True, timeout=120)

    def verified_install(self, digest, archive=None, origin=ORIGIN):
        # Execute exactly the independent verification recipe people see in INSTALL.md.
        recipe = (HERE / "INSTALL.md").read_text().split("<!-- verified-release-install -->", 1)[1]
        recipe = recipe.split("```sh\n", 1)[1].split("```", 1)[0]
        replacements = {
            "/absolute/path/to/release.tar.gz": str(archive or self.archive),
            "SHA-256 from the trusted channel": digest,
            "address of the Breans site": origin,
        }
        for old, new in replacements.items():
            recipe = recipe.replace(old, new)
        return subprocess.run(["sh", "-c", recipe], text=True, capture_output=True, env=self.env, cwd=self.base, timeout=90)


def archive_digest(archive):
    digest = hashlib.sha256()
    with archive.open("rb") as source:
        for chunk in iter(lambda: source.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


class ReleaseBundleTest(BundleFixture, unittest.TestCase):
    def test_no_replace_at_the_final_rename_even_if_an_empty_destination_appears(self):
        publish = runpy.run_path(str(HERE / "pack-release.py"))["publish_directory"]
        draft, final = self.base / "draft", self.base / "final"
        draft.mkdir()
        (draft / "proof").write_text("complete")
        original = draft.stat().st_ino
        final.mkdir()
        competing = final.stat().st_ino
        with self.assertRaises(FileExistsError):
            publish(draft, final)
        self.assertEqual(final.stat().st_ino, competing)
        self.assertEqual(list(final.iterdir()), [])
        final.rmdir()
        publish(draft, final)
        self.assertFalse(draft.exists())
        self.assertEqual(final.stat().st_ino, original)
        self.assertEqual((final / "proof").read_text(), "complete")

    def test_verified_bundle_installs_without_fetching(self):
        self.signed_feed_fixture()
        self.env.update(BREANS_CONNECT="ci1.inherited-fixture", BREANS_ORCH="https://must-not-contact.invalid")
        packed = self.pack()
        self.assertEqual(packed.returncode, 0, packed.stderr)
        digest = hashlib.sha256(self.archive.read_bytes()).hexdigest()
        self.assertIn(f"SHA-256 {digest}", packed.stdout)
        with tarfile.open(self.archive) as archive:
            names = archive.getnames()
            self.assertIn("keys/3.json.sig", names)
            self.assertEqual(sum(name.startswith("hostworker-") for name in names), 1)
            self.assertTrue(all(entry.isfile() for entry in archive.getmembers()))
        installed = self.verified_install(digest)
        self.assertEqual(installed.returncode, 0, installed.stderr)
        self.assertIn("Release archive matches the trusted SHA-256.", installed.stdout)
        self.assertNotIn("Connecting the computer", installed.stdout)
        self.assertEqual(self.log.read_text().splitlines(), ["installer", "worker", "worker"])
        self.assertTrue((self.app / "bin/breans").is_file())
        self.assertTrue((self.app / "computer/identity.json").is_file())
        self.assertFalse(self.other.exists(), "installation contacted the feed")

    def test_wrong_digest_and_modified_download_stop_before_installer_or_worker(self):
        self.signed_feed_fixture()
        packed = self.pack()
        self.assertEqual(packed.returncode, 0, packed.stderr)
        digest = hashlib.sha256(self.archive.read_bytes()).hexdigest()
        wrong_digest = self.verified_install("0" * 64)
        self.assertNotEqual(wrong_digest.returncode, 0)
        self.assertIn("SHA-256 mismatch", wrong_digest.stderr)
        with self.archive.open("ab") as archive:
            archive.write(b"changed")
        modified = self.verified_install(digest)
        self.assertNotEqual(modified.returncode, 0)
        self.assertIn("SHA-256 mismatch", modified.stderr)
        self.assertFalse(self.log.exists(), "Breans code ran before the digest check")
        self.assertFalse(self.app.exists())
        self.assertFalse(self.other.exists())

    def test_pack_refuses_changed_payload(self):
        self.signed_feed_fixture()
        (self.feed / "install.sh").write_text("changed")
        packed = self.pack()
        self.assertNotEqual(packed.returncode, 0)
        self.assertIn("does not match the release manifest", packed.stderr)
        self.assertFalse(self.archive.exists())


@unittest.skipUnless(os.environ.get("BREANS_TEST_REAL_RELEASE") == "1" and SERVER.is_dir(), "opt-in real offline release proof")
class RealReleaseBundleTest(BundleFixture, unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        fixture = tempfile.TemporaryDirectory(prefix="breans-real-release-")
        cls.addClassCleanup(fixture.cleanup)
        cls.tool_home = Path(fixture.name).resolve()
        cls.signer = cls.tool_home / "releasesign"
        cls.key_dir = cls.tool_home / "keys"
        cls.verifier = cls.tool_home / "hostworker"
        tool_env = {
            "HOME": os.environ["HOME"], "PATH": os.environ["PATH"], "GOENV": "off",
            "GOWORK": "off", "GOTOOLCHAIN": "local", "GOPROXY": "off", "GOSUMDB": "off",
            "GOAUTH": "off", "GOVCS": "*:off",
            "CGO_ENABLED": "0",
        }
        for name in ("GOCACHE", "GOMODCACHE", "TMPDIR"):
            if value := os.environ.get(name):
                tool_env[name] = value
        subprocess.run(["go", "build", "-mod=readonly", "-p", "2", "-o", cls.signer, "./cmd/releasesign"],
                       env=tool_env, cwd=SERVER, check=True, timeout=300)
        sign_env = {"HOME": str(cls.tool_home), "PATH": "/usr/bin:/bin", "LC_ALL": "C"}
        entry = subprocess.run([cls.signer, "keygen", "--out", cls.key_dir, "--index", "1"],
                               env=sign_env, check=True, capture_output=True, text=True, timeout=10)
        cls.key_file = cls.key_dir / "release-signing.key"
        public = json.loads(entry.stdout.splitlines()[-1])
        cls.trust_file = cls.tool_home / "fixture-trust.json"
        trust = json.dumps({"schema": 1, "keys": [public]}).encode()
        cls.trust_file.write_bytes(trust)
        trust_flag = "-X main.buildTrustedKeys=" + base64.b64encode(trust).decode()
        subprocess.run(["go", "build", "-mod=readonly", "-p", "2", "-ldflags", trust_flag,
                        "-o", cls.verifier, "./cmd/hostworker"],
                       env=tool_env, cwd=HERE.resolve().parent, check=True, timeout=600)

    def setUp(self):
        super().setUp()
        bin_path = self.base / "bin"
        self.system_called = self.base / "service-manager-called"
        # Assert that lifecycle commands use only the inactive fixture service manager.
        commands = {
            "launchctl": 'case "$1" in print) echo "Could not find service"; exit 1 ;; esac',
            "systemctl": '''case "$*" in
    "--user show "*) printf "ActiveState=inactive\\nFragmentPath=\\n"; exit 0 ;;
    "--user is-enabled "*) echo disabled; exit 1 ;;
esac''',
        }
        for name, script in commands.items():
            path = bin_path / name
            path.write_text(f'#!/bin/sh\n{script}\n: > "$SERVICE_CALLED"\nexit 2\n')
            path.chmod(0o755)
        self.env["SERVICE_CALLED"] = str(self.system_called)

    def make_signed_feed(self, serial, *, bad_signature=False):
        for path in self.feed.iterdir():
            path.unlink()
        self.wrong_target = "linux-amd64" if self.target != "linux-amd64" else "darwin-amd64"
        installer = (HERE / "install.sh").read_text()
        installer = installer.replace("set -eu\n", 'set -eu\nprintf "installer\\n" >> "$EXECUTED"\n', 1)
        (self.feed / "install.sh").write_text(installer)
        for name in ("breans.sh", "shim.sh"):
            shutil.copyfile(HERE / name, self.feed / name)
        for target in (self.target, self.wrong_target):
            shutil.copyfile(self.verifier, self.feed / f"hostworker-{target}")
            (self.feed / f"hostpair-{target}").write_text(FAKE_HOSTPAIR)
            (self.feed / f"speech-{target}").write_text(f"speech fixture {target}")
        completed = subprocess.run(
            [self.signer, "sign", "--release", LABEL, "--package", self.feed,
             "--key-file", self.key_file, "--trust", self.trust_file, "--serial", str(serial)],
            text=True, capture_output=True, env=self.env, timeout=30,
        )
        self.assertEqual(completed.returncode, 0, completed.stderr)
        if bad_signature:
            (self.feed / "release.json.sig").write_bytes(base64.b64encode(bytes(64)) + b"\n")

    def make_matrix(self, omit=None):
        targets = ("darwin-amd64", "darwin-arm64", "linux-amd64", "linux-arm64")
        for name in ("install.sh", "breans.sh", "shim.sh", "cli", "tools", "workcore-guide"):
            (self.feed / name).write_text(f"fixture {name}\n")
        for target in targets:
            for cmd in ("hostworker", "hostpair", "workcore", "speech"):
                name = f"{cmd}-{target}"
                if name != omit:
                    (self.feed / name).write_text(f"fixture {name}\n")
        subprocess.run(
            [self.signer, "sign", "--release", LABEL, "--package", self.feed, "--key-file",
             self.key_file, "--trust", self.trust_file, "--serial", "9"],
            check=True, capture_output=True, env=self.env, timeout=30,
        )
        return targets

    def prepare_downloads(self, output, *, ok=False, serial=9, verifier=None):
        result = subprocess.run(
            [sys.executable, "-B", HERE / "pack-release.py", self.feed, "all", output,
             "--release", LABEL, "--serial", str(serial), "--trust", self.trust_file,
             "--verifier", verifier or self.signer],
            env=self.env, text=True, capture_output=True, timeout=30,
        )
        self.assertEqual(result.returncode == 0, ok, result.stderr + result.stdout)
        self.assertFalse(self.log.exists(), "packing must not execute a downloaded program")

    def test_prepares_one_verified_matrix_with_only_selected_signed_files(self):
        targets = self.make_matrix()
        (self.feed / "private-note").write_text("absent from public result")
        output = self.base / "draft"
        self.prepare_downloads(output, ok=True)
        index = json.loads((output / "downloads.json").read_bytes())
        self.assertEqual(index["serial"], "9")
        self.assertEqual(index["release"], LABEL)
        raw = (self.feed / "release.json").read_bytes()
        self.assertEqual(index["manifestSha256"], hashlib.sha256(raw).hexdigest())
        self.assertEqual([a["target"] for a in index["downloads"]], list(targets))
        self.assertCountEqual([p.name for p in output.iterdir()],
                              ["README.md", "SHA256SUMS", "downloads.json", "release.json", "release.json.sig",
                               *(a["file"] for a in index["downloads"])])
        self.assertEqual((output / "release.json").read_bytes(), raw)
        self.assertEqual((output / "release.json.sig").read_bytes(), (self.feed / "release.json.sig").read_bytes())
        notes = (output / "README.md").read_text()
        sums = (output / "SHA256SUMS").read_text().splitlines()
        for item in index["downloads"]:
            archive = output / item["file"]
            digest = hashlib.sha256(archive.read_bytes()).hexdigest()
            self.assertEqual(archive.stat().st_size, item["size"])
            self.assertEqual(digest, item["sha256"])
            self.assertIn(f"{digest}  {archive.name}", sums)
            self.assertIn(archive.name, notes)
            self.assertIn(digest, notes)
            with tarfile.open(archive, "r:gz") as packed:
                self.assertEqual(packed.extractfile("release.json").read(), raw)
                self.assertEqual(packed.extractfile("release.json.sig").read(),
                                 (self.feed / "release.json.sig").read_bytes())
                files = [entry for entry in json.loads(raw)["files"] if
                         not any(target in entry["name"] for target in targets if target != item["target"])]
                self.assertEqual(len(files), 10)
                self.assertCountEqual(packed.getnames(), ["release.json", "release.json.sig",
                                                          *(entry["name"] for entry in files)])
                for entry in files:
                    data = packed.extractfile(entry["name"]).read()
                    self.assertEqual(hashlib.sha256(data).hexdigest(), entry["sha256"])
        second = self.base / "second"
        self.prepare_downloads(second, ok=True)
        self.assertEqual((output / "downloads.json").read_bytes(), (second / "downloads.json").read_bytes())
        self.prepare_downloads(output)
        self.assertEqual((output / "downloads.json").read_bytes(), (second / "downloads.json").read_bytes())

    def test_draft_rejects_an_old_release_and_any_unverified_metadata(self):
        self.make_matrix()
        output = self.base / "absent"
        self.prepare_downloads(output, serial=10)
        self.assertFalse(output.exists())
        self.prepare_downloads(output, verifier="/usr/bin/true")
        self.assertFalse(output.exists())
        sig = self.feed / "release.json.sig"
        sig.write_bytes(base64.b64encode(bytes(64)) + b"\n")
        self.prepare_downloads(output)
        self.assertFalse(output.exists())

    def test_draft_never_leaves_a_partial_matrix_after_a_late_payload_failure(self):
        self.make_matrix()
        next(self.feed.glob("workcore-linux-arm64-*")).write_text("changed bytes")
        output = self.base / "absent"
        self.prepare_downloads(output)
        self.assertFalse(output.exists())

    def test_draft_does_not_offer_an_incomplete_platform(self):
        self.make_matrix(omit="workcore-linux-arm64")
        output = self.base / "absent"
        self.prepare_downloads(output)
        self.assertFalse(output.exists())

    def test_draft_requires_speech_on_every_platform(self):
        self.make_matrix(omit="speech-darwin-arm64")
        output = self.base / "absent"
        self.prepare_downloads(output)
        self.assertFalse(output.exists())

    def run_lifecycle(self, *args):
        return subprocess.run([self.app / "bin/breans", *args], env=self.env, text=True,
                              capture_output=True, timeout=30, stdin=subprocess.DEVNULL, start_new_session=True)

    def test_signed_bundle_lifecycle_and_downgrade_after_uninstall(self):
        old = self.base / "previous.tar.gz"
        self.make_signed_feed(41)
        packed = self.pack(archive=old)
        self.assertEqual(packed.returncode, 0, packed.stderr)
        self.make_signed_feed(42)
        packed = self.pack()
        self.assertEqual(packed.returncode, 0, packed.stderr)
        digest = archive_digest(self.archive)
        self.assertIn(f"SHA-256 {digest}", packed.stdout)
        installed = self.verified_install(digest)
        self.assertEqual(installed.returncode, 0, installed.stderr)
        self.assertIn(f"version {LABEL}-42", installed.stdout)
        package = self.app / "versions" / f"{LABEL}-42"
        self.assertEqual((package / "release.json").read_bytes(), (self.feed / "release.json").read_bytes())
        self.assertTrue((package / "complete").is_file())
        self.assertEqual((package / "breans-speech").read_text(), f"speech fixture {self.target}")
        self.assertTrue(os.access(package / "breans-speech", os.X_OK))
        self.assertFalse((self.app / "computer/machine").exists(), "a machine identity was created")

        data = self.home / ".breans/workcore"
        data.mkdir(parents=True)
        (data / "project.db").write_text("fixture project")
        self.assertEqual(self.run_lifecycle("stop").returncode, 0)
        self.assertEqual(self.run_lifecycle("reset").returncode, 0)
        self.assertTrue(package.exists())
        uninstalled = self.run_lifecycle("uninstall", "--yes")
        self.assertEqual(uninstalled.returncode, 0, uninstalled.stderr)
        self.assertFalse(package.exists())
        self.assertEqual(os.readlink(self.app / "current"), f"versions/{LABEL}-42")
        self.assertEqual((data / "project.db").read_text(), "fixture project")

        stale = self.verified_install(archive_digest(old), archive=old, origin="https://second-fixture.invalid")
        self.assertNotEqual(stale.returncode, 0)
        self.assertIn("serial 41, installed 42", stale.stderr)
        self.assertFalse((self.app / "current").exists())
        self.assertFalse((self.app / "bin/breans").exists())
        repaired = self.verified_install(digest)
        self.assertEqual(repaired.returncode, 0, repaired.stderr)
        self.assertFalse(self.other.exists(), "installation contacted the feed")
        self.assertFalse(self.system_called.exists(), "installation modified the service manager")

    def test_real_verifier_refuses_wrong_signature_and_wrong_platform(self):
        self.make_signed_feed(42, bad_signature=True)
        packed = self.pack()
        self.assertEqual(packed.returncode, 0, packed.stderr)
        unsigned = self.verified_install(archive_digest(self.archive))
        self.assertNotEqual(unsigned.returncode, 0)
        self.assertIn("signature", unsigned.stderr)
        self.assertFalse(self.app.exists())
        self.archive.unlink()

        self.make_signed_feed(42)
        packed = self.pack(target=self.wrong_target)
        self.assertEqual(packed.returncode, 0, packed.stderr)
        wrong = self.verified_install(archive_digest(self.archive))
        self.assertNotEqual(wrong.returncode, 0)
        self.assertIn("contains no payload for", wrong.stderr)
        self.assertFalse(self.app.exists())
        self.assertFalse(self.other.exists())

    def test_deployed_launcher_is_migrated_before_declined_commands(self):
        self.make_signed_feed(42)
        first = self.pack()
        self.assertEqual(first.returncode, 0, first.stderr)
        installed = self.verified_install(archive_digest(self.archive))
        self.assertEqual(installed.returncode, 0, installed.stderr)
        stable = self.app / "bin/breans"
        # Reproduce the state left by a deployed updater after it activated a
        # signed release with a new launcher but kept the old stable entry.
        # A hermetic test container can receive just the published launcher
        # without the repository, its history or access to the checkout.
        original = os.environ.get("BREANS_TEST_DEPLOYED_SHIM")
        old = Path(original).read_bytes() if original else subprocess.run(
            ["git", "show", "04633a188:projects/ops/personal/shim.sh"],
            cwd=SERVER, check=True, capture_output=True, timeout=10,
        ).stdout
        self.assertEqual(hashlib.sha256(old).hexdigest(),
                         "8500b5dd4019272d5dcc67c025397691215c19affc1cae8a1f0489a99d9435bb")
        stable.write_bytes(old)
        selected = self.app / "current/hostworker"
        tracked = self.app / "bin/tracked-fixture"
        shutil.copyfile(HERE / "shim.sh", tracked)
        tracked.chmod(0o700)
        refreshed = subprocess.run([tracked, "start"], env=self.env,
                                   text=True, capture_output=True, timeout=20)
        self.assertNotEqual(refreshed.returncode, 0)
        self.assertIn("computer is not connected yet", refreshed.stderr)
        self.assertEqual(stable.read_bytes(), (HERE / "shim.sh").read_bytes())

        self.make_signed_feed(43)
        state = self.app / "state"
        with (state / "worker.lock").open("a") as worker:
            fcntl.flock(worker, fcntl.LOCK_EX)
            staged = subprocess.run([selected, "-action", "verify-install", "-home", self.app, "-feed", self.feed],
                                    env=self.env, text=True, capture_output=True, timeout=20)
        self.assertEqual(staged.returncode, 0, staged.stderr)
        self.assertIn(f"requested {LABEL}-43", staged.stdout)
        pending = state / "pending"
        pending.write_text(f"{LABEL} 43 0\n")
        (state / "max-serial").write_text("43\n")
        for command in ("status", "reset", "uninstall"):
            result = self.run_lifecycle(command)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(os.readlink(self.app / "current"), f"versions/{LABEL}-42")
            self.assertEqual(pending.read_text(), f"{LABEL} 43 0\n")
            self.assertTrue((self.app / "versions" / f"{LABEL}-43" / "complete").is_file())
        refused = self.run_lifecycle("uninstall", "--yes")
        self.assertNotEqual(refused.returncode, 0)
        self.assertIn("finish the signed release switch first", refused.stderr)
        self.assertEqual((state / "max-serial").read_text(), "43\n")
        self.assertFalse(self.other.exists())
        self.assertFalse(self.system_called.exists())

    def test_truncated_real_archive_stops_in_independent_preflight(self):
        self.make_signed_feed(42)
        packed = self.pack()
        self.assertEqual(packed.returncode, 0, packed.stderr)
        digest = archive_digest(self.archive)
        with self.archive.open("r+b") as output:
            output.truncate(self.archive.stat().st_size - 100)
        result = self.verified_install(digest)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("SHA-256 mismatch", result.stderr)
        self.assertFalse(self.log.exists(), "the installer executed")
        self.assertFalse(self.app.exists())
        self.assertFalse(self.other.exists())


if __name__ == "__main__":
    unittest.main()
