#!/usr/bin/env python3
"""Check the inventories and scripts, build the selected targets and exercise the native binary."""
import argparse
import json
from pathlib import Path
import subprocess
import sys
import tempfile

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import verify

ROOT = verify.ROOT
inventory = verify.module("inventory", ROOT / "release/inventory.py")
wasm_notices = verify.module("wasm_notices", ROOT / "release/wasm_notices.py")


def check_inputs(offline):
    for name in verify.packer.SHARED:
        subprocess.run(["sh", "-n", ROOT / "release" / name], check=True)
    subprocess.run(["bash", "-n", ROOT / "release/build.sh"], check=True)
    print(f"{inventory.check(offline)} Go modules, {wasm_notices.check()} Rust crates", flush=True)


def check_build(targets, offline):
    check_inputs(offline)
    native = verify.native_target()
    with tempfile.TemporaryDirectory() as work:
        staging = Path(work)
        verify.compile_verifier(staging, offline)
        out = staging / "build"
        verify.build.build(out, targets, offline)
        verify.build.verify_checksums(out)
        info = json.loads((out / "BUILD.json").read_bytes())
        if info["targets"] != list(targets):
            raise ValueError("incomplete target matrix")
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
