#!/usr/bin/env python3
"""Package one platform from an already signed personal feed for local installation."""

import argparse
import ctypes
import gzip
import hashlib
import json
import os
from pathlib import Path
import re
import stat
import subprocess
import sys
import tarfile
import tempfile


TARGETS = ("darwin-amd64", "darwin-arm64", "linux-amd64", "linux-arm64")
SHARED = {"install.sh", "breans.sh", "shim.sh"}
METADATA = re.compile(r"(?:cli|tools|workcore-guide)-[0-9a-f]{16}")
PROGRAM = re.compile(r"(?:hostworker|hostpair|workcore)-(?:darwin|linux)-(?:amd64|arm64)-[0-9a-f]{16}")


def read_file(path):
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    if not stat.S_ISREG(os.fstat(fd).st_mode):
        os.close(fd)
        raise ValueError(f"{path} must be a regular file")
    return os.fdopen(fd, "rb")


def selected_files(manifest, target, *, complete=False):
    if not re.fullmatch(r"[0-9a-f]{12}", manifest["release"]) or type(manifest["serial"]) is not int or manifest["serial"] < 1:
        raise ValueError("invalid release label or serial")
    selected = {}
    seen = set()
    for entry in manifest["files"]:
        name, digest, size = entry["name"], entry["sha256"], entry["size"]
        if name in SHARED:
            family = name
        elif METADATA.fullmatch(name):
            family = name.rsplit("-", 1)[0]
        elif PROGRAM.fullmatch(name):
            family = name.split("-", 1)[0]
            if not name.startswith(f"{family}-{target}-"):
                continue
        else:
            raise ValueError(f"unrecognized signed payload name {name!r}")
        if family in seen or not re.fullmatch(r"[0-9a-f]{64}", digest) or type(size) is not int or size < 1:
            raise ValueError(f"ambiguous or invalid signed payload entry {name!r}")
        if name not in SHARED and not name.endswith(digest[:16]):
            raise ValueError(f"payload name and digest differ for {name}")
        seen.add(family)
        selected[name] = (digest, size)
    missing = SHARED.union({"hostworker", "hostpair"}).difference(seen)
    if complete:
        missing.update({"workcore", "cli", "tools", "workcore-guide"}.difference(seen))
    if missing:
        raise ValueError(f"missing signed payload for {target}: {', '.join(sorted(missing))}")
    return selected


def transition_files(directory):
    if directory.is_symlink() or (directory.exists() and not directory.is_dir()):
        raise ValueError("keys must be a plain directory")
    if not directory.exists():
        return []
    names = {path.name for path in directory.iterdir()}
    if any(not re.fullmatch(r"[1-9][0-9]*\.json(?:\.sig)?", name) for name in names):
        raise ValueError("unexpected file in public key transitions")
    numbers = sorted(int(name.split(".", 1)[0]) for name in names if name.endswith(".json"))
    pairs = {f"{number}.json{suffix}" for number in numbers for suffix in ("", ".sig")}
    if names != pairs or (numbers and (numbers[0] < 2 or numbers[-1] > 65536 or
                                      numbers[-1] - numbers[0] + 1 != len(numbers))):
        raise ValueError("key transitions must be complete consecutive pairs within 2–65536")
    return [f"keys/{name}" for name in sorted(pairs)]


class DigestReader:
    def __init__(self, source):
        self.source = source
        self.digest = hashlib.sha256()

    def read(self, size):
        data = self.source.read(size)
        self.digest.update(data)
        return data


def add_file(archive, feed, name, expected):
    with read_file(feed / name) as source:
        entry = tarfile.TarInfo(name)
        entry.size = os.fstat(source.fileno()).st_size
        entry.mode = 0o644
        content = DigestReader(source)
        archive.addfile(entry, content)
        if expected is not None and (content.digest.hexdigest(), entry.size) != expected:
            raise ValueError(f"{name} does not match the release manifest")


def pack(feed, target, output, *, verified=None):
    metadata = verified or feed
    with read_file(metadata / "release.json") as source:
        raw = source.read(1024 * 1024 + 1)
    if len(raw) > 1024 * 1024:
        raise ValueError("release manifest is too large")
    manifest = json.loads(raw)
    files = selected_files(manifest, target, complete=verified is not None)
    records = {name: None for name in transition_files(metadata / "keys")}
    records["release.json"] = (hashlib.sha256(raw).hexdigest(), len(raw))
    records["release.json.sig"] = None

    with tempfile.NamedTemporaryFile(dir=output.parent) as temp:
        with gzip.GzipFile(filename="", mode="wb", fileobj=temp, mtime=0) as compressed, \
                tarfile.open(fileobj=compressed, mode="w") as archive:
            for name in sorted(files.keys() | records.keys()):
                if name in records:
                    add_file(archive, metadata, name, records[name])
                else:
                    add_file(archive, feed, name, files[name])
        temp.flush()
        temp.seek(0)
        digest = hashlib.sha256()
        for chunk in iter(lambda: temp.read(1024 * 1024), b""):
            digest.update(chunk)
        os.link(temp.name, output)
    result = {"target": target, "file": output.name, "size": output.stat().st_size, "sha256": digest.hexdigest()}
    if verified is None:
        print(f"Release {manifest['release']}, serial {manifest['serial']}, {target}, {result['size']} bytes")
        print(f"SHA-256 {result['sha256']}")
    return result


def verified_records(feed, stage, verifier, trust, release, serial):
    # Copy the small documents first. The signature must cover the exact
    # manifest used for every platform, including during a feed switch.
    for name in ["release.json", "release.json.sig", *transition_files(feed / "keys")]:
        limit = 128 if name.endswith(".sig") else (65536 if name == "release.json" else 4096)
        with read_file(feed / name) as f:
            data = f.read(limit + 1)
        if not data or len(data) > limit:
            raise ValueError(f"invalid metadata size for {name}")
        record = stage / name
        record.parent.mkdir(exist_ok=True)
        record.write_bytes(data)
    for path in (verifier, trust):
        if feed.resolve() in path.resolve().parents:
            raise ValueError("the verifier and the public trust list must come from outside the feed")
    checked = subprocess.run(
        [verifier.resolve(), "verify-manifest", "--package", stage, "--trust", trust.resolve(),
         "--release", release, "--serial", str(serial)],
        env={"PATH": os.defpath}, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, check=False, timeout=60,
    )
    expected = {"release": release, "serial": str(serial),
                "manifestSha256": hashlib.sha256((stage / "release.json").read_bytes()).hexdigest()}
    if checked.returncode or not checked.stdout or json.loads(checked.stdout) != expected:
        raise ValueError("release manifest verification failed")
    return expected


def download_notes(release, serial, archives):
    platforms = {
        "darwin-amd64": "macOS · Intel", "darwin-arm64": "macOS · Apple Silicon",
        "linux-amd64": "Linux · x86-64", "linux-arm64": "Linux · ARM64",
    }
    rows = "\n".join(f"| {platforms[a['target']]} | [{a['file']}]({a['file']}) | {a['size']:,} | `{a['sha256']}` |"
                     for a in archives)
    return f"""# Breans — Мой компьютер

Сборка `{release}`, серия {serial}. Выберите систему компьютера, на котором будут выполняться поручения.

| Система | Архив | Байт | SHA-256 |
| --- | --- | ---: | --- |
{rows}

## Перед установкой

Сверьте номер выпуска и SHA-256 с отдельным доверенным источником Breans. Сумма рядом с файлом помогает заметить повреждение при загрузке. Сама по себе она не подтверждает издателя. Подпись Breans относится к манифесту `release.json` и перечисленным в нём файлам. Она не подтверждает наличие подписи Apple или нотариальной проверки macOS.

На компьютере нужны терминал, `sh`, `tar` и средство проверки SHA-256. Для управления программой нужны `ps` с полем `lstart` и `flock` либо `lockf`. В Linux проверьте наличие пакетов `procps` или `procps-ng` и `util-linux`. Сначала сделайте личную копию архива в пустом каталоге. В командах ниже замените `АРХИВ` на имя скачанного файла.

```sh
folder=$(mktemp -d) && cp "АРХИВ" "$folder/bundle.tar.gz"
```

В этом же терминале на macOS выполните `shasum -a 256 "$folder/bundle.tar.gz"`, на Linux выполните `sha256sum "$folder/bundle.tar.gz"`. Если произошла ошибка, сумма отличается или её не с чем сверить, остановитесь до распаковки.

После совпадения замените `АДРЕС` на проверенный адрес сайта Breans, где вы будете подключать компьютер. Этот адрес останется источником обновлений.

```sh
tar -xzf "$folder/bundle.tar.gz" -C "$folder" &&
  sh "$folder/install.sh" --local-feed "$folder" "АДРЕС"
```

В Breans откройте «Мой компьютер», выберите ручное подключение и вставьте строку из терминала. Повторно скачивать установщик не нужно.

## Права и отключение

Программа работает с правами вашего пользователя. После подключения она пытается включить запуск при входе и проверяет обновления. Команды могут менять файлы в режиме «Работа». Данные поручений и результаты проходят через Breans, нужные для модели данные получает выбранный провайдер. Учитывайте расходы по выбранному ресурсу. Дополнительные инструменты загружаются отдельно. Для просмотра экрана на Linux нужна графическая сессия.

В стандартной установке выполните `~/.local/share/breans-my-computer/bin/breans status`. Команда покажет состояние и путь к журналу. Вместо `status` используйте `stop` для остановки, `autostart off` для отключения автозапуска или `uninstall` для удаления программы с подтверждением. Ключи, настройки и проекты останутся. Для окончательного отзыва доступа выберите «Отозвать» у компьютера в Breans.
"""


def publish_directory(stage, output):
    """Expose the complete local result in one step and never claim an existing name."""
    # os.rename can replace another process's empty directory on both platforms.
    # Require the no-replace operation on the destination filesystem. No fallback
    # to first creating the result directory or copying into it.
    libc = ctypes.CDLL(None, use_errno=True)
    src, dst = os.fsencode(stage), os.fsencode(output)
    if sys.platform == "darwin" and hasattr(libc, "renamex_np"):
        rename = libc.renamex_np
        rename.argtypes = [ctypes.c_char_p, ctypes.c_char_p, ctypes.c_uint]
        result = rename(src, dst, 0x4)  # RENAME_EXCL
    elif sys.platform == "linux" and hasattr(libc, "renameat2"):
        rename = libc.renameat2
        rename.argtypes = [ctypes.c_int, ctypes.c_char_p, ctypes.c_int, ctypes.c_char_p, ctypes.c_uint]
        result = rename(-100, src, -100, dst, 1)  # AT_FDCWD, RENAME_NOREPLACE
    else:
        raise OSError("the local system lacks exclusive directory rename")
    if result != 0:
        code = ctypes.get_errno()
        raise OSError(code, os.strerror(code), str(output))


def prepare_downloads(feed, output, verifier, trust, release, serial):
    if not (verifier and trust and release and serial and serial > 0) or not re.fullmatch(r"[a-f0-9]{12}", release):
        raise ValueError("all requires --verifier, --trust, --release and a positive --serial")
    if os.path.lexists(output):
        raise ValueError("choose a new output directory")
    with tempfile.TemporaryDirectory(dir=output.parent) as tmp:
        stage = Path(tmp) / "downloads"
        stage.mkdir()
        receipt = verified_records(feed, stage, verifier, trust, release, serial)
        archives = [pack(feed, target, stage / f"breans-my-computer-{release}-{serial}-{target}.tar.gz",
                         verified=stage) for target in TARGETS]
        index = {"schema": 1, **receipt, "downloads": archives}
        (stage / "downloads.json").write_text(json.dumps(index, indent=2) + "\n", encoding="utf-8")
        (stage / "SHA256SUMS").write_text(
            "".join(f"{a['sha256']}  {a['file']}\n" for a in archives), encoding="ascii")
        (stage / "README.md").write_text(download_notes(release, serial, archives), encoding="utf-8")
        publish_directory(stage, output)
    print(f"Prepared {len(archives)} downloads for {release} serial {serial} in {output}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("signed_feed", type=Path)
    parser.add_argument("target", choices=(*TARGETS, "all"))
    parser.add_argument("archive", type=Path, help="new .tar.gz file, or new downloads directory for all")
    parser.add_argument("--verifier", type=Path, help="independently built releasesign executable")
    parser.add_argument("--trust", type=Path, help="independently trusted public release key list")
    parser.add_argument("--release", help="expected release label")
    parser.add_argument("--serial", type=int, help="expected release serial")
    args = parser.parse_args()
    try:
        if args.target == "all":
            prepare_downloads(args.signed_feed, args.archive, args.verifier, args.trust, args.release, args.serial)
        elif any(v is not None for v in (args.verifier, args.trust, args.release, args.serial)):
            parser.error("verification options belong to the all target")
        else:
            pack(args.signed_feed, args.target, args.archive)
    except (OSError, KeyError, TypeError, ValueError, tarfile.TarError, subprocess.SubprocessError) as error:
        parser.exit(1, f"pack-release: {error}\n")


if __name__ == "__main__":
    main()
