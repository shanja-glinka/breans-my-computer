#!/usr/bin/env python3
"""Exercise the actual signed program on each native runner before publishing."""
import argparse
from pathlib import Path
import re
import subprocess
import sys
import tempfile

sys.dont_write_bytecode = True
import publish
import verify


def check(stage, serial, expected):
    if not re.fullmatch(r"[a-f0-9]{40}", stage):
        raise ValueError("expected the full commit of the signed server deployment")
    target = verify.native_target()
    if expected.replace("/", "-") != target:
        raise ValueError(f"runner {target} cannot certify {expected}")
    release = stage[:12]
    with tempfile.TemporaryDirectory() as name:
        work = Path(name)
        tool = verify.compile_verifier(work)
        feed, receipt = publish.signed_feed(work, tool, release, serial, target)
        archive = work / "download.tar.gz"
        digest = verify.packer.pack(feed, target, archive, verified=work / "checked")
        installed = work / "verified"
        result = verify.verify_bundle(archive, target, tool, release, serial, installed)
        if result != receipt:
            raise ValueError("signature receipt changed")
        executable, = installed.glob(f"workcore-{target}-*")
        executable.chmod(0o700)
        subprocess.run([sys.executable, "-B", verify.ROOT / "ci/smoke.py", executable],
                       check=True, timeout=120)
        print(f"Signed {release}, serial {serial}, tested {target}, archive SHA-256 {digest['sha256']}")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--target", required=True)
    parser.add_argument("--stage", required=True)
    parser.add_argument("--serial", type=int, required=True)
    args = parser.parse_args()
    check(args.stage, args.serial, args.target)
