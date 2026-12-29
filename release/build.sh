#!/usr/bin/env bash
# Builds the unsigned package of one «Breans — My Computer» program release (IMPL-059 B15a): hostpair, hostworker, breans-speech and workcore
# (the local Work core, IMPL-067 B5c) for darwin/linux on amd64 and arm64 (no CGO, reproducible paths, the release label
# embedded), plus the WorkCore guide payload, CLI metadata and installer scripts.
# Python 3 renders the guide from the product operations in guide/. Nothing here runs npm or signs.
#
#   release/build.sh [output-dir]
#
# RELEASE=<12 lowercase hex> is the label of the server deployment that will publish the package. Without it the label is
# the first 12 characters of the HEAD commit of this repository. The script checks the label itself. The default output is
# dist/<label>. The trusted keys are trust/release-keys.json unless PERSONAL_BUILD_MODE=dev and PERSONAL_DEV_TRUST_FILE
# name a development key file (see the trust block below).
# Next: the publisher signs the folder with the private key and puts it on the Breans site. Neither happens here.
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)

if [[ -n "${RELEASE:-}" ]]; then
  label=$RELEASE
else
  commit=$(git -C "$root" rev-parse HEAD 2>/dev/null || true)
  label=${commit:0:12}
  if [[ -n $(git -C "$root" status --porcelain 2>/dev/null || true) ]]; then
    echo "personal build: WARNING: uncommitted changes; label $label names the commit, not these files" >&2
  fi
fi
if [[ ! $label =~ ^[0-9a-f]{12}$ ]]; then
  echo "personal build: the release label must be 12 lowercase hex digits (got '$label'); build from a git checkout or set RELEASE" >&2
  exit 1
fi

# The trusted keys of the worker (IMPL-059 B15b) travel as a -X value, base64 of the key file: the release keys of
# trust/release-keys.json. A release build (the default, PERSONAL_BUILD_MODE=release) always uses that file and refuses
# PERSONAL_DEV_TRUST_FILE, even when it is set to an empty value. PERSONAL_BUILD_MODE=dev is the only way to replace the
# keys with another file: the feed of a development stand sets it, and a dev build says so.
# An empty list keeps updates disabled. The check runs before the output folder is touched.
mode=${PERSONAL_BUILD_MODE:-release}
case $mode in
  release|dev) ;;
  *) echo "personal build: PERSONAL_BUILD_MODE must be release or dev (got '$mode')" >&2; exit 1 ;;
esac
if [[ $mode == release ]]; then
  # A release holds the code of this repository only. A development build may take the shared code from a workspace file.
  export GOWORK=off
  if [[ -n ${PERSONAL_DEV_TRUST_FILE+set} ]]; then
    echo "personal build: PERSONAL_DEV_TRUST_FILE is refused in release mode; a development key file needs PERSONAL_BUILD_MODE=dev" >&2
    exit 1
  fi
  trust_file=$root/trust/release-keys.json
else
  if [[ -z ${PERSONAL_DEV_TRUST_FILE:-} ]]; then
    echo "personal build: PERSONAL_BUILD_MODE=dev needs PERSONAL_DEV_TRUST_FILE, the development key file" >&2
    exit 1
  fi
  trust_file=$PERSONAL_DEV_TRUST_FILE
  echo "personal build: DEVELOPMENT trust file $trust_file; this package must not be published as a release" >&2
fi
[[ -f $trust_file ]] || { echo "personal build: the trusted key file $trust_file is missing" >&2; exit 1; }

# Resolve integrity on a networked build host first. Validation below never contacts npm; the versions must still
# match clisupport. Keep the JSON outside the output directory, which this build clears.
cli_manifest=${PERSONAL_CLI_MANIFEST:-}
if [[ -z $cli_manifest || ! -f $cli_manifest ]]; then
  echo "personal build: set PERSONAL_CLI_MANIFEST to the JSON from: go run ./cmd/personalclis" >&2
  exit 1
fi
cli_manifest=$(cd "$(dirname "$cli_manifest")" && pwd)/$(basename "$cli_manifest")
(cd "$root" && go run ./cmd/personalclis -check "$cli_manifest")

tools_manifest=${PERSONAL_TOOLS_MANIFEST:-}
if [[ -z $tools_manifest || ! -f $tools_manifest ]]; then
  echo "personal build: set PERSONAL_TOOLS_MANIFEST to the JSON from: go run ./cmd/personalclis -tools" >&2
  exit 1
fi
tools_manifest=$(cd "$(dirname "$tools_manifest")" && pwd)/$(basename "$tools_manifest")
(cd "$root" && go run ./cmd/personalclis -tools -check "$tools_manifest")

out=${1:-$root/dist/$label}
mkdir -p "$out"
out=$(cd "$out" && pwd)
if [[ $cli_manifest == "$out/"* || $tools_manifest == "$out/"* ]]; then
  echo "personal build: PERSONAL_CLI_MANIFEST must be outside the output directory" >&2
  exit 1
fi
# The folder holds only this build's files (or a signed copy of them, which a rebuild replaces). Anything else stops
# the build, because signing would take it for payload.
while IFS= read -r -d '' entry; do
  name=${entry##*/}
  # The lock file that releasesign leaves in a signed folder is neither payload nor a reason to stop.
  if [[ $name == .release.lock ]]; then
    continue
  fi
  if [[ $name =~ ^(hostpair|hostworker|workcore|speech)-(darwin|linux)-(amd64|arm64)(-[0-9a-f]{16})?$ || $name =~ ^(cli|tools|workcore-guide)(-[0-9a-f]{16})?$ || $name == release.json || $name == release.json.sig || $name == breans.sh || $name == install.sh || $name == shim.sh ]]; then
    rm -f -- "$entry"
  else
    echo "personal build: $out holds $name; use an empty folder" >&2
    exit 1
  fi
done < <(find "$out" -mindepth 1 -maxdepth 1 -print0)

# embedded_label <binary> <variable>: 0 when the -X value reached the variable, 2 when the program does not declare it, 1 when it
# is declared but holds no -X value. The linker gives a -X string a data symbol (type D) and a corresponding .str symbol;
# a variable without the flag stays in bss (type B). The value bytes cannot be read with go tool nm, and a search for the
# label is no proof: Go embeds the VCS revision, which contains the commit.
embedded_label() {
  local symbols
  symbols=$(go tool nm -size "$1" 2>/dev/null) || return 1
  if ! grep -q " main\.$2$" <<<"$symbols"; then
    return 2
  fi
  if grep -q " D main\.$2$" <<<"$symbols" && grep -q " main\.$2\.str$" <<<"$symbols"; then
    return 0
  fi
  return 1
}

# The trusted keys of the worker travel as a -X value (see the trust block above): base64 of the key file.
keys_b64=$(base64 < "$trust_file" | tr -d '\n')
cli_b64=$(base64 < "$cli_manifest" | tr -d '\n')
tools_b64=$(base64 < "$tools_manifest" | tr -d '\n')

targets=(darwin/arm64 darwin/amd64 linux/amd64 linux/arm64)
cd "$root"
# Exercise the running worker's side of an upgrade before packaging any target.
# Both manual releases and GitHub use this path. A renamed or skipped test cannot pass the check.
(
  unset OPS_TELEGRAM_APP_API_ID OPS_TELEGRAM_APP_API_HASH
  # A caller can export the target of its own build. Run tests natively.
  GOOS=$(go env GOHOSTOS)
  GOARCH=$(go env GOHOSTARCH)
  export GOOS GOARCH
  checks=(
    TestWorkerNamesTheUpdateAndSlowsItsPoll
    TestAutoCheckWakesOnRefusal
    TestRestartWaitsForAssistantAfterCommandReturns
    TestSafeMomentNeverInterruptsARunningTurn
    TestSafeMomentSwitchesWhenIdleAndAsksForTheExit
    TestAssistantSessionsStopOnInternalRestart
    TestWorkerReadyAndRegistrationStatus
    TestConfirmWhenReadyNeedsReadyAndListener
    TestPersonalLoginRunsTheOwnCLIInTheOwnHomeWithoutInput
  )
  pattern=$(IFS='|'; echo "${checks[*]}")
  result=$(CGO_ENABLED=0 go test -trimpath -p 2 -count=1 -v -run "^($pattern)$" ./cmd/hostworker ./app/hostworker) || {
    printf '%s\n' "$result" >&2
    exit 1
  }
  for check in "${checks[@]}"; do
    if ! grep -q "^--- PASS: $check " <<<"$result"; then
      echo "personal build: missing upgrade check $check" >&2
      exit 1
    fi
  done
  echo "personal build: ${#checks[@]} upgrade checks passed"
)
speech_module=github.com/shanja-glinka/breans-speech
speech_version=$(go list -mod=readonly -m -f '{{.Version}}' "$speech_module")
[[ -n $speech_version ]] || { echo "personal build: missing speech module version" >&2; exit 1; }
for target in "${targets[@]}"; do
  os=${target%/*}
  arch=${target#*/}
  # workcore keeps its database in SQLite through a driver without cgo (github.com/ncruces/go-sqlite3), so it builds with
  # CGO_ENABLED=0 like the others.
  # This command lives in the same pinned Go module as the client linked into both consumers.
  CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -mod=readonly -p "${GO_BUILD_PARALLELISM:-4}" -trimpath \
    -ldflags="-w -X main.version=$speech_version" -o "$out/speech-$os-$arch" "$speech_module/cmd/breans-speech"
  for command in hostpair hostworker workcore; do
    flags="-w -X main.buildRelease=$label"
    if [[ $command == hostworker || $command == workcore ]]; then
      flags+=" -X github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/roletoolexec.desktopTrustedKeys=$keys_b64"
    fi
    if [[ $command == hostworker ]]; then
      # The Telegram application key of Breans (OPS_TELEGRAM_APP_API_ID, OPS_TELEGRAM_APP_API_HASH) travels as link-time values; never echo them.
      flags+=" -X main.buildTelegramAPIID=${OPS_TELEGRAM_APP_API_ID:-}"
      flags+=" -X main.buildTelegramAPIHash=${OPS_TELEGRAM_APP_API_HASH:-}"
      flags+=" -X main.buildTrustedKeys=$keys_b64"
      flags+=" -X main.buildCLIMetadata=$cli_b64"
      flags+=" -X main.buildToolsMetadata=$tools_b64"
    fi
    # No -s: it removes the symbol table that embedded_label reads (-w only drops DWARF).
    CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -p "${GO_BUILD_PARALLELISM:-4}" -trimpath \
      -ldflags="$flags" -o "$out/$command-$os-$arch" "./cmd/$command"
  done
done

cp "$root/release/install.sh" "$out/install.sh"
cp "$root/release/breans.sh" "$out/breans.sh"
cp "$root/release/shim.sh" "$out/shim.sh"
python3 -B "$root/guide/render-workcore-guide.py" "$root/guide/WORKCORE.md" "$root/guide/operations.json" "$out/workcore-guide"
# releasesign gives this payload its existing content-addressed name cli-<sha256[:16]>; Stage installs it as cli.json.
cp "$cli_manifest" "$out/cli"
cp "$tools_manifest" "$out/tools"
chmod 644 "$out/install.sh" "$out/breans.sh" "$out/shim.sh" "$out/cli" "$out/tools" "$out/workcore-guide"

# The label must be the value of main.buildRelease in each local command, or the program would report another release.
# A command whose source does not declare the variable only gets a warning (until IMPL-059 B15b declares it). A command
# that declares it must carry the -X value: the linker drops a variable that nothing reachable reads, so a declaration
# without a use fails the build here instead of shipping without the label.
for binary in "$out"/hostworker-* "$out"/hostpair-* "$out"/workcore-* "$out"/speech-*; do
  name=${binary##*/}
  if [[ ! $name =~ ^(hostpair|hostworker|workcore|speech)-(darwin|linux)-(amd64|arm64)$ ]]; then
    continue
  fi
  command=${name%%-*}
  if [[ $command == speech ]]; then
    if ! embedded_label "$binary" version; then
      echo "personal build: $name does not carry the speech module version in main.version" >&2
      exit 1
    fi
    continue
  fi
  status=0
  embedded_label "$binary" buildRelease || status=$?
  if [[ $status -eq 0 ]]; then
    continue
  fi
  if [[ $status -eq 2 ]] && ! grep -q '^var buildRelease ' "$root/cmd/$command"/*.go; then
    echo "personal build: WARNING: $name does not declare main.buildRelease, so release $label is not in it (until IMPL-059 B15b)" >&2
  else
    echo "personal build: $name declares main.buildRelease but the -X value for release $label is not in it (the variable must be read by the program)" >&2
    exit 1
  fi
done

# The hostworker must carry both Telegram link-time variables, empty or not: the linker drops a variable that nothing reads, so
# their presence proves the wiring. Only the symbol names are checked; the values are never printed.
for binary in "$out"/hostworker-*; do
  name=${binary##*/}
  if [[ ! $name =~ ^hostworker-(darwin|linux)-(amd64|arm64)$ ]]; then
    continue
  fi
  for symbol in main.buildTelegramAPIID main.buildTelegramAPIHash; do
    if ! go tool nm "$binary" | awk -v s="$symbol" '$NF == s { found = 1 } END { exit !found }'; then
      echo "personal build: $name does not carry the link-time variable $symbol" >&2
      exit 1
    fi
  done
done

count=$(find "$out" -mindepth 1 -maxdepth 1 -type f | wc -l | tr -d ' ')
echo "personal package: $count unsigned files for release $label in $out"
echo "next: the publisher signs $out for release $label"
