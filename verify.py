#!/usr/bin/env python3
"""Authenticate a Breans release before running an installer or writing outside a new directory."""
import argparse
import gzip
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import platform
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile

sys.dont_write_bytecode = True
ROOT = Path(__file__).resolve().parent
SOURCE = ROOT / "source"
TRUST = ROOT / "trust/release-keys.json"


def module(name, file):
    spec = importlib.util.spec_from_file_location(name, file)
    obj = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(obj)
    return obj


build = module("source_build", SOURCE / "build.py")
packer = module("release_packer", SOURCE / "release/pack-release.py")
MAX_PAYLOAD = 256 * 1024 * 1024
MAX_BUNDLE = 512 * 1024 * 1024


def compile_verifier(work, offline=False):
    """Build only verification code. The trust list is never supplied by a download."""
    build.verify_checksums(SOURCE)
    tool = work / "verify-manifest"
    directory = work / "client"
    shutil.copytree(SOURCE / "client", directory)
    shutil.copytree(ROOT / "ci/verify", directory / "cmd/verify")
    subprocess.run(["go", "build", "-mod=readonly", "-trimpath", "-buildvcs=false",
                    "-o", tool, "./cmd/verify"], cwd=directory,
                   env=build.go_environment(offline), check=True)
    return tool


def identity(release, serial):
    if not re.fullmatch(r"[a-f0-9]{12}", release) or not 1 <= serial < 2**64:
        raise ValueError("expected a 12-digit commit prefix and a positive release serial")


def native_target():
    os_name = platform.system().lower()
    arch = platform.machine().lower()
    # Match the installer when the terminal or Python runs under Rosetta.
    if os_name == "darwin" and arch in ("x86_64", "amd64"):
        try:
            result = subprocess.run(["/usr/sbin/sysctl", "-n", "hw.optional.arm64"],
                                    capture_output=True, timeout=5, check=False)
        except (OSError, subprocess.TimeoutExpired):
            pass
        else:
            if result.returncode == 0 and result.stdout.strip() == b"1":
                arch = "arm64"
    target = os_name + "-" + {"x86_64": "amd64", "aarch64": "arm64"}.get(arch, arch)
    if target not in packer.TARGETS:
        raise ValueError("unsupported machine, specify --target for cross-verification")
    return target


def member_limit(name):
    if name == "release.json":
        return 65536
    if name == "release.json.sig":
        return 128
    if re.fullmatch(r"keys/[1-9][0-9]{0,4}\.json(?:\.sig)?", name):
        return 128 if name.endswith(".sig") else 4096
    if name in packer.SHARED or packer.METADATA.fullmatch(name) or packer.PROGRAM.fullmatch(name):
        return MAX_PAYLOAD
    raise ValueError(f"unrecognized member {name!r}")


def exact_read(stream, size):
    data = stream.read(size)
    if len(data) != size:
        raise ValueError("truncated archive")
    return data


def unpack_private(archive, directory):
    # The publisher writes only short, plain regular files. Reject links, extension
    # headers, duplicate names, alternate spellings and non-zero tar trailers.
    seen = {}
    total = 0
    with packer.read_file(archive) as source, gzip.GzipFile(fileobj=source) as stream:
        while True:
            header = exact_read(stream, 512)
            if header == bytes(512):
                rest = stream.read(10241)
                if len(rest) < 512 or len(rest) > 10240 or len(rest) % 512 or any(rest):
                    raise ValueError("invalid archive trailer")
                return seen
            item = tarfile.TarInfo.frombuf(header, encoding="ascii", errors="strict")
            name = item.name
            total += item.size
            limit = member_limit(name)
            if (item.type != tarfile.REGTYPE or item.linkname or item.mode != 0o644
                    or name in seen or len(seen) >= 80 or not 0 < item.size <= limit
                    or total > MAX_BUNDLE):
                raise ValueError("invalid archive member or size")
            path = directory / name
            path.parent.mkdir(exist_ok=True)
            digest = hashlib.sha256()
            remaining = item.size
            with path.open("xb") as dest:
                while remaining:
                    data = exact_read(stream, min(remaining, 1024 * 1024))
                    digest.update(data)
                    dest.write(data)
                    remaining -= len(data)
            if any(exact_read(stream, -item.size % 512)):
                raise ValueError("invalid member padding")
            seen[name] = (digest.hexdigest(), item.size)


def verify_bundle(archive, target, tool, release, serial, destination=None, trust=TRUST):
    identity(release, serial)
    if target not in packer.TARGETS:
        raise ValueError("invalid target")
    parent = destination.parent if destination else None
    with tempfile.TemporaryDirectory(dir=parent) as tmp:
        private = Path(tmp).resolve()
        feed, checked = private / "payload", private / "metadata"
        feed.mkdir()
        checked.mkdir()
        seen = unpack_private(archive, feed)
        receipt = packer.verified_records(feed, checked, tool, trust, release, serial)
        signed = json.loads((checked / "release.json").read_bytes())
        payload = packer.selected_files(signed, target, complete=True)
        for path in checked.rglob("*"):
            if path.is_file():
                del seen[path.relative_to(checked).as_posix()]
        if seen != payload:
            raise ValueError("archive contents do not match the signed platform manifest")
        if destination:
            packer.publish_directory(feed, destination)
        return receipt


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("archive", type=Path)
    parser.add_argument("--target", choices=packer.TARGETS, help="default: this computer")
    parser.add_argument("--release", required=True, help="expected Breans build label")
    parser.add_argument("--serial", type=int, required=True, help="expected Breans release number")
    parser.add_argument("--extract", type=Path, help="create a NEW folder only after authentication")
    parser.add_argument("--offline", action="store_true", help="use a populated Go module cache")
    parser.add_argument("--trust", type=Path, default=TRUST, help="independently obtained public key list")
    args = parser.parse_args()
    target = args.target or native_target()
    identity(args.release, args.serial)
    if args.extract and os.path.lexists(args.extract):
        raise ValueError("choose a new output directory")
    with tempfile.TemporaryDirectory() as work:
        tool = compile_verifier(Path(work), args.offline)
        receipt = verify_bundle(args.archive, target, tool, args.release, args.serial,
                                args.extract, args.trust)
    print(f"Verified {target} {receipt['release']} serial {receipt['serial']}")
    print(f"Signed manifest SHA-256 {receipt['manifestSha256']}")


if __name__ == "__main__":
    try:
        main()
    except (OSError, EOFError, ValueError, tarfile.TarError, subprocess.CalledProcessError) as error:
        sys.exit(f"Verification failed: {error}")
