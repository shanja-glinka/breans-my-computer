#!/usr/bin/env python3
"""Build the three portable Breans programs from a local source snapshot."""

import argparse
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import shutil
import subprocess
import sys
import tempfile
from contextlib import contextmanager


COMMANDS = ("hostpair", "hostworker", "workcore")
TARGETS = ("darwin/arm64", "darwin/amd64", "linux/amd64", "linux/arm64")
SOURCE_MANIFEST = "SHA256SUMS"
RELEASE_SOURCE_MANIFEST = "RELEASE-SOURCE.json"
GIT_OBJECT_ID = re.compile(r"(?:[a-f0-9]{40}|[a-f0-9]{64})")


def go_environment(offline, target=None):
    # The proxy serves public modules. Disable direct VCS access, netrc,
    # local go.work files, per-user Go settings and inherited build flags.
    env = {
        name: os.environ[name]
        for name in ("PATH", "HOME", "TMPDIR", "GOCACHE", "GOMODCACHE")
        if name in os.environ
    }
    env.update(
        GOENV="off",
        GOWORK="off",
        GOTOOLCHAIN="local",
        GOPROXY="off" if offline else "https://proxy.golang.org",
        GOSUMDB="sum.golang.org",
        GOAUTH="off",
        GOVCS="*:off",
        CGO_ENABLED="0",
    )
    if target:
        env["GOOS"], env["GOARCH"] = target.split("/")
    return env


def sha256(path):
    with path.open("rb") as stream:
        digest = hashlib.sha256()
        for chunk in iter(lambda: stream.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def write_json(path, data):
    path.write_text(json.dumps(data, ensure_ascii=False, indent=2, sort_keys=True) + "\n", encoding="utf-8")


def relative_path(value):
    path = PurePosixPath(value)
    if (
        not path.parts
        or any(not re.fullmatch(r"[A-Za-z0-9_][A-Za-z0-9_.-]*", part) for part in path.parts)
        or path.as_posix() != value
    ):
        raise ValueError(f"unsafe file path: {value!r}")
    return path


def snapshot_files(root):
    for directory, children, files in os.walk(root):
        for name in children + files:
            child = Path(directory) / name
            if child.is_symlink() or not (child.is_file() or child.is_dir()):
                raise ValueError(f"unexpected file type: {child}")
        yield from (Path(directory) / name for name in files)


def write_checksums(root):
    entries = [f"{sha256(path)}  {path.relative_to(root).as_posix()}\n" for path in sorted(snapshot_files(root))]
    (root / SOURCE_MANIFEST).write_text("".join(entries), encoding="utf-8")


def verify_checksums(root):
    actual = {path.relative_to(root).as_posix(): path for path in snapshot_files(root)}
    sums = actual.pop(SOURCE_MANIFEST, None)
    if sums is None:
        raise ValueError(f"missing {SOURCE_MANIFEST}")
    for entry in sums.read_text(encoding="utf-8").splitlines():
        digest, separator, name = entry.partition("  ")
        relative_path(name)
        if not separator or not re.fullmatch(r"[a-f0-9]{64}", digest):
            raise ValueError(f"invalid entry in {SOURCE_MANIFEST}")
        path = actual.pop(name, None)
        if path is None or sha256(path) != digest:
            raise ValueError(f"missing, repeated or changed snapshot file: {name}")
    if actual:
        raise ValueError(f"unlisted snapshot file: {min(actual)}")


@contextmanager
def output_directory(destination):
    if destination.exists() or destination.is_symlink():
        raise ValueError(f"output already exists: {destination}")
    destination.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix=".breans-source-", dir=destination.parent) as temp:
        result = Path(temp) / "result"
        result.mkdir()
        yield result
        destination.mkdir()
        try:
            for path in result.iterdir():
                path.rename(destination / path.name)
        except OSError:
            shutil.rmtree(destination)
            raise


def go_version(directory, offline):
    version = subprocess.check_output(["go", "version"], cwd=directory, env=go_environment(offline), text=True)
    return version.split()[2]


def build_identity(source):
    tree = source.get("monorepoTree", "")
    if not GIT_OBJECT_ID.fullmatch(tree):
        raise ValueError("invalid monorepo tree in SOURCE.json")
    identity = {"monorepoTree": tree}
    commit = source.get("monorepoCommit")
    if source.get("kind") == "developer-tree-trial" and "monorepoCommit" not in source:
        return identity, f"dev-tree-{tree[:12]}"
    if source.get("kind") not in {"developer-trial", "clean-monorepo-snapshot"} or not GIT_OBJECT_ID.fullmatch(commit or ""):
        raise ValueError("invalid monorepo commit or snapshot kind in SOURCE.json")
    return {**identity, "monorepoCommit": commit}, f"dev-source-{commit[:12]}"


def build(root, destination, targets, offline):
    if destination == root or root in destination.parents:
        raise ValueError("choose an output directory outside the source snapshot")
    verify_checksums(root)
    source = json.loads((root / "SOURCE.json").read_text(encoding="utf-8"))
    module = root / "client"
    version = go_version(module, offline)
    if version != source["goVersion"]:
        raise ValueError(f"snapshot used {source['goVersion']}; found {version}")
    identity, label = build_identity(source)
    with output_directory(destination) as out:
        for target in targets:
            for command in COMMANDS:
                name = command + "-" + target.replace("/", "-")
                subprocess.run(
                    ["go", "build", "-p", "2", "-mod=readonly", "-buildvcs=false", "-trimpath",
                     "-ldflags", f"-w -X main.buildRelease={label}", "-o", str(out / name), "./cmd/" + command],
                    cwd=module, env=go_environment(offline, target), check=True,
                )
        subprocess.run(
            [sys.executable, str(root / "guide/render-workcore-guide.py"), str(root / "guide/WORKCORE.md"),
             str(root / "guide/operations.json"), str(out / "WORKCORE.md")],
            check=True,
        )
        write_json(out / "BUILD.json", {
            "format": 1,
            "kind": "local-source-build",
            **identity,
            "sourceKind": source["kind"],
            "snapshotSha256": sha256(root / SOURCE_MANIFEST),
            "releaseSourceSha256": sha256(root / RELEASE_SOURCE_MANIFEST),
            "goVersion": version,
            "label": label,
            "targets": list(targets),
            "files": {
                path.name: {"sha256": sha256(path), "size": path.stat().st_size}
                for path in sorted(out.iterdir())
            },
        })
        write_checksums(out)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("output", type=Path, help="new directory for binaries and built WorkCore guide")
    parser.add_argument("--target", action="append", choices=TARGETS, help="target to build (repeatable, default: all)")
    parser.add_argument("--offline", action="store_true", help="use cached Go modules only")
    args = parser.parse_args()
    try:
        build(Path(__file__).resolve().parent, args.output.resolve(), tuple(dict.fromkeys(args.target or TARGETS)), args.offline)
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        parser.exit(1, f"build: {error}\n")


if __name__ == "__main__":
    main()
