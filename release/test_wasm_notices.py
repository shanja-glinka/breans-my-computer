import hashlib
import io
import json
from pathlib import Path
import tarfile
import tempfile
import unittest
from unittest.mock import patch

import wasm_notices as wasm


def fixture_archive(name, version, files, symlinks=()):
    manifest = f'[package]\nname = "{name}"\nversion = "{version}"\nlicense = "MIT"\n'
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode="w:gz") as archive:
        for path, data in {"Cargo.toml": manifest.encode(), **files}.items():
            member = tarfile.TarInfo(f"{name}-{version}/{path}")
            member.size = len(data)
            archive.addfile(member, io.BytesIO(data))
        for path in symlinks:
            member = tarfile.TarInfo(f"{name}-{version}/{path}")
            member.type = tarfile.SYMTYPE
            member.linkname = "/outside"
            archive.addfile(member)
    return buffer.getvalue()


def fixture_lock(name, version, checksum, registry=wasm.CRATES_IO):
    return f"""
version = 4
[[package]]
name = "breans-resvg"
version = "0.1.0"
[[package]]
name = "{name}"
version = "{version}"
source = "{registry}"
checksum = "{checksum}"
""".encode()


class WasmNoticeTests(unittest.TestCase):
    def setUp(self):
        self.addCleanup((temp_dir := tempfile.TemporaryDirectory()).cleanup)
        self.root = Path(temp_dir.name)

    def test_the_notices_belong_to_the_build_inputs(self):
        sources = wasm.source_files()
        self.assertEqual({Path(path).name for path in sources}, {Path(path).name for path in wasm.SOURCE_FILES})
        self.assertEqual(wasm.check(), len(wasm.locked_crates(sources[wasm.SOURCE_DIR + "/Cargo.lock"])))

    def test_exports_identical_notices_and_inventory_without_cargo_config(self):
        license_bytes = b"MIT fixture license\r\n"
        deps = fixture_archive("example", "1.0.0", {
            "LICENSE": license_bytes,
            "deps/NOTICE": b"not explicitly allowed",
            ".cargo/config.toml": b"synthetic config",
            ".env": b"synthetic environment",
            "../escape/LICENSE": b"outside",
        })
        checksum = hashlib.sha256(deps).hexdigest()
        (self.root / "example-1.0.0.crate").write_bytes(deps)
        sources = {
            wasm.SOURCE_DIR + "/Cargo.lock": fixture_lock("example", "1.0.0", checksum),
            wasm.SOURCE_DIR + "/src/lib.rs": b"fixture source",
        }
        out = self.root / "wasm"
        wasm.export(out, sources, wasm.fetcher(self.root))
        second = self.root / "repeat"
        wasm.export(second, sources, wasm.fetcher(self.root))
        snapshot = {
            path.relative_to(out).as_posix(): path.read_bytes()
            for path in out.rglob("*") if path.is_file()
        }
        self.assertEqual(snapshot, {
            path.relative_to(second).as_posix(): path.read_bytes()
            for path in second.rglob("*") if path.is_file()
        })
        self.assertEqual(set(snapshot), {
            "README.md", "INVENTORY.json", "notices/example-1.0.0/LICENSE",
        })
        inventory = json.loads(snapshot["INVENTORY.json"])
        package, = inventory["packages"]
        notice, = package["notices"]
        self.assertEqual(package["archive"]["sha256"], checksum)
        self.assertEqual(package["license"], "MIT")
        self.assertEqual(notice["cratePath"], "LICENSE")
        self.assertEqual(snapshot[notice["path"]], license_bytes)
        self.assertEqual(hashlib.sha256(snapshot[notice["path"]]).hexdigest(), notice["sha256"])
        self.assertEqual({entry["path"]: entry["sha256"] for entry in inventory["sourceFiles"]},
                         {path: hashlib.sha256(data).hexdigest() for path, data in sources.items()})
        with self.assertRaises(FileExistsError):
            wasm.export(out, sources, wasm.fetcher(self.root))

    def test_wrong_archive_checksum_fails_before_tar_parsing_and_leaves_no_export(self):
        checksum = "0" * 64
        (self.root / "example-1.0.0.crate").write_bytes(b"not even a tar archive")
        out = self.root / "wasm"
        sources = {wasm.SOURCE_DIR + "/Cargo.lock": fixture_lock("example", "1.0.0", checksum)}
        with self.assertRaisesRegex(ValueError, "SHA-256 mismatch"):
            wasm.export(out, sources, wasm.fetcher(self.root))
        self.assertFalse(out.exists())
        self.assertEqual(list(self.root.iterdir()), [self.root / "example-1.0.0.crate"])

    def test_unknown_sources_and_crates_without_a_notice_fail(self):
        lock = fixture_lock("example", "1.0.0", "0" * 64, registry="git+https://example.com/repo")
        with self.assertRaisesRegex(ValueError, "unrecognized source"):
            wasm.locked_crates(lock)
        deps = fixture_archive("example", "1.0.0", {})
        (self.root / "example-1.0.0.crate").write_bytes(deps)
        with self.assertRaisesRegex(ValueError, "missing notices"):
            wasm.crate_notices(self.root, wasm.fetcher(self.root), "example", "1.0.0", hashlib.sha256(deps).hexdigest())

    def test_rejects_archive_symlink_at_license_path(self):
        deps = fixture_archive("example", "1.0.0", {}, symlinks=["LICENSE"])
        checksum = hashlib.sha256(deps).hexdigest()
        (self.root / "example-1.0.0.crate").write_bytes(deps)
        with self.assertRaisesRegex(ValueError, "expected regular file"):
            wasm.crate_notices(self.root, wasm.fetcher(self.root), "example", "1.0.0", checksum)

    def test_workspace_notice_requires_crate_revision_and_pinned_bytes(self):
        name, version = "zune-core", "0.4.12"
        revision = wasm.ZUNE_REVISIONS[(name, version)]
        metadata = {"git": {"sha1": revision}, "path_in_vcs": "crates/zune-core"}
        deps = fixture_archive(name, version, {".cargo_vcs_info.json": json.dumps(metadata).encode()})
        crate_file = self.root / f"{name}-{version}.crate"
        crate_file.write_bytes(deps)
        fetch = wasm.fetcher(self.root)
        checksum = hashlib.sha256(deps).hexdigest()
        text = b"example workspace copyright"
        workspace_path = self.root / f"{revision}-LICENSE.md"
        workspace_path.write_bytes(text)
        with patch.object(wasm, "ZUNE_NOTICES", {"LICENSE.md": hashlib.sha256(text).hexdigest()}):
            registry = wasm.crate_notices(self.root, fetch, name, version, checksum)
            notice, = registry["notices"]
            self.assertEqual(notice["workspaceCommit"], revision)
            self.assertEqual((self.root / notice["path"]).read_bytes(), text)
            self.assertEqual(len(registry["referenceTexts"]), 2)
            workspace_path.write_bytes(b"tampered data")
            with self.assertRaisesRegex(ValueError, "SHA-256 mismatch"):
                wasm.crate_notices(self.root, fetch, name, version, checksum)
        metadata["git"]["sha1"] = "0" * 40
        deps = fixture_archive(name, version, {".cargo_vcs_info.json": json.dumps(metadata).encode()})
        crate_file.write_bytes(deps)
        with self.assertRaisesRegex(ValueError, "unexpected workspace provenance"):
            wasm.crate_notices(self.root, fetch, name, version, hashlib.sha256(deps).hexdigest())


if __name__ == "__main__":
    unittest.main()
