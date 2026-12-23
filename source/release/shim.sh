#!/bin/sh
# BREANS_MANAGED_LAUNCHER=1
# Breans — My Computer entry point on this computer (IMPL-059 B15b, IMPL-084 phase 5): ~/.local/share/breans-my-computer/bin/breans.
#
#   breans start          run the worker and keep it running: a restart after exit 75 (a release was switched),
#                                a retry after 5 seconds while a new release is pending, and, after three starts that did
#                                not confirm it, a request for a newer signed release (the program has no downgrade: the
#                                release stays current, the failure is logged, and the start is tried again). Each worker
#                                runs in its own process group, which is ended before any retry or exit, so a failed start
#                                leaves nothing behind
#   breans <command>     run a command of the current program (status, stop, uninstall, enroll, update, ...)
#
# A signed activation refreshes this stable entry, which runs current/breans.sh with BREANS_HOME set.
# The release state is in state/ (pending, and per feed origin rejected and max-serial in state/origins/<id>/, D-175). A crash between the steps of a switch (see
# personalupdate.Activate) is finished or undone here before anything starts. A step that cannot write its record
# stops the start with exit 1 and nothing is started; the service manager tries again. The sh shim has no fsync: the
# records it writes are followed by sync(1), and the program fsyncs its own steps.
set -u

me=$0
case $me in
  */*) ;;
  *) me=$(command -v "$me") || { echo "breans: cannot find this program" >&2; exit 1; } ;;
esac
while [ -L "$me" ]; do
  target=$(readlink "$me")
  case $target in
    /*) me=$target ;;
    *) me=$(dirname "$me")/$target ;;
  esac
done
home=$(cd "$(dirname "$me")/.." && pwd -P)
export BREANS_HOME=$home
state=$home/state
versions=$home/versions

log() { printf 'breans: %s\n' "$*" >&2; }

lock_descriptor() {
  if command -v flock >/dev/null 2>&1; then flock -n "$1"; else lockf -st 0 "$1"; fi
}

# valid_cand NAME: a version directory name <12 hex>-<serial>.
valid_cand() {
  case "$1" in *[!0-9a-f-]*) return 1 ;; esac
  printf '%s\n' "$1" | grep -Eq '^[0-9a-f]{12}-[1-9][0-9]*$'
}

# link_name NAME: the version directory name that the link ~/.../NAME points at; empty when it is missing.
link_name() {
  t=$(readlink "$home/$1" 2>/dev/null) || t=
  printf '%s' "${t##*/}"
}

# swap_link NAME DIRNAME points the link NAME at versions/DIRNAME by renaming a new symlink over it. GNU mv needs -T
# to replace a symlink to a directory; BSD mv needs -h.
swap_link() {
  tmp=$home/.$1.tmp
  rm -f "$tmp"
  ln -s "versions/$2" "$tmp" || return 1
  if mv --version >/dev/null 2>&1; then
    mv -fT "$tmp" "$home/$1"
  else
    mv -fh "$tmp" "$home/$1"
  fi
}

# write_state FILE TEXT replaces a state file through a temporary file in the same directory.
write_state() {
  tmp=$state/.$1.tmp.$$
  printf '%s\n' "$2" > "$tmp" && mv -f "$tmp" "$state/$1"
}

# sha_text TEXT prints the first 16 hex digits of sha256 over TEXT (no trailing newline).
sha_text() {
  if command -v sha256sum >/dev/null 2>&1; then printf '%s' "$1" | sha256sum | cut -c1-16
  elif command -v shasum >/dev/null 2>&1; then printf '%s' "$1" | shasum -a 256 | cut -c1-16
  else printf '%s' "$1" | openssl dgst -sha256 | sed 's/^.*= //' | cut -c1-16
  fi
}

# serial_dir sets sdir to the directory that holds max-serial and rejected for the feed origin of the pending release (p_origin,
# set by read_pending), else of state/origin: an install of another server records its address before it applies its
# release, so the pending release of the old server must not be settled with the records of the new one. The
# serial is kept per origin (D-175), so that a computer can move between servers while a rollback within one server stays
# refused. The id is the one personalupdate computes: sha256 of the address in lower case without a trailing slash, 16 hex
# digits. Without state/origin the records are state/ itself (a computer that was never installed from a feed address).
# It returns 1 when the id cannot be computed.
serial_dir() {
  sdir=$state
  o=${p_origin:-}
  if [ -z "$o" ]; then
    [ -f "$state/origin" ] || return 0
    o=$(head -n 1 "$state/origin")
  fi
  o=$(printf '%s' "$o" | tr -d ' \t\r' | tr 'A-Z' 'a-z')
  o=${o%/}
  [ -n "$o" ] || return 0
  id=$(sha_text "$o")
  case $id in
    ????????????????) ;;
    *) return 1 ;;
  esac
  case $id in *[!0-9a-f]*) return 1 ;; esac
  sdir=$state/origins/$id
}

# write_in DIR FILE TEXT is write_state for a file of another directory.
write_in() {
  tmp=$1/.$2.tmp.$$
  printf '%s\n' "$3" > "$tmp" && mv -f "$tmp" "$1/$2"
}

# clear_pending removes the pending record and the origin that goes with it.
clear_pending() {
  rm -f "$state/pending" && rm -f "$state/pending-origin"
}

# read_pending sets p_label, p_serial and p_count from state/pending, and p_origin from state/pending-origin ("<label> <serial>
# <origin>") when that line names this release, else empty; it returns 1 when no release is pending.
read_pending() {
  p_origin=
  [ -f "$state/pending" ] || return 1
  read -r p_label p_serial p_count < "$state/pending" || return 1
  case $p_serial$p_count in
    ''|*[!0-9]*) return 1 ;;
  esac
  if [ -f "$state/pending-origin" ]; then
    read -r po_label po_serial po_origin < "$state/pending-origin" || true
    if [ "${po_label:-}" = "$p_label" ] && [ "${po_serial:-}" = "$p_serial" ]; then p_origin=${po_origin:-}; fi
  fi
  return 0
}

# complete_version NAME succeeds when versions/NAME is a directory, not a link, with a complete marker that is a regular
# file, not a link (a link would name a file outside the program's directory).
complete_version() {
  [ -d "$versions/$1" ] && [ ! -L "$versions/$1" ] && [ -f "$versions/$1/complete" ] && [ ! -L "$versions/$1/complete" ]
}

# recover finishes or undoes a switch that a crash interrupted (personalupdate.Activate, N4). The program has no downgrade
# (D-191): current never moves back to an older release, so a pending release that is rejected and already current
# stays current and only its pending record goes. A pending release with a complete directory is rolled forward:
# max-serial is written and the write is checked and synced, and only then is current switched. A pending release with an
# incomplete directory is dropped together with that directory. It returns 1 when a step cannot be done; the caller then
# starts nothing.
recover() {
  read_pending || return 0
  cand=$p_label-$p_serial
  if ! valid_cand "$cand"; then
    clear_pending || return 1
    return 0
  fi
  serial_dir || { log "cannot tell the feed address of $cand; it is not started"; return 1; }
  if grep -qx "$p_serial" "$sdir/rejected" 2>/dev/null; then
    if [ "$(link_name current)" = "$cand" ]; then
      log "$cand is rejected but is current; the program has no downgrade, so it stays and a newer release replaces it"
    fi
    clear_pending || return 1
    return 0
  fi
  if [ "$(link_name current)" = "$cand" ]; then
    return 0
  fi
  if complete_version "$cand"; then
    m=$(cat "$sdir/max-serial" 2>/dev/null) || m=0
    case $m in ''|*[!0-9]*) m=0 ;; esac
    if [ "$m" -lt "$p_serial" ]; then
      (umask 077; mkdir -p "$sdir") && write_in "$sdir" max-serial "$p_serial" && sync || { log "cannot record serial $p_serial; $cand is not switched to"; return 1; }
    fi
    swap_link current "$cand" && sync || { log "cannot switch to $cand; it is not started"; return 1; }
    log "finished the switch to $cand"
  else
    clear_pending || return 1
    rm -rf "$versions/$cand" "$versions/$cand.partial" || return 1
    log "dropped the unfinished release $cand"
  fi
  return 0
}

# forward_update asks the program for a newer signed release (breans update, the program of the current release). A release
# that does not start cannot be left by a rollback: the program has no downgrade, and the server admits only the release of
# its feed. A newer release is staged and switched by the program itself (personalupdate.Activate); recover then finishes
# what a crash left of that switch. A failure is logged and is not fatal: the next try asks again.
forward_update() {
  log "looking for a release newer than $cand"
  BREANS_SHIM=1 sh "$home/current/breans.sh" update >&2 || log "no newer release could be installed now"
  recover
}

# count_start runs before each launch while a release is pending. It counts the start. After three starts that did not
# confirm the release it does not roll back, whatever last-good holds: the release stays current, the failure is logged
# once, and a newer signed release is asked for at once and then about once a minute (every 60th count, the retry pause
# being 5 seconds). It returns 1 when a write or the recovery after a newer release fails, and then nothing is started: the
# pending record stays, and the next try repeats the step.
count_start() {
  read_pending || return 0
  cand=$p_label-$p_serial
  [ "$(link_name current)" = "$cand" ] || return 0
  n=$((p_count + 1))
  write_state pending "$p_label $p_serial $n" || { log "cannot count the start of $cand; it is not started"; return 1; }
  if [ "$n" -le 3 ]; then
    return 0
  fi
  [ "$n" -ne 4 ] || log "$cand did not start three times; it stays current, because the program has no downgrade"
  if [ "$n" -eq 4 ] || [ $(( (n - 4) % 60 )) -eq 0 ]; then
    forward_update || { log "cannot finish the switch to a newer release; nothing is started"; return 1; }
  fi
  return 0
}

# stop_group PGID ends what a worker left behind after it exited: every process of its process group, that is the worker
# and the processes it started without a group of their own. TERM first; the group gets up to BREANS_SHIM_STOP_WAIT
# seconds (5 by default) to end, then KILL reaches what did not stop. A group with no members is not an error. The model
# CLI runs of a worker have groups of their own; the worker ends those itself at its next start (cmd/hostworker groups.go).
# The group is named as -PGID without "--": dash rejects "--" before a negative number ("Illegal number: -"), and then
# no signal would reach the group at all.
stop_group() {
  kill -TERM -"$1" 2>/dev/null || return 0
  n=${BREANS_SHIM_STOP_WAIT:-5}
  while [ "$n" -gt 0 ] && kill -0 -"$1" 2>/dev/null; do
    sleep 1
    n=$((n - 1))
  done
  kill -KILL -"$1" 2>/dev/null || true
}

# supervise runs the worker in the foreground and keeps it running (see the header for the rules). The worker starts
# with BREANS_SHIM=1 and makes itself the leader of a process group of its own (cmd/hostworker, leadShimGroup), so
# that stop_group can end it together with what it started. The shim does not rely on job control: a shell without a
# terminal, as under launchd or systemd, gives its background jobs no groups (dash turns job control off there). The
# worker is stopped the same way before any retry, so that a failed start never runs beside the next one.
supervise() {
  stop=0
  child=
  # INT is forwarded as TERM: a background child of a non-interactive shell starts with SIGINT ignored, so an INT
  # sent to it would be lost. The worker stops the same way for either signal.
  trap 'stop=1; [ -n "$child" ] && kill -TERM "$child" 2>/dev/null' TERM INT
  while :; do
    count_start || exit 1
    BREANS_SHIM=1 BREANS_SHIM_TRACKED=1 sh "$home/current/breans.sh" start &
    child=$!
    rc=0
    while :; do
      wait "$child"
      rc=$?
      kill -0 "$child" 2>/dev/null || break
    done
    group=$child
    child=
    stop_group "$group"
    if [ "$stop" = 1 ]; then
      exit "$rc"
    fi
    if [ "$rc" -eq 0 ]; then
      exit 0
    fi
    if [ -f "$state/pending" ]; then
      log "the worker exited with $rc while a release is pending; starting again in ${BREANS_SHIM_PAUSE:-5} seconds"
      sleep "${BREANS_SHIM_PAUSE:-5}"
      [ "$stop" = 1 ] && exit 0
      continue
    fi
    if [ "$rc" -eq 75 ]; then
      continue
    fi
    exit "$rc"
  done
}

# An interrupted removal keeps only the active release's uninstall command
# available. Once its script is gone, removing the empty journal is enough.
if [ "${1:-}" = uninstall ] && [ ! -f "$home/current/breans.sh" ]; then
  selected=$(readlink "$home/current" 2>/dev/null) || selected=
  case "$selected" in
    versions/*) selected=${selected#versions/} ;;
    *) selected= ;;
  esac
  if valid_cand "$selected" && [ -d "$state" ] && [ ! -L "$state" ]; then
    quarantine=$state/uninstall-files
    if [ -d "$quarantine" ] && [ ! -L "$quarantine" ] &&
        [ -d "$quarantine/$selected" ] && [ ! -L "$quarantine/$selected" ] &&
        [ -f "$quarantine/$selected/breans.sh" ] && [ ! -L "$quarantine/$selected/breans.sh" ]; then
      exec sh "$quarantine/$selected/breans.sh" "$@"
    fi
    if [ -d "$state/uninstall-finish" ] && [ ! -L "$state/uninstall-finish" ]; then
      [ "$#" -eq 1 ] || { [ "$#" -eq 2 ] && [ "$2" = --yes ]; } || exit 2
      [ ! -L "$state/cli-change.lock" ] || exit 1
      umask 077
      exec 9<>"$state/cli-change.lock"
      lock_descriptor 9 || exit 1
      [ ! -e "$home/versions" ] && [ ! -L "$home/versions" ] || exit 1
      if [ -d "$quarantine" ] && [ ! -L "$quarantine" ]; then
        if [ -d "$quarantine/$selected" ] && [ ! -L "$quarantine/$selected" ]; then rmdir "$quarantine/$selected" || exit 1; fi
        rmdir "$quarantine" || exit 1
      fi
      sync || exit 1
      rm -f "$home/bin/breans" || exit 1
      log "local removal completed"
      exit 0
    fi
  fi
fi

if [ ! -f "$home/current/breans.sh" ]; then
  log "the program is not installed in $home; run the install command from the page \"Breans — My Computer\""
  exit 1
fi
case ${1:-} in
  # Local inspection and the consent prompt must not recover or switch a release.
  status|diagnostics|stop|reset|uninstall|help|--help|-h|'')
    exec sh "$home/current/breans.sh" "$@"
    ;;
  start)
    shift
    [ "$#" -eq 0 ] || { log "start takes no arguments"; exit 2; }
    [ -d "$state" ] && [ ! -L "$state" ] || { log "invalid update state directory"; exit 1; }
    # Record the launcher's process identity so stop can also find a foreground start.
    # Publish before checking the removal guard. If removal has begun, no worker starts.
    proc=$(LC_ALL=C ps -ww -p "$$" -o lstart= -o command=) || exit 1
    run_record=$(mktemp "$state/.shim-start.$$.XXXXXX") || exit 1
    trap 'rm -f "$run_record"' EXIT
    printf '%s\n' "$proc" > "$run_record" || exit 1
    [ ! -L "$state/removal.lock" ] && { [ ! -e "$state/removal.lock" ] || [ -f "$state/removal.lock" ]; } || exit 1
    previous_umask=$(umask)
    umask 077
    exec 8<>"$state/removal.lock"
    umask "$previous_umask"
    if ! lock_descriptor 8; then
      log "local removal or reset is in progress"
      exit 1
    fi
    exec 8>&-
    recover || exit 1
    supervise
    ;;
  update)
    [ ! -L "$state/cli-change.lock" ] || exit 1
    previous_umask=$(umask)
    umask 077
    exec 9<>"$state/cli-change.lock"
    umask "$previous_umask"
    if ! lock_descriptor 9; then
      log "an installation, update, reset or removal is in progress"
      exit 1
    fi
    recover || exit 1
    sh "$home/current/breans.sh" "$@"
    ;;
  *)
    recover || exit 1
    exec sh "$home/current/breans.sh" "$@"
    ;;
esac
