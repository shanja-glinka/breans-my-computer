"""Offline checks for packaging, acceptance boundaries and signed payload selection."""
import gzip
import hashlib
import io
import json
from pathlib import Path
import sys
import tarfile
import tempfile
import unittest
from unittest.mock import patch

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import verify

RELEASE = "123456789abc"
TARGET = "linux-amd64"


def fixture(root):
    records = []
    for stem in ("breans.sh", "shim.sh", "install.sh", "tools", "workcore-guide", "cli",
                 "hostworker-linux-amd64", "hostpair-linux-amd64", "workcore-linux-amd64", "speech-linux-amd64"):
        content = f"example {stem}\n".encode()
        digest = hashlib.sha256(content).hexdigest()
        name = stem if stem.endswith(".sh") else stem + "-" + digest[:16]
        (root / name).write_bytes(content)
        records.append({"name": name, "size": len(content), "sha256": digest})
    manifest = {"release": RELEASE, "serial": 12, "files": records}
    (root / "release.json").write_text(json.dumps(manifest), encoding="utf-8")
    (root / "release.json.sig").write_bytes(b"fixture")
    return manifest


class DownloadTests(unittest.TestCase):
    def setUp(self):
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.root = Path(work.name)
        self.feed = self.root / "feed"
        self.feed.mkdir()
        self.manifest = fixture(self.feed)
        self.archive = self.root / "client.tar.gz"
        self.destination = self.root / "verified"

    def bundle(self):
        return verify.packer.pack(self.feed, TARGET, self.archive, verified=self.feed)

    @staticmethod
    def metadata(feed, checked, *args):
        # Stub the Go signature boundary only for testing the surrounding archive logic.
        for name in ("release.json", "release.json.sig"):
            (checked / name).write_bytes((feed / name).read_bytes())
        return {"receipt": True}

    def check_archive(self, target=TARGET):
        return verify.verify_bundle(self.archive, target, Path("unused"), RELEASE, 12, self.destination)

    def test_round_trip_and_existing_destination(self):
        receipt = self.bundle()
        self.assertEqual(receipt["sha256"], verify.build.sha256(self.archive))
        with patch.object(verify.packer, "verified_records", self.metadata):
            self.assertEqual(self.check_archive(), {"receipt": True})
            with self.assertRaises(FileExistsError):
                self.check_archive()
        self.assertEqual((self.destination / "install.sh").read_bytes(),
                         (self.feed / "install.sh").read_bytes())

    def test_signature_failure_keeps_output_absent(self):
        self.bundle()
        with patch.object(verify.packer, "verified_records", side_effect=ValueError("invalid signature")):
            with self.assertRaisesRegex(ValueError, "signature"):
                self.check_archive()
        self.assertFalse(self.destination.exists())

    def test_wrong_platform(self):
        self.bundle()
        with patch.object(verify.packer, "verified_records", self.metadata):
            with self.assertRaises(ValueError):
                self.check_archive("darwin-arm64")
        self.assertFalse(self.destination.exists())

    def test_damaged_payload(self):
        self.bundle()
        content = gzip.decompress(self.archive.read_bytes())
        self.archive.write_bytes(gzip.compress(content.replace(b"example install.sh", b"changed install.sh")))
        with patch.object(verify.packer, "verified_records", self.metadata):
            with self.assertRaisesRegex(ValueError, "signed platform"):
                self.check_archive()
        self.assertFalse(self.destination.exists())

    def test_packer_checks_before_publishing(self):
        (self.feed / "install.sh").write_bytes(b"changed")
        with self.assertRaises(ValueError):
            self.bundle()
        self.assertFalse(self.archive.exists())

    def test_traversal_duplicates_and_links(self):
        for name, kind in [("../parent", tarfile.REGTYPE), ("install.sh", tarfile.SYMTYPE),
                           ("install.sh", tarfile.REGTYPE)]:
            with self.subTest(name=name, kind=kind):
                with tarfile.open(self.archive, "w:gz") as archive:
                    for _ in range(2):
                        header = tarfile.TarInfo(name)
                        header.type, header.size = kind, 1
                        archive.addfile(header, io.BytesIO(b"x"))
                with self.assertRaises(ValueError):
                    self.check_archive()
                self.assertFalse(self.destination.exists())

    def test_incomplete_platform(self):
        self.manifest["files"].pop()
        with self.assertRaisesRegex(ValueError, "missing"):
            verify.packer.selected_files(self.manifest, TARGET, complete=True)

    def test_rosetta_uses_the_same_platform_as_the_installer(self):
        with patch.object(verify.platform, "system", return_value="Darwin"), \
                patch.object(verify.platform, "machine", return_value="x86_64"), \
                patch.object(verify.subprocess, "run") as probe:
            probe.return_value.returncode = 0
            probe.return_value.stdout = b"1\n"
            self.assertEqual(verify.native_target(), "darwin-arm64")
            probe.return_value.stdout = b"0\n"
            self.assertEqual(verify.native_target(), "darwin-amd64")

    def test_invalid_identity(self):
        for label, serial in [(RELEASE, 0), (RELEASE, 2**64), ("latest", 1)]:
            with self.assertRaises(ValueError):
                verify.identity(label, serial)


if __name__ == "__main__":
    unittest.main()
