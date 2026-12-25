#!/usr/bin/env python3
"""Collect the notices of every crate that is compiled into resvg.wasm.

    python3 release/wasm_notices.py    # after a change of Cargo.lock: writes wasm/ anew from the crates.io archives
"""

import argparse
import hashlib
import io
import json
from pathlib import Path
import re
import shutil
import sys
import tarfile
import tempfile
import tomllib
from urllib.request import urlopen

sys.dont_write_bytecode = True
ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
from build import relative_path, write_json  # noqa: E402


SOURCE_DIR = "adapters/videoengine/resvgwasm"
SOURCE_FILES = ("Cargo.lock", "Cargo.toml", "build.sh", "src/lib.rs")
CRATES_IO = "registry+https://github.com/rust-lang/crates.io-index"
LOCAL_PACKAGE = ("breans-resvg", "0.1.0")
NOTICE_NAME = re.compile(
    r"(?:LICEN[CS]ES?|UNLICENSE|COPYING|NOTICE|COPYRIGHT|AUTHORS|CONTRIBUTORS)"
    r"(?:[-._][A-Za-z0-9._-]+)?", re.IGNORECASE,
)
NESTED_NOTICES = {
    "fontdb": ("tests/fonts/LICENSE.txt",),
    "rustybuzz": ("scripts/ms-use/COPYING",),
    "ttf-parser": ("tests/fonts/colr_1_LICENSE",),
}
ZUNE_REPO = "https://raw.githubusercontent.com/etemesi254/zune-image"
# Each revision must also be present in the checksum-verified crate's VCS metadata.
ZUNE_REVISIONS = {
    ("zune-core", "0.4.12"): "f8fbb123d5ed04441e8324a555bfcda0cb1bd28f",
    ("zune-jpeg", "0.4.21"): "fa2c767a01d7d9373911d0bf63e0588553d67e0e",
}
ZUNE_NOTICES = {
    "LICENSE-ZLIB": "7fa429541e55b1509909e058f2d21a37467e4958ec713b357f6e0cf9dc4ee352",
    "LICENSE.md": "c6dff146a9f31848ac296faa5a08a4253caf2c384c86f906dc99e7fc0a39cc8c",
}
SPDX_REVISION = "v3.25.0"
SPDX_REFERENCES = {
    "Apache-2.0.txt": "074e6e32c86a4c0ef8b3ed25b721ca23aca83df277cd88106ef7177c354615ff",
    "MIT.txt": "b85dcd3e453d05982552c52b5fc9e0bdd6d23c6f8e844b984a88af32570b0cc0",
}
SHA256 = re.compile(r"[0-9a-f]{64}")


def source_files():
    """The locked build inputs of the rasterizer, in the source tree of the program."""
    return {f"{SOURCE_DIR}/{filename}": (ROOT / SOURCE_DIR / filename).read_bytes() for filename in SOURCE_FILES}


def locked_crates(lock):
    seen = set()
    local_packages = set()
    crates = []
    for package in tomllib.loads(lock.decode())["package"]:
        name, version = package["name"], package["version"]
        if not re.fullmatch(r"[A-Za-z0-9_-]+", name) or not re.fullmatch(
            r"[0-9]+\.[0-9]+\.[0-9]+(?:-[A-Za-z0-9.-]+)?", version
        ):
            raise ValueError(f"unrecognized Cargo package identifier: {name!r} {version!r}")
        if (name, version) in seen:
            raise ValueError(f"duplicate Cargo package: {name} {version}")
        seen.add((name, version))
        if "source" not in package and "checksum" not in package:
            local_packages.add((name, version))
            continue
        checksum = package.get("checksum", "")
        if package.get("source") != CRATES_IO or not SHA256.fullmatch(checksum):
            raise ValueError(f"unrecognized source or checksum for {name} {version}")
        crates.append((name, version, checksum))
    if local_packages != {LOCAL_PACKAGE} or not crates:
        raise ValueError("expected only the Breans SVG rasterizer as a local Cargo package")
    return sorted(crates)


def verified_bytes(data, expected, source):
    if hashlib.sha256(data).hexdigest() != expected:
        raise ValueError(f"SHA-256 mismatch for {source}")
    return data


def fetcher(local_archives):
    def fetch(url, filename, checksum):
        if local_archives is None:
            with urlopen(url, timeout=30) as response:
                data = response.read()
        else:
            data = (local_archives / filename).read_bytes()
        return verified_bytes(data, checksum, url)
    return fetch


def archive_files(archive, package):
    files = {}
    prefix = package + "/"
    for member in archive:
        if member.isdir() and member.name == package:
            continue
        if not member.name.startswith(prefix):
            raise ValueError(f"invalid archive root for {package}")
        path = member.name[len(prefix):]
        if path in files:
            raise ValueError(f"duplicate archive path for {package}: {path}")
        files[path] = member
    return files


def archive_bytes(archive, member):
    if not member.isfile():
        raise ValueError(f"expected regular file in crate archive: {member.name}")
    with archive.extractfile(member) as stream:
        return stream.read()


def write_notice(root, path, data, **origin):
    destination = root / relative_path(path)
    destination.parent.mkdir(parents=True, exist_ok=True)
    destination.write_bytes(data)
    return {"path": path, "sha256": hashlib.sha256(data).hexdigest(), **origin}


def workspace_notices(root, fetch, name, version, archive, files):
    revision = ZUNE_REVISIONS[(name, version)]
    workspace_path = "crates/" + name
    vcs = json.loads(archive_bytes(archive, files[".cargo_vcs_info.json"]))
    if vcs != {"git": {"sha1": revision}, "path_in_vcs": workspace_path}:
        raise ValueError(f"unexpected workspace provenance for {name} {version}")
    return [
        write_notice(
            root, f"notices/{name}-{version}/workspace/{path}",
            fetch(f"{ZUNE_REPO}/{revision}/{path}", f"{revision}-{path}", checksum),
            workspaceCommit=revision,
            workspacePackage=workspace_path,
            workspacePath=path,
            url=f"{ZUNE_REPO}/{revision}/{path}",
        )
        for path, checksum in sorted(ZUNE_NOTICES.items())
    ]


def crate_notices(root, fetch, name, version, checksum):
    package = f"{name}-{version}"
    url = f"https://static.crates.io/crates/{name}/{package}.crate"
    data = fetch(url, package + ".crate", checksum)
    with tarfile.open(fileobj=io.BytesIO(data), mode="r:gz") as archive:
        files = archive_files(archive, package)
        manifest = tomllib.loads(archive_bytes(archive, files["Cargo.toml"]).decode())["package"]
        if (manifest["name"], manifest["version"]) != (name, version):
            raise ValueError(f"crate manifest identity mismatch for {package}")
        expressions = {"license": manifest.get("license"), "licenseFile": manifest.get("license-file")}
        if not any(expressions.values()):
            raise ValueError(f"missing Cargo license metadata for {package}")
        selected = {path for path in files if NOTICE_NAME.fullmatch(path)}
        if expressions["licenseFile"]:
            selected.add(relative_path(expressions["licenseFile"]).as_posix())
        workspace = []
        if (name, version) in ZUNE_REVISIONS:
            workspace = workspace_notices(root, fetch, name, version, archive, files)
        if not selected and not workspace:
            raise ValueError(f"missing notices for {package}")
        selected.update(path for path in NESTED_NOTICES.get(name, ()) if path in files)
        notices = [
            write_notice(root, f"notices/{package}/{path}", archive_bytes(archive, files[path]), cratePath=path)
            for path in sorted(selected)
        ]
    return {
        "name": name, "version": version, **expressions,
        "archive": {"url": url, "sha256": checksum},
        "notices": notices + workspace,
        "referenceTexts": [f"notices/references/{path}" for path in sorted(SPDX_REFERENCES)] if workspace else [],
    }


def reference_notices(root, fetch):
    references = []
    for name, checksum in sorted(SPDX_REFERENCES.items()):
        url = f"https://raw.githubusercontent.com/spdx/license-list-data/{SPDX_REVISION}/text/{name}"
        data = fetch(url, f"spdx-{SPDX_REVISION}-{name}", checksum)
        references.append(write_notice(root, f"notices/references/{name}", data, url=url))
    return references


README = """# Third-party notices of the SVG rasterizer

The program embeds `resvg.wasm`. The Rust wrapper and its locked build inputs
are in [`adapters/videoengine/resvgwasm`](../adapters/videoengine/resvgwasm).
`INVENTORY.json` records SHA-256 digests of these files, every registry package
in the lockfile and each copied notice.

The committed file was built with Rust 1.100.1, the `wasm32-wasip1` target and
SIMD. To rebuild it for comparison, install that toolchain and run:

```sh
rustup target add --toolchain 1.100.1 wasm32-wasip1
cd adapters/videoengine/resvgwasm
RUSTFLAGS="-C target-feature=+simd128" cargo +1.100.1 build --locked --release --target wasm32-wasip1
shasum -a 256 target/wasm32-wasip1/release/breans_resvg.wasm ../assets/resvg.wasm
```

Each package's Cargo license declaration is recorded verbatim. License,
copyright and attribution files from its crates.io release archive are
copied verbatim after checking the archive against the lockfile checksum.
The zune-core and zune-jpeg source archives identify ecosystem revisions
whose workspace notices are copied separately. The SPDX reference texts
accompany the upstream attribution, which includes the original copyright
notice. License declarations and notices can also cover files in the
crate's source distribution that the WASM build does not use, such as tests.

This inventory covers the Cargo lockfile and the build inputs. Rust toolchain
and target runtime components have their own provenance and notices outside
the Cargo lockfile.
"""


def digests(sources):
    return [{"path": path, "sha256": hashlib.sha256(data).hexdigest()} for path, data in sources.items()]


def export(destination, sources, fetch):
    if destination.exists() or destination.is_symlink():
        raise FileExistsError(destination)
    crates = locked_crates(sources[f"{SOURCE_DIR}/Cargo.lock"])
    with tempfile.TemporaryDirectory(prefix=".wasm-export-", dir=destination.parent) as temp_dir:
        root = Path(temp_dir) / "wasm"
        root.mkdir()
        packages = [crate_notices(root, fetch, *crate) for crate in crates]
        references = reference_notices(root, fetch) if any(p["referenceTexts"] for p in packages) else []
        write_json(root / "INVENTORY.json", {
            "schemaVersion": 2,
            "sourceFiles": digests(sources),
            "packages": packages,
            "referenceTexts": references,
        })
        (root / "README.md").write_text(README, encoding="utf-8")
        root.rename(destination)


def check():
    """The notices are complete, unchanged and belong to the build inputs of today."""
    wasm = ROOT / "wasm"
    inventory = json.loads((wasm / "INVENTORY.json").read_bytes())
    if inventory["sourceFiles"] != digests(source_files()):
        raise ValueError("run python3 release/wasm_notices.py: the build inputs of resvg.wasm changed")
    records = [record for package in inventory["packages"] for record in package["notices"]] + inventory["referenceTexts"]
    left = {path.relative_to(wasm).as_posix() for path in wasm.rglob("*") if path.is_file()} - {"INVENTORY.json", "README.md"}
    for record in records:
        path = relative_path(record["path"]).as_posix()
        if path not in left or hashlib.sha256((wasm / path).read_bytes()).hexdigest() != record["sha256"]:
            raise ValueError(f"missing or changed WASM notice {path}")
        left.remove(path)
    if left:
        raise ValueError(f"unlisted WASM notice {min(left)}")
    return len(inventory["packages"])


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--check", action="store_true", help="only compare wasm/ with the build inputs")
    parser.add_argument("--archives", type=Path, help="explicit local directory of downloaded input files")
    args = parser.parse_args()
    try:
        if args.check:
            print(f"{check()} Rust crates, notices current")
            return
        with tempfile.TemporaryDirectory(prefix=".wasm-", dir=ROOT) as work:
            fresh = Path(work) / "wasm"
            export(fresh, source_files(), fetcher(args.archives))
            shutil.rmtree(ROOT / "wasm", ignore_errors=True)
            fresh.rename(ROOT / "wasm")
    except (OSError, ValueError, KeyError, tarfile.TarError) as error:
        parser.exit(1, f"wasm notices: {error}\n")


if __name__ == "__main__":
    main()
