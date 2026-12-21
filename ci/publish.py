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

ORIGIN = "https://threads.staging.biba-boba.com/personal/"
REPOSITORY = "shanja-glinka/breans-my-computer"


class Direct(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args):
        raise ValueError("the official feed must respond without redirects")


def fetch(feed, name, expected=None):
    cap = verify.member_limit(name)
    if expected:
        if not 0 < expected[1] <= cap:
            raise ValueError(f"{name} exceeds the client distribution limit")
        cap = expected[1]
    path = feed / name
    opener = urllib.request.build_opener(Direct)
    request = urllib.request.Request(ORIGIN + name, headers={"Accept-Encoding": "identity"})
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
        "manifestUrlAtPublication": ORIGIN + "release.json",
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
    notes = (output / "README.md").read_text(encoding="utf-8")
    for item in index["downloads"]:
        file = item["file"]
        notes = notes.replace(f"]({file})", f"]({home}/releases/download/{tag}/{file})")
    table, marker, instructions = notes.partition("## Перед установкой")
    _, rights, support = instructions.partition("## Права и отключение")
    if not marker or not rights:
        raise ValueError("review the updated distribution notes before publishing")
    notes = table + rights + support
    prefix = f"""**Бета для macOS и Linux** · [Исходники и проверка]({home}/tree/{sha})

Подпись относится к файлам внутри архива. Проверьте её до установки. Сверьте метку и серию с доверенным источником Breans. Скачайте [исходники этого тега]({home}/archive/refs/tags/{tag}.tar.gz). Для проверки нужны Python 3.9+ и Go 1.27.2. В распакованном каталоге исходников выполните команду, подставив путь к архиву для своего компьютера.

```sh
python3 -B verify.py АРХИВ --release {release} --serial {serial} --extract verified
```

После успешной проверки можно установить клиент для бета-стенда. Для управления нужны `ps` с полем `lstart` и `flock` либо `lockf`. На Linux проверьте наличие procps или procps-ng и util-linux.

```sh
sh verified/install.sh --local-feed "$PWD/verified" https://threads.staging.biba-boba.com
```

Откройте «Мой компьютер» в Breans, выберите ручное подключение и вставьте строку из терминала. Адрес стенда останется источником обновлений. Подпись Breans не подтверждает нотариальную проверку macOS.

"""
    (output / "README.md").write_text(prefix + notes, encoding="utf-8")
    print(f"Prepared {tag} from {sha}")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("output", type=Path)
    parser.add_argument("--stage", required=True)
    parser.add_argument("--serial", type=int, required=True)
    parser.add_argument("--offline-go", action="store_true")
    args = parser.parse_args()
    prepare(args.output.resolve(), args.stage, args.serial, args.offline_go)
