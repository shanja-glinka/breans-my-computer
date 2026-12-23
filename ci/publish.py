#!/usr/bin/env python3
"""Mirror official signed files. No signing material or access to the private repository."""
import argparse
import concurrent.futures
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import urllib.request

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import verify

REPOSITORY = "shanja-glinka/breans-my-computer"


class Direct(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args):
        raise ValueError("the official feed must respond without redirects")


def feed_url(name):
    origin = os.getenv("BREANS_ORIGIN", "").rstrip("/")
    if not re.fullmatch(r"https://[A-Za-z0-9.-]+(?::[0-9]+)?", origin):
        raise ValueError("set BREANS_ORIGIN to the https address of the Breans site")
    return f"{origin}/personal/{name}"


def fetch(feed, name, expected=None):
    cap = verify.member_limit(name)
    if expected:
        if not 0 < expected[1] <= cap:
            raise ValueError(f"{name} exceeds the client distribution limit")
        cap = expected[1]
    path = feed / name
    opener = urllib.request.build_opener(Direct)
    request = urllib.request.Request(feed_url(name), headers={"Accept-Encoding": "identity"})
    digest = hashlib.sha256()
    size = 0
    with opener.open(request, timeout=90) as response, path.open("xb") as out:
        if response.status != 200:
            raise ValueError(f"unexpected HTTP status for {name}")
        while chunk := response.read(1024 * 1024):
            size += len(chunk)
            if size > cap:
                raise ValueError(f"unexpected size for {name}")
            digest.update(chunk)
            out.write(chunk)
    if not size or (expected and (digest.hexdigest(), size) != expected):
        raise ValueError(f"unexpected content for {name}")


def signed_feed(work, tool, release, serial, target_only=None):
    verify.identity(release, serial)
    feed, checked = work / "feed", work / "checked"
    feed.mkdir()
    checked.mkdir()
    for name in ("release.json", "release.json.sig"):
        fetch(feed, name)
    # A key rotation requires an independently reviewed update of the trust list.
    receipt = verify.packer.verified_records(feed, checked, tool, verify.TRUST, release, serial)
    data = json.loads((checked / "release.json").read_bytes())
    files = {}
    for target in verify.packer.TARGETS:
        files.update(verify.packer.selected_files(data, target, complete=True))
    if len(files) != len(data["files"]) or sum(size for _, size in files.values()) > 2**30:
        raise ValueError("unexpected signed file set or total size")
    for name in verify.packer.SHARED:
        if verify.build.sha256(verify.SOURCE / "release" / name) != files[name][0]:
            raise ValueError(f"the published source does not match signed {name}")
    guide = work / "WORKCORE.md"
    render = verify.SOURCE / "guide"
    subprocess.run([sys.executable, "-B", render / "render-workcore-guide.py",
                    render / "WORKCORE.md", render / "operations.json", guide], check=True)
    guide_name = next(name for name in files if name.startswith("workcore-guide-"))
    if verify.build.sha256(guide) != files[guide_name][0]:
        raise ValueError("the published WorkCore guide differs from the signed guide")
    if target_only:
        files = verify.packer.selected_files(data, target_only, complete=True)
    with concurrent.futures.ThreadPoolExecutor(max_workers=3) as pool:
        jobs = [pool.submit(fetch, feed, name, expected) for name, expected in files.items()]
        for job in concurrent.futures.as_completed(jobs):
            job.result()
    return feed, receipt


def release_notes(tag, sha, release, serial, downloads):
    home = f"https://github.com/{REPOSITORY}"
    platforms = {
        "darwin-amd64": "macOS · Intel", "darwin-arm64": "macOS · Apple Silicon",
        "linux-amd64": "Linux · x86-64", "linux-arm64": "Linux · ARM64",
    }
    rows = "\n".join(
        f"| {platforms[a['target']]} | [{a['file']}]({home}/releases/download/{tag}/{a['file']}) "
        f"| {a['size']:,} | `{a['sha256']}` |" for a in downloads)
    return f"""**Beta for macOS and Linux** · [Sources and checks]({home}/tree/{sha})

Build `{release}`, serial {serial}. Choose the system of the computer that will carry out the tasks.

| System | Archive | Bytes | SHA-256 |
| --- | --- | ---: | --- |
{rows}

## Verify and install

The signature covers the files inside the archive. Verify it before installing. Compare the label and serial with a trusted Breans source. Download the [sources of this tag]({home}/archive/refs/tags/{tag}.tar.gz). Verification needs Python 3.9+ and Go 1.27.2. In the extracted source directory run this command with the path to the archive for your computer.

```sh
python3 -B verify.py ARCHIVE --release {release} --serial {serial} --extract verified
```

After successful verification you can install the client. Managing it needs `ps` with the `lstart` field and `flock` or `lockf`. On Linux check that procps or procps-ng and util-linux are installed. Replace `BREANS_URL` with the address of the Breans site where you connect the computer.

```sh
sh verified/install.sh --local-feed "$PWD/verified" "BREANS_URL"
```

Open My Computer in Breans, choose manual connection and paste the line from the terminal. The site address remains the source of updates. The Breans signature does not confirm macOS notarization.

## Permissions and disconnecting

The program runs with your user's permissions. Once connected, it tries to enable start on login and checks for updates. Commands can change files in Work mode. Task data and results pass through Breans, and the selected provider receives the data the model needs. Mind the costs of the selected resource. Additional tools are downloaded separately. Screen viewing on Linux needs a graphical session.

In a standard installation run `~/.local/share/breans-my-computer/bin/breans status` to see the state and the log path. Replace `status` with `stop` to stop, `autostart off` to disable start on login or `uninstall` to remove the program with confirmation. Keys, settings and projects are kept. To withdraw access for good, revoke the computer in Breans.
"""


def prepare(output, stage_sha, serial, offline):
    if not re.fullmatch(r"[a-f0-9]{40}", stage_sha):
        raise ValueError("full lowercase stage commit required")
    release = stage_sha[:12]
    verify.identity(release, serial)
    repo = verify.ROOT
    sha = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=repo, text=True).strip()
    if (os.getenv("GITHUB_SHA", sha) != sha or
            subprocess.check_output(["git", "status", "--porcelain"], cwd=repo)):
        raise ValueError("publish only from a clean checkout of the selected commit")
    with tempfile.TemporaryDirectory() as tmp:
        work = Path(tmp)
        tool = verify.compile_verifier(work, offline)
        feed, receipt = signed_feed(work, tool, release, serial)
        verify.packer.prepare_downloads(feed, output, tool, verify.TRUST, release, serial)
        index = json.loads((output / "downloads.json").read_bytes())
        if len(index["downloads"]) != 4:
            raise ValueError("missing platform")
        for item in index["downloads"]:
            path = output / item["file"]
            if (verify.build.sha256(path) != item["sha256"] or
                    verify.verify_bundle(path, item["target"], tool, release, serial) != receipt):
                raise ValueError("download verification failed")
            print(f"Verified {item['target']} {item['sha256']}")
    for filename in ("SOURCE.json", "SBOM.cdx.json", "UPSTREAM-NOTICES.json", "RELEASE-SOURCE.json"):
        shutil.copyfile(verify.SOURCE / filename, output / filename)
    shutil.copyfile(repo / "wasm/INVENTORY.json", output / "WASM-INVENTORY.json")
    tag = f"v{serial}-{release}"
    run = os.getenv("GITHUB_RUN_ID")
    home = f"https://github.com/{REPOSITORY}"
    receipt.update({
        "distribution": "signed-breans-feed",
        "publicCommit": sha,
        "publicTag": tag,
        "stageCommit": stage_sha,
        "publisherRun": f"{home}/actions/runs/{run}" if run else None,
        "sourceCommit": json.loads((output / "SOURCE.json").read_bytes())["monorepoCommit"],
        "sourceChecksumsSha256": verify.build.sha256(verify.SOURCE / "SHA256SUMS"),
        "trustListSha256": verify.build.sha256(verify.TRUST),
        "archives": index["downloads"],
    })
    verify.build.write_json(output / "provenance.json", receipt)
    notes = release_notes(tag, sha, release, serial, index["downloads"])
    (output / "README.md").write_text(notes, encoding="utf-8")
    print(f"Prepared {tag} from {sha}")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("output", type=Path)
    parser.add_argument("--stage", required=True)
    parser.add_argument("--serial", type=int, required=True)
    parser.add_argument("--offline-go", action="store_true")
    args = parser.parse_args()
    prepare(args.output.resolve(), args.stage, args.serial, args.offline_go)
