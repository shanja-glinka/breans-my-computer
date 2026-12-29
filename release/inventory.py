#!/usr/bin/env python3
"""Describe the third-party Go modules and embedded assets of the programs and keep their notices.

    python3 release/inventory.py            # after a change of go.mod: writes SBOM.cdx.json, UPSTREAM-NOTICES.json, third-party/
    python3 release/inventory.py --check    # fails when they name other modules than the programs are built from
"""

import argparse
import base64
import hashlib
import json
from pathlib import Path
import re
import shutil
import stat
import subprocess
import sys
from urllib.parse import quote
import zipfile

sys.dont_write_bytecode = True
ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
from build import COMMANDS, TARGETS, command_package, go_environment, sha256, write_json  # noqa: E402


SCHEMA = "https://cyclonedx.org/schema/bom-1.6.schema.json"
NOTICE_NAME = re.compile(r"(?:LICEN[CS]E(?:-APACHE|-MIT)?|COPYING(?:\.LESSER)?|COPYRIGHT|NOTICE|UNLICENSE)(?:\.(?:md|txt|rst))?", re.IGNORECASE)
MAX_NOTICE_BYTES = 1024 * 1024
OWN_MODULE = "github.com/shanja-glinka/agent-threads/services/main"
ASSETS = ROOT / "adapters/videoengine/assets"


def load_json_stream(output):
    decoder = json.JSONDecoder()
    space = re.compile(r"\s*")
    index = 0
    while (index := space.match(output, index).end()) < len(output):
        item, index = decoder.raw_decode(output, index)
        yield item


def used_modules(offline):
    """The third-party modules of the four programs: name -> version, checksums and the targets that link it."""
    modules = {}
    for target in TARGETS:
        listing = subprocess.check_output(
            ["go", "list", "-mod=readonly", "-deps", "-f", "{{with .Module}}{{.Path}} {{.Version}}{{end}}",
             *(command_package(command) for command in COMMANDS)],
            cwd=ROOT, env=go_environment(offline, target), text=True,
        )
        for name, version in {tuple(line.split(" ")) for line in listing.splitlines() if line}:
            if name != OWN_MODULE and not name.startswith(OWN_MODULE + "/"):
                modules.setdefault(name, {"version": version, "targets": []})["targets"].append(target)
    sums = {}
    for line in (ROOT / "go.sum").read_text(encoding="utf-8").splitlines():
        name, version, digest = line.split(" ")
        sums[name, version] = digest
    for name, data in modules.items():
        data["zipSum"], data["goModSum"] = sums[name, data["version"]], sums[name, data["version"] + "/go.mod"]
    return modules


def cached_downloads(modules):
    # go list has already loaded the selected modules, so the archives are in the cache.
    env = go_environment(True)
    cache = Path(subprocess.check_output(["go", "env", "GOMODCACHE"], cwd=ROOT, env=env, text=True).strip()).resolve()
    result = subprocess.run(
        ["go", "mod", "download", "-json", *(f"{name}@{data['version']}" for name, data in modules.items())],
        cwd=ROOT, env=env, capture_output=True, text=True,
    )
    downloads = {(entry["Path"], entry["Version"]): entry for entry in load_json_stream(result.stdout)}
    return cache, downloads


def archive_notices(archive_path, prefix, expected_sum):
    notices = {}
    with zipfile.ZipFile(archive_path) as archive:
        ordered = sorted(archive.infolist(), key=lambda item: item.filename)
        summary = hashlib.sha256()
        seen = set()
        for entry in ordered:
            if not entry.filename.startswith(prefix) or "\n" in entry.filename or entry.filename in seen:
                raise ValueError(f"unexpected module archive member: {prefix}")
            seen.add(entry.filename)
            with archive.open(entry) as stream:
                digest = hashlib.sha256()
                for chunk in iter(lambda: stream.read(1024 * 1024), b""):
                    digest.update(chunk)
            # This is Go's documented h1 directory hash over raw ZIP member
            # names and their SHA-256 values, not the hash of compressed bytes.
            summary.update(f"{digest.hexdigest()}  {entry.filename}\n".encode("utf-8"))
            name = entry.filename.removeprefix(prefix)
            if NOTICE_NAME.fullmatch(name) and not stat.S_ISLNK(entry.external_attr >> 16) and entry.file_size <= MAX_NOTICE_BYTES:
                text = archive.read(entry)
                if text.strip() and b"\x00" not in text:
                    notices[name] = text
        actual = "h1:" + base64.b64encode(summary.digest()).decode("ascii")
        if actual != expected_sum:
            raise ValueError(f"cached archive does not match the Go module checksum: {prefix}")
    return notices


def module_notices(modules):
    """Copy the notices of every module to third-party/go/<module>/, so one update changes only the folders of its modules."""
    cache, downloads = cached_downloads(modules)
    shutil.rmtree(ROOT / "third-party", ignore_errors=True)
    records = {}
    for name, data in sorted(modules.items()):
        record = {"version": data["version"], "status": "archive-unavailable", "files": []}
        records[name] = record
        metadata = downloads.get((name, data["version"]), {})
        if metadata.get("Error") or not metadata.get("Zip"):
            continue
        archive_path = Path(metadata["Zip"])
        if archive_path.is_symlink() or cache not in archive_path.resolve().parents or not archive_path.is_file():
            raise ValueError(f"invalid cached archive path for {name}")
        if metadata.get("Sum") != data["zipSum"] or metadata.get("GoModSum") != data["goModSum"]:
            raise ValueError(f"cached metadata does not match checksums for {name}")
        texts = archive_notices(archive_path, f"{name}@{data['version']}/", data["zipSum"])
        record["status"] = "copied" if texts else "no-recognized-root-notice"
        for filename, content in texts.items():
            target = ROOT / "third-party/go" / name / filename
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(content)
            record["files"].append({"path": target.relative_to(ROOT).as_posix(), "sha256": sha256(target)})
    return records


def embedded_assets():
    return [ASSETS / "resvg.wasm", *sorted((*ASSETS.glob("fonts/*.ttf"), *ASSETS.glob("fonts/*.otf")))]


def asset_notices(asset):
    names = [ASSETS / "NOTICE.md"]
    if asset.name.startswith("DejaVu"):
        names.append(ASSETS / "fonts/LICENSE-DejaVu.txt")
    if asset.name.startswith("texgyreschola-"):
        names.append(ASSETS / "fonts/LICENSE-TeXGyre.txt")
    return [{"path": path.relative_to(ROOT).as_posix(), "sha256": sha256(path)} for path in names]


def properties(**values):
    return [{"name": "breans:" + name, "value": value} for name, value in values.items()]


def write(offline):
    modules = used_modules(offline)
    upstream = module_notices(modules)
    assets = embedded_assets()
    write_json(ROOT / "UPSTREAM-NOTICES.json", {
        "format": 2, "goModules": upstream,
        "embeddedAssets": {asset.relative_to(ROOT).as_posix(): asset_notices(asset) for asset in assets},
    })
    components = []
    for name, data in sorted(modules.items()):
        version = data["version"]
        purl = f"pkg:golang/{quote(name, safe='/')}@{quote(version, safe='')}"
        components.append({
            "type": "library", "bom-ref": purl, "name": name, "version": version, "purl": purl,
            "properties": properties(go_zip_sum=data["zipSum"], go_mod_sum=data["goModSum"],
                                     build_targets=",".join(data["targets"]), notice_status=upstream[name]["status"]),
        })
    for asset in assets:
        path = asset.relative_to(ROOT).as_posix()
        components.append({"type": "file", "bom-ref": path, "name": path,
                           "hashes": [{"alg": "SHA-256", "content": sha256(asset)}],
                           "properties": properties(notice_inventory="UPSTREAM-NOTICES.json")})
    write_json(ROOT / "SBOM.cdx.json", {
        "$schema": SCHEMA, "bomFormat": "CycloneDX", "specVersion": "1.6", "version": 1,
        "metadata": {
            "component": {"type": "application", "name": "Breans My Computer"},
            "properties": properties(scope="selected Go modules and embedded third-party video assets"),
        },
        "components": components,
        "compositions": [{"aggregate": "incomplete"}],
    })
    print(f"{len(modules)} modules, {len(assets)} embedded assets")


def check(offline):
    modules = used_modules(offline)
    recorded = {}
    for component in json.loads((ROOT / "SBOM.cdx.json").read_bytes())["components"]:
        values = {item["name"]: item["value"] for item in component["properties"]}
        recorded[component["name"]] = (component.get("version"), values.get("breans:build_targets"),
                                       component.get("hashes", [{}])[0].get("content"))
    wanted = {name: (data["version"], ",".join(data["targets"]), None) for name, data in modules.items()}
    wanted.update({asset.relative_to(ROOT).as_posix(): (None, None, sha256(asset)) for asset in embedded_assets()})
    if recorded != wanted:
        names = sorted(name for name in recorded.keys() | wanted.keys() if recorded.get(name) != wanted.get(name))
        raise ValueError("run python3 release/inventory.py: the inventory is out of date for " + ", ".join(names))
    notices = json.loads((ROOT / "UPSTREAM-NOTICES.json").read_bytes())
    records = [record for module in notices["goModules"].values() for record in module["files"]]
    records += [record for files in notices["embeddedAssets"].values() for record in files]
    for record in records:
        if sha256(ROOT / record["path"]) != record["sha256"]:
            raise ValueError(f"changed notice {record['path']}")
    return len(modules)


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--check", action="store_true", help="compare the files with the modules of the programs")
    parser.add_argument("--offline", action="store_true", help="use cached Go modules only")
    args = parser.parse_args()
    try:
        if args.check:
            print(f"{check(args.offline)} modules, inventory current")
        else:
            write(args.offline)
    except (OSError, ValueError, KeyError, subprocess.CalledProcessError) as error:
        parser.exit(1, f"inventory: {error}\n")


if __name__ == "__main__":
    main()
