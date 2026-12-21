#!/usr/bin/env python3
"""Verify the standalone inputs, build the selected targets and exercise the native binary."""
import argparse
import json
from pathlib import Path
import subprocess
import sys
import tempfile

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import verify

ROOT, SOURCE = verify.ROOT, verify.SOURCE


def require(condition, reason):
    if not condition:
        raise ValueError(reason)


def check_inputs():
    verify.build.verify_checksums(SOURCE)
    spec = json.loads((SOURCE / "SOURCE.json").read_bytes())
    require(spec["kind"] == "clean-monorepo-snapshot", "developer snapshot refused")
    verify.build.build_identity(spec)
    release = json.loads((SOURCE / "RELEASE-SOURCE.json").read_bytes())
    require(release["coverage"] == "release-inputs" and not release["missing"]
            and release["sourceTree"] == spec["monorepoTree"], "incomplete release inputs")
    for record in release["files"]:
        path = SOURCE / verify.build.relative_path(record["path"])
        require(verify.build.sha256(path) == record["sha256"]
                and path.stat().st_mode & 0o111 == int(record["gitMode"], 8) & 0o111,
                f"incorrect release file {path}")
    wasm = ROOT / "wasm"
    inventory = json.loads((wasm / "INVENTORY.json").read_bytes())
    require(inventory["sourceCommit"] == spec["monorepoCommit"], "unexpected WASM origin")
    records = inventory["sourceFiles"] + inventory["referenceTexts"]
    for package in inventory["packages"]:
        records.extend(package["notices"])
    files = {path.relative_to(wasm).as_posix() for path in wasm.rglob("*") if path.is_file()}
    files.difference_update({"INVENTORY.json", "README.md"})
    for record in records:
        name = record["path"]
        path = wasm / verify.build.relative_path(name)
        require(name in files and not path.is_symlink() and verify.build.sha256(path) == record["sha256"],
                f"unexpected WASM input {name}")
        files.remove(name)
    require(not files, "unlisted WASM source or notice")
    for name in verify.packer.SHARED:
        subprocess.run(["sh", "-n", SOURCE / "release" / name], check=True)
    subprocess.run(["bash", "-n", SOURCE / "release/build.sh"], check=True)
    print(f"Snapshot {spec['monorepoCommit']}, {len(inventory['packages'])} Rust modules", flush=True)


def check_build(targets, offline):
    check_inputs()
    native = verify.native_target()
    with tempfile.TemporaryDirectory() as work:
        staging = Path(work)
        verify.compile_verifier(staging, offline)
        out = staging / "build"
        verify.build.build(SOURCE, out, targets, offline)
        verify.build.verify_checksums(out)
        info = json.loads((out / "BUILD.json").read_bytes())
        require(info["targets"] == list(targets), "incomplete target matrix")
        if native.replace("-", "/") in targets:
            subprocess.run([sys.executable, "-B", ROOT / "ci/smoke.py", out / f"workcore-{native}"],
                           check=True, timeout=120)
        print((out / "SHA256SUMS").read_text(encoding="ascii"))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--target", action="append", choices=verify.build.TARGETS)
    parser.add_argument("--offline", action="store_true")
    args = parser.parse_args()
    check_build(args.target or verify.build.TARGETS, args.offline)
