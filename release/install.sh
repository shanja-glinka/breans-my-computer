#!/bin/sh
# Connects this computer to Agent Threads without Go and without the source code.
#
#   curl -fsSL <origin>/personal/install.sh | sh -s -- <origin>
#   sh <verified-extracted-bundle>/install.sh --local-feed <verified-extracted-bundle> <origin>
#
# It downloads the signed release feed from the same address: release.json and its signature, the key transitions
# that the feed adds to the built-in keys, and this platform's files (hostworker, hostpair, optional workcore, speech and the
# optional WORKCORE.md guide). Each file is checked against release.json.
# Then the program it downloaded verifies the signature with the keys built into it (hostworker -action verify-install)
# and installs the release under ~/.local/share/breans-my-computer/versions. A feed that is not signed is refused, and
# nothing is installed from it. The keys stay in ~/.local/share/breans-my-computer/computer (mode 700); nothing secret is
# printed.
#
# Bootstrap trust (a first install or a manual re-install) is the https address this script is run from: the first
# program that runs is taken from that address, and its signature check comes right after. Signatures protect the
# updates of an installed computer, which verify each release before it runs.
# For a local bundle, verify its full digest against a separately trusted value before
# extracting it or running this script. The installer cannot establish that first trust itself.
#
# An installation from before the versioned layout is migrated. A worker that runs then keeps running: the new program
# starts at its next restart, which the command says. The old bin/hostworker and bin/hostpair are left in place: a
# session that started before the migration runs them by their absolute path.
#
# A computer installed under the previous name (agent-threads) moves its home to the new name (see below), and only after the
# feed is downloaded, checked against release.json, and its signature is verified in a scratch home: nothing of the service
# registration or the home changes before that. Then its autostart is stopped and removed, the home folder is renamed with its
# keys and state, and the autostart is loaded again for the new home when it was on. The wish to restore the autostart is
# written into the home first (.restore-autostart), so a retry after a failed install restores it. No program of the
# previous release runs.
set -eu

case "${LC_ALL:-${LC_MESSAGES:-${LANG:-}}}" in ru*) lang=ru ;; *) lang=en ;; esac
say() { if [ "$lang" = ru ]; then printf '%s\n' "$1"; else printf '%s\n' "$2"; fi; }
die() { printf '\n' >&2; if [ "$lang" = ru ]; then printf 'Ошибка: %s\n' "$1" >&2; else printf 'Error: %s\n' "$2" >&2; fi; exit 1; }

local_feed=
if [ "${1:-}" = --local-feed ]; then
  [ "$#" -eq 3 ] || die "используйте: install.sh --local-feed КАТАЛОГ АДРЕС" "use: install.sh --local-feed DIRECTORY ORIGIN"
  local_feed=$2
  case "$local_feed" in
    /*) ;;
    *) local_feed=$PWD/$local_feed ;;
  esac
  [ -d "$local_feed" ] && [ ! -L "$local_feed" ] || die "нужен распакованный проверенный архив." "an extracted, verified release bundle is required."
  [ ! -L "$local_feed/keys" ] || die "в архиве keys — ссылка." "keys in the bundle is a link."
  # The verified local install ends at an unpaired program. Pairing is a separate command.
  unset BREANS_CONNECT BREANS_ORCH
  shift 2
fi
origin=${1:-${BREANS_ORIGIN:-}}
[ -n "$origin" ] || die "не указан адрес. Скопируйте команду целиком со страницы «Breans — My Computer»." \
  "the address is missing. Copy the whole command from the page \"Breans — My Computer\"."
origin=${origin%/}

# valid_origin checks the address by the rules of personalupdate.ParseOrigin, before any request or file change: https,
# or http on loopback (localhost, 127.x.x.x, [::1]); a host with an optional port; no user, path, query or fragment.
# It is stricter in two places: an IPv6 loopback is refused unless it is written [::1], and an empty port is refused.
valid_origin() {
  case $1 in
    https://*) scheme=https ;;
    http://*) scheme=http ;;
    *) return 1 ;;
  esac
  rest=${1#*://}
  printf '%s' "$rest" | grep -Eq '^(\[[0-9A-Fa-f:.]+\]|[A-Za-z0-9._-]+)(:[0-9]+)?$' || return 1
  case $rest in
    \[*) host=${rest%%]*}] ;;
    *) host=${rest%%:*} ;;
  esac
  [ "$scheme" = https ] && return 0
  case $host in
    localhost|'[::1]') return 0 ;;
  esac
  printf '%s' "$host" | grep -Eq '^127\.(25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.(25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.(25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])$'
}
valid_origin "$origin" || die "адрес выпуска должен начинаться с https:// (для localhost допускается http://) и не содержать пути, параметров, пользователя или фрагмента." \
  "the feed address must start with https:// (http:// only for localhost) and have no path, query, fragment or user."

# --- which programs fit this computer -------------------------------------------------
case "$(uname -s)" in
  Darwin) os=darwin ;;
  Linux) os=linux ;;
  *) die "поддерживаются macOS и Linux." "only macOS and Linux are supported." ;;
esac
case "$(uname -m)" in
  arm64|aarch64) arch=arm64 ;;
  x86_64|amd64)
    arch=amd64
    # A terminal running under Rosetta reports x86_64 on an Apple-silicon Mac.
    if [ "$os" = darwin ] && [ "$(sysctl -n hw.optional.arm64 2>/dev/null || true)" = 1 ]; then arch=arm64; fi
    ;;
  *) die "эта архитектура процессора не поддерживается: $(uname -m)." "this processor architecture is not supported: $(uname -m)." ;;
esac
[ -n "$local_feed" ] || command -v curl >/dev/null 2>&1 || die "нужна программа curl." "curl is required."

# The launcher and the local stop/uninstall commands use the process start
# time and command to identify a worker. Minimal Linux images may have no ps
# or only an incompatible applet. Check our own process before any download.
if ! LC_ALL=C ps -ww -p "$$" -o uid= -o lstart= -o command= >/dev/null 2>&1; then
  die "для запуска и остановки нужна программа ps с поддержкой lstart (в Linux — пакет procps или procps-ng). Установка не началась." \
    "starting and stopping the worker require ps with lstart support (on Linux install procps or procps-ng). Installation has not started."
fi
if ! command -v flock >/dev/null 2>&1 && ! command -v lockf >/dev/null 2>&1; then
  die "для управления программой нужен flock (util-linux) или lockf. Установка не началась." \
    "managing the worker requires flock (util-linux) or lockf. Installation has not started."
fi

home_dir=${BREANS_HOME:-${XDG_DATA_HOME:-$HOME/.local/share}/breans-my-computer}
bin_dir=$home_dir/bin
computer_dir=$home_dir/computer
# A computer installed under the previous name (agent-threads) moves its home here (IMPL-084), further down, once the feed is downloaded and
# verified. The move happens only when BREANS_HOME does not name another home (a test or a stand) and the new home does not exist yet.
legacy_home=${XDG_DATA_HOME:-$HOME/.local/share}/agent-threads
legacy_plist=$HOME/Library/LaunchAgents/com.agent-threads.worker.plist
legacy_unit=${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user/agent-threads.service
# The durable record that the previous name had its autostart on: it is written into the home before the autostart is removed, moves with the
# home, and goes only when the autostart of the new home is on again, so a retry after a failed install restores it.
restore_mark=.restore-autostart

# The shim is written into bin/ through a new file of its own. A link on the way (the home folder, bin/ or the shim
# itself) is refused before anything is downloaded, so that no write can reach the key of this computer or any other file.
for p in "$home_dir" "$bin_dir" "$bin_dir/breans"; do
  if [ -L "$p" ]; then
    die "$p is a link. The program's folder must be a plain folder: remove the link and run the command again." \
      "$p is a link. The program's folder must be a plain folder: remove the link and run the command again."
  fi
done

sha256_of() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | cut -d ' ' -f 1
  elif command -v shasum >/dev/null 2>&1; then shasum -a 256 "$1" | cut -d ' ' -f 1
  else openssl dgst -sha256 "$1" | sed 's/^.*= //'
  fi
}

work=$(mktemp -d "${TMPDIR:-/tmp}/breans.XXXXXX")
trap 'rm -rf "$work"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
feed=$work/feed
mkdir -p "$feed/keys"

# --- download the signed feed ---------------------------------------------------------------
# fetch_code NAME FILE copies from the verified local bundle or fetches from the feed. Its
# status convention is the same in both cases (404 for a missing file, 000 for a read failure).
fetch_code() {
  if [ -n "$local_feed" ]; then
    src=$local_feed/$1
    if [ -L "$src" ]; then printf 000
    elif [ ! -e "$src" ]; then printf 404
    elif [ -f "$src" ] && cp "$src" "$2"; then printf 200
    else printf 000
    fi
    return
  fi
  code=$(curl -sS --retry 2 --connect-timeout 15 --max-time 900 -o "$2" -w '%{http_code}' "$origin/personal/$1" 2>/dev/null) || code=000
  # The body of an error page is not a feed file; a missing file must stay missing for the chain check.
  [ "$code" = 200 ] || rm -f "$2"
  printf '%s' "$code"
}

if [ -n "$local_feed" ]; then
  say "Читаем подписанный выпуск для ${os}/${arch} из локального архива…" "Reading the signed release for ${os}/${arch} from the local bundle…"
else
  say "Скачиваем подписанный выпуск для ${os}/${arch}…" "Downloading the signed release for ${os}/${arch}…"
fi
code=$(fetch_code release.json "$feed/release.json")
[ "$code" = 200 ] || { if [ "$code" = 404 ]; then die "на $origin нет подписанного выпуска программы. Установка отменена, ничего не установлено; попробуйте позже или сообщите администратору." "there is no signed release of the program at $origin. The installation was cancelled and nothing was installed; try later or tell your administrator."; fi; die "не удалось скачать выпуск с $origin (код $code)." "could not download the release from $origin (status $code)."; }
code=$(fetch_code release.json.sig "$feed/release.json.sig")
[ "$code" = 200 ] || die "у выпуска на $origin нет подписи. Ничего не установлено." "the release at $origin has no signature. Nothing was installed."

# The local bundle carries every published transition. A feed with a built-in
# reserve can start its published chain after 2.
if [ -n "$local_feed" ]; then
  for transition in "$local_feed"/keys/*.json; do
    [ -e "$transition" ] || [ -L "$transition" ] || continue
    name=${transition##*/}
    case "${name%.json}" in ''|*[!0-9]*) die "неверное имя перехода ключа." "invalid release key transition name." ;; esac
    code=$(fetch_code "keys/$name" "$feed/keys/$name")
    [ "$code" = 200 ] || die "не удалось прочитать переход ключа $name." "could not read release key transition $name."
    code=$(fetch_code "keys/$name.sig" "$feed/keys/$name.sig")
    [ "$code" = 200 ] || die "у перехода ключа $name нет подписи." "release key transition $name has no signature."
  done
else
  # The HTTPS feed is probed in order until the first missing transition.
  n=2
  while [ "$n" -le 65536 ]; do
    code=$(fetch_code "keys/$n.json" "$feed/keys/$n.json")
    [ "$code" = 404 ] && break
    [ "$code" = 200 ] || die "не удалось скачать ключ выпуска $n (код $code)." "could not download the release key $n (status $code)."
    code=$(fetch_code "keys/$n.json.sig" "$feed/keys/$n.json.sig")
    [ "$code" = 200 ] || die "у ключа выпуска $n нет подписи. Ничего не установлено." "the release key $n has no signature. Nothing was installed."
    n=$((n + 1))
  done
fi

# --- the files of this platform, as release.json names them ------------------------------------
# The manifest is pretty-printed JSON; whitespace is removed first (no name or digest contains a space), so that each
# file object is one line after the split on "{", and its "name" and "sha256" pair can be read from that line.
{ tr -d ' \t\r\n' < "$feed/release.json"; printf '\n'; } | tr '{' '\n' | sed -n 's/.*"name":"\([^"]*\)","sha256":"\([0-9a-f]*\)".*/\1 \2/p' > "$work/files.txt"
hostworker= ; hostpair= ; wanted=
while read -r name sha; do
  case "$name" in *[!A-Za-z0-9._-]*) continue ;; esac
  case "$name" in
    hostworker-"$os"-"$arch"-*) hostworker=$name ;;
    hostpair-"$os"-"$arch"-*) hostpair=$name ;;
    # The work core is optional: a release built before it installs without it (the program then runs without Work).
    workcore-"$os"-"$arch"-*|speech-"$os"-"$arch"-*) ;;
    # The guide is optional for older releases and travels beside the work core when present.
    workcore-guide-????????????????) case "${name#workcore-guide-}" in *[!0-9a-f]*) continue ;; esac ;;
    breans.sh|shim.sh) ;;
    # Optional signed CLI metadata; the Go installer places it as cli.json.
    tools-????????????????) case "${name#tools-}" in *[!0-9a-f]*) continue ;; esac ;;
    cli-????????????????) case "${name#cli-}" in *[!0-9a-f]*) continue ;; esac ;;
    *) continue ;;
  esac
  wanted="$wanted $name:$sha"
done < "$work/files.txt"
[ -n "$hostworker" ] && [ -n "$hostpair" ] || die "в выпуске нет программ для ${os}/${arch}." "the release has no programs for ${os}/${arch}."
if [ -n "$local_feed" ] && { [ ! -f "$local_feed/$hostworker" ] || [ ! -f "$local_feed/$hostpair" ]; }; then
  die "в архиве нет программ для ${os}/${arch}." "the bundle contains no payload for ${os}/${arch}."
fi
for item in $wanted; do
  name=${item%%:*}
  want=${item#*:}
  code=$(fetch_code "$name" "$feed/$name")
  [ "$code" = 200 ] || die "не удалось скачать $name (код $code)." "could not download $name (status $code)."
  [ "$(sha256_of "$feed/$name")" = "$want" ] || die "контрольная сумма $name не совпала с выпуском. Ничего не установлено." \
    "the checksum of $name does not match the release. Nothing was installed."
done
for item in $wanted; do
  name=${item%%:*}
  case "$name" in
    workcore-guide-*) chmod 644 "$feed/$name" 2>/dev/null || true ;;
    *) chmod 755 "$feed/$name" 2>/dev/null || true ;;
  esac
done
say "Контрольные суммы совпали." "The checksums match."

# --- verify the signature before anything of this computer changes ------------------------------
# The downloaded program checks release.json with the keys built into it and stages the release; here it does so in a scratch
# home that goes with the work folder. A feed that is not signed, or a payload that does not match, stops the install now: the
# service registration and the home of this computer are not touched.
scratch=$work/scratch-home
mkdir -p "$scratch"
chmod 700 "$scratch"
if ! out=$("$feed/$hostworker" -action verify-install -feed "$feed" -origin "$origin" -home "$scratch" 2>&1); then
  die "подпись выпуска не проверена: $(printf '%s' "$out" | tail -n 1). Ничего не установлено." \
    "the signature of the release is not verified: $(printf '%s' "$out" | tail -n 1). Nothing was installed."
fi
rm -rf "$scratch"

# --- the home of the previous name -------------------------------------------------------------------
# Its autostart is stopped and removed, then the home folder is renamed (the keys and the state move with it) and the shim of the previous
# name is removed from it. No program of the previous release runs. Order: the wish to restore the autostart is recorded in the home first,
# the autostart goes second, the move is last; every step can be repeated, and a failed install after it leaves the record in the new home.
# record_restore_mark writes the marker through a new file of its own (mktemp creates it exclusively inside the home) and one rename, never a
# write through an existing name: a marker path that is a link, or is not a plain file, is refused, so no truncating write can reach another file.
record_restore_mark() {
  mark=$legacy_home/$restore_mark
  if [ -L "$mark" ] || { [ -e "$mark" ] && [ ! -f "$mark" ]; }; then return 1; fi
  mark_tmp=$(mktemp "$legacy_home/.restore-autostart.XXXXXX") || return 1
  if mv -f "$mark_tmp" "$mark"; then return 0; fi
  rm -f "$mark_tmp"
  return 1
}
if [ -z "${BREANS_HOME:-}" ] && [ -d "$legacy_home" ] && [ ! -L "$legacy_home" ] && [ ! -e "$home_dir" ]; then
  # The old tree is checked before anything is changed: a link in its bin folder or at the marker would let a later write or removal act on
  # another file, so such a tree is refused whole (nothing was stopped, written or moved).
  for p in "$legacy_home/bin" "$legacy_home/bin/agent-threads" "$legacy_home/bin/breans" "$legacy_home/$restore_mark"; do
    if [ -L "$p" ]; then
      die "$p is a link. The folder of the previous program must be a plain folder: remove the link and run the command again. Nothing was changed." \
        "$p is a link. The folder of the previous program must be a plain folder: remove the link and run the command again. Nothing was changed."
    fi
  done
  # The entry the shim is installed at must not be a folder either: mv would put the shim inside it and leave no launcher.
  if [ -d "$legacy_home/bin/breans" ]; then
    die "$legacy_home/bin/breans is a folder. Remove it and run the command again. Nothing was changed." \
      "$legacy_home/bin/breans is a folder. Remove it and run the command again. Nothing was changed."
  fi
  if [ -e "$legacy_home/$restore_mark" ] && [ ! -f "$legacy_home/$restore_mark" ]; then
    die "$legacy_home/$restore_mark is not a plain file. Remove it and run the command again. Nothing was changed." \
      "$legacy_home/$restore_mark is not a plain file. Remove it and run the command again. Nothing was changed."
  fi
  case "$os" in
    darwin)
      if [ -f "$legacy_plist" ]; then
        record_restore_mark || die "не удалось записать состояние автозапуска в $legacy_home. Ничего не изменено." \
          "could not record the autostart state in $legacy_home. Nothing was changed."
      fi
      launchctl bootout "gui/$(id -u)/com.agent-threads.worker" >/dev/null 2>&1 || true
      rm -f "$legacy_plist" ;;
    linux)
      if [ -f "$legacy_unit" ]; then
        record_restore_mark || die "не удалось записать состояние автозапуска в $legacy_home. Ничего не изменено." \
          "could not record the autostart state in $legacy_home. Nothing was changed."
        systemctl --user disable --now agent-threads.service >/dev/null 2>&1 || true
        rm -f "$legacy_unit"
        systemctl --user daemon-reload >/dev/null 2>&1 || true
      fi ;;
  esac
  mv "$legacy_home" "$home_dir" \
    || die "не удалось перенести $legacy_home в $home_dir. Автозапуск прежней программы выключен; повторите команду установки." \
      "could not move $legacy_home to $home_dir. The autostart of the previous program is off; run the install command again."
  # The moved tree is checked again before the shim of the previous name is removed from it: no link on the way, so that nothing outside is touched.
  for p in "$home_dir" "$home_dir/bin" "$home_dir/bin/agent-threads" "$home_dir/bin/breans" "$home_dir/$restore_mark"; do
    if [ -L "$p" ]; then
      die "$p is a link after the move. The program's folder must be a plain folder: remove the link and run the command again." \
        "$p is a link after the move. The program's folder must be a plain folder: remove the link and run the command again."
    fi
  done
  rm -f "$home_dir/bin/agent-threads"
fi

# A home from before the versioned layout has bin/hostworker and no current link; it is migrated below.
legacy=0
if [ -f "$bin_dir/hostworker" ] && [ ! -L "$home_dir/current" ]; then legacy=1; fi
# The shim is written on a fresh install, on a migration, and when the shim is missing (see the end of the install).

# --- install ---------------------------------------------------------------------------------------
# The downloaded program checks release.json with the keys built into it, then the payload against it, and then
# stages and activates the release (or records a request when a worker is running). It refuses an unsigned feed.
mkdir -p "$home_dir"
chmod 700 "$home_dir" 2>/dev/null || true
state_dir=$home_dir/state
[ ! -L "$state_dir" ] || die "каталог состояния — ссылка." "the update state directory is a link."
(umask 077; mkdir -p "$state_dir")
[ -O "$state_dir" ] || die "каталог состояния принадлежит другому пользователю." "the update state belongs to another user."
lock_file=$state_dir/cli-change.lock
if [ -L "$lock_file" ] || { [ -e "$lock_file" ] && { [ ! -f "$lock_file" ] || [ ! -O "$lock_file" ]; }; }; then
  die "файл блокировки установки не распознан." "the launcher lock file is unrecognized."
fi
previous_umask=$(umask)
umask 077
exec 9<>"$lock_file"
umask "$previous_umask"
if command -v flock >/dev/null 2>&1; then
  flock -n 9 || die "другая локальная операция ещё выполняется." "another local operation is still in progress."
else
  lockf -st 0 9 || die "другая локальная операция ещё выполняется." "another local operation is still in progress."
fi
[ ! -e "$state_dir/uninstall-files" ] || die "сначала завершите breans uninstall." "finish breans uninstall first."
if [ -d "$state_dir/uninstall-finish" ] && [ ! -L "$state_dir/uninstall-finish" ]; then
  rmdir "$state_dir/uninstall-finish"
fi
# The origin selects the update feed. The verified installer also compares against the
# installed release even if the feed address changed. The address is recorded on success.
if ! out=$("$feed/$hostworker" -action verify-install -feed "$feed" -origin "$origin" -home "$home_dir" 2>&1); then
  die "подпись выпуска не проверена: $(printf '%s' "$out" | tail -n 1). Ничего не установлено." \
    "the signature of the release is not verified: $(printf '%s' "$out" | tail -n 1). Nothing was installed."
fi
result=$(printf '%s\n' "$out" | tail -n 1)
case "$result" in
  installed\ *) activated=1 ;;
  requested\ *) activated=0 ;;
  *) die "неожиданный ответ установщика: $result" "unexpected answer of the installer: $result" ;;
esac
release_dir=${result#* }

# The address is recorded by verify-install itself, under the state lock and only once the release is admitted and staged: a
# separate write here would leave a window in which the old release is pending and the new address is already recorded.

# The verifier installs the managed launcher at activation. For releases using
# an older verifier, create the entry if it is missing, never replace an owner's entry.
if [ ! -e "$bin_dir/breans" ] && [ "$activated" = 1 ]; then
  mkdir -p "$bin_dir"
  # The entry is checked right before the rename: a link or a folder there would take the shim somewhere else and leave no launcher.
  if [ -L "$bin_dir/breans" ] || [ -d "$bin_dir/breans" ]; then
    die "$bin_dir/breans is a link or a folder. Remove it and run the command again." "$bin_dir/breans is a link or a folder. Remove it and run the command again."
  fi
  # mktemp creates the file exclusively under a random name inside bin/; the copy writes only into that new file, and
  # the rename replaces the entry itself, never a file that a link points to.
  shim_tmp=$(mktemp "$bin_dir/.breans.XXXXXX") || die "не удалось создать файл в $bin_dir." "could not create a file in $bin_dir."
  cat "$home_dir/versions/$release_dir/shim.sh" > "$shim_tmp"
  chmod 755 "$shim_tmp"
  mv -f "$shim_tmp" "$bin_dir/breans" || { rm -f "$shim_tmp"; die "не удалось установить $bin_dir/breans." "could not install $bin_dir/breans."; }
fi

if [ "$legacy" = 1 ]; then
  # The old bin/hostworker and bin/hostpair stay where they are. A session that started before this update still runs
  # them by their absolute path (the approval hook and the agent command of the terminal), so moving them would break it.
  say "Программа установлена на новой раскладке. Старые программы bin/hostworker и bin/hostpair оставлены на месте для открытых сессий. Работающий исполнитель продолжит со старой версией: программа обновится при следующем перезапуске. Перезапустите, когда агенты не работают: $bin_dir/breans restart" \
    "The program is installed in the new layout. The old bin/hostworker and bin/hostpair stay in place for open sessions. A running worker continues with the old version; the program is updated at its next restart. Restart it when no agent is working: $bin_dir/breans restart"
elif [ "$activated" = 0 ]; then
  say "Новая версия программы записана. Она установится, когда исполнитель освободится (агенты сейчас заняты). Перезапускать ничего не нужно." \
    "The new version of the program is recorded. It is installed when the worker is free (agents are busy now). Nothing needs a restart."
else
  say "Программа установлена: версия $release_dir." "The program is installed: version $release_dir."
fi

# --- the secret identity of this computer ----------------------------------------------------
if [ -f "$computer_dir/orch-url" ]; then
  # Each follow-up autostart command takes its own lock and checks pairing again.
  exec 9>&-
  if [ -f "$computer_dir/identity.next" ] && [ -n "${BREANS_CONNECT:-}" ]; then
    "$bin_dir/breans" connect </dev/null
    exit $?
  fi
  if [ -f "$computer_dir/vault.key" ]; then
    say "Для защиты прежнего подключения выполните: $bin_dir/breans secure" "To protect the legacy pairing run: $bin_dir/breans secure"
  fi
  if [ -z "$local_feed" ] && [ "$legacy" = 1 ]; then "$bin_dir/breans" autostart refresh >/dev/null 2>&1 || true; fi
  if [ -z "$local_feed" ] && [ -f "$home_dir/$restore_mark" ]; then
    if [ "$activated" = 1 ] && "$bin_dir/breans" autostart on; then rm -f "$home_dir/$restore_mark"; else
      say "Автозапуск не включён. Включите его командой: $bin_dir/breans autostart on" "Autostart is not on. Turn it on with: $bin_dir/breans autostart on"
    fi
  fi
  say "Локальное состояние: $bin_dir/breans status" "Local status: $bin_dir/breans status"
  say "Этот компьютер уже подключён. Чтобы подключить его заново, выполните: $bin_dir/breans reset" \
    "This computer is already connected. To connect it again, run: $bin_dir/breans reset"
  exit 0
fi
rm -f "$home_dir/$restore_mark"
if [ ! -f "$computer_dir/identity.json" ]; then
  ( umask 077
    mkdir -p "$computer_dir"
    chmod 700 "$computer_dir"
    [ ! -e "$computer_dir/machine/machine-key.json" ] && [ ! -e "$computer_dir/vault.key" ] || die "Сохранились прежние ключи. Проверьте подключение." "Existing keys found. Check the pairing."
    if [ ! -f "$computer_dir/host-id" ]; then
      [ ! -e "$computer_dir/machine/device-key.json" ] && [ ! -L "$computer_dir/host-id" ] || die "Не найден идентификатор компьютера." "Missing computer identifier."
      suffix=$(LC_ALL=C tr -dc 'a-z0-9' </dev/urandom | head -c 6)
      printf 'my-computer-%s\n' "$suffix" > "$computer_dir/host-id"
    fi
  )
  "$bin_dir/breans" generate >/dev/null || die "не удалось создать ключ компьютера. Проверьте доступ к системному хранилищу ключей." \
    "could not create the key of this computer. Check access to the operating system key store."
fi
exec 9>&-

# The one command of the page carries an install token (BREANS_CONNECT) and the machine address: the program then connects by
# itself and the owner confirms the code in the browser (D-177). It is run with no input, so that it cannot read this script from
# the pipe. When it fails, the manual way below stays: the line to paste into the page.
if [ -n "${BREANS_CONNECT:-}" ]; then
  say "" ""
  say "Подключаем компьютер к странице «Breans — My Computer»…" "Connecting the computer to the page \"Breans — My Computer\"…"
  if "$bin_dir/breans" connect </dev/null; then exit 0; fi
  say "" ""
  say "Автоматическое подключение не удалось. Подключить компьютер можно вручную: скопируйте строку ниже на странице «Подключить компьютер» (раздел «Вручную»)." \
    "The automatic connection did not work. You can connect the computer by hand: paste the line below on the page \"Connect a computer\" (section \"By hand\")."
fi

say "" ""
say "Готово. Скопируйте строку ниже целиком и вставьте её на странице «Подключить компьютер»:" \
  "Done. Copy the line below as a whole and paste it on the page \"Connect a computer\":"
say "" ""
cat "$computer_dir/identity.json"
say "" ""
say "Ключ компьютера остался у вас в $computer_dir и никуда не отправляется." \
  "The key of this computer stays in $computer_dir and is never sent anywhere."
say "После подключения исполнитель запускается в фоне. Управление: $bin_dir/breans status" \
  "After pairing, the worker starts in the background. Manage it with: $bin_dir/breans status"
