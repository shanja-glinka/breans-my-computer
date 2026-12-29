#!/usr/bin/env python3
"""Build the four programs of Breans — My Computer from this source tree. No keys, accounts or Breans server are needed."""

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


ROOT = Path(__file__).resolve().parent
SPEECH_MODULE = "github.com/shanja-glinka/breans-speech"
COMMANDS = ("hostpair", "hostworker", "workcore", "speech")
TARGETS = ("darwin/arm64", "darwin/amd64", "linux/amd64", "linux/arm64")
CHECKSUMS = "SHA256SUMS"


def command_package(command):
    return SPEECH_MODULE + "/cmd/breans-speech" if command == "speech" else "./cmd/" + command


def speech_version(offline):
    value = subprocess.check_output(
        ["go", "list", "-mod=readonly", "-m", "-f", "{{.Version}}", SPEECH_MODULE],
        cwd=ROOT, env=go_environment(offline), text=True,
    ).strip()
    if not value:
        raise ValueError("missing speech module version")
    return value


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


def write_checksums(root):
    entries = [f"{sha256(path)}  {path.name}\n" for path in sorted(root.iterdir())]
    (root / CHECKSUMS).write_text("".join(entries), encoding="utf-8")


def verify_checksums(root):
    actual = {path.name: path for path in root.iterdir()}
    for entry in actual.pop(CHECKSUMS).read_text(encoding="utf-8").splitlines():
        digest, _, name = entry.partition("  ")
        path = actual.pop(name, None)
        if path is None or sha256(path) != digest:
            raise ValueError(f"missing, repeated or changed file: {name}")
    if actual:
        raise ValueError(f"unlisted file: {min(actual)}")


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


def go_version(offline):
    """The release uses exactly the Go version of go.mod, so a local build does too."""
    wanted = "go" + re.search(r"^go (\S+)$", (ROOT / "go.mod").read_text(encoding="utf-8"), re.MULTILINE).group(1)
    found = subprocess.check_output(["go", "version"], cwd=ROOT, env=go_environment(offline), text=True).split()[2]
    if found != wanted:
        raise ValueError(f"go.mod asks for {wanted}; found {found}")
    return found


def source_commit():
    """The commit of this checkout and whether files differ from it. An unpacked archive has no commit."""
    if not (ROOT / ".git").exists():
        return None, None
    try:
        commit = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=ROOT, text=True).strip()
        changed = bool(subprocess.check_output(["git", "status", "--porcelain"], cwd=ROOT))
    except (OSError, subprocess.CalledProcessError):
        return None, None
    return commit, changed


def build(destination, targets, offline):
    version = go_version(offline)
    speech = speech_version(offline)
    commit, changed = source_commit()
    label = "dev-source" + (f"-{commit[:12]}" if commit else "")
    with output_directory(destination) as out:
        for target in targets:
            for command in COMMANDS:
                name = command + "-" + target.replace("/", "-")
                version_flag = f"main.version={speech}" if command == "speech" else f"main.buildRelease={label}"
                subprocess.run(
                    ["go", "build", "-p", "2", "-mod=readonly", "-buildvcs=false", "-trimpath",
                     "-ldflags", f"-w -X {version_flag}", "-o", str(out / name), command_package(command)],
                    cwd=ROOT, env=go_environment(offline, target), check=True,
                )
        subprocess.run(
            [sys.executable, "-B", str(ROOT / "guide/render-workcore-guide.py"), str(ROOT / "guide/WORKCORE.md"),
             str(ROOT / "guide/operations.json"), str(out / "WORKCORE.md")],
            check=True,
        )
        write_json(out / "BUILD.json", {
            "format": 2,
            "kind": "local-source-build",
            "commit": commit,
            "changed": changed,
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
    parser.add_argument("output", type=Path, help="new directory for the programs and the WorkCore guide")
    parser.add_argument("--target", action="append", choices=TARGETS, help="target to build (repeatable, default: all)")
    parser.add_argument("--offline", action="store_true", help="use cached Go modules only")
    args = parser.parse_args()
    try:
        build(args.output.resolve(), tuple(dict.fromkeys(args.target or TARGETS)), args.offline)
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        parser.exit(1, f"build: {error}\n")


if __name__ == "__main__":
    main()
