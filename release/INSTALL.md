# Install from a downloaded archive

The archive holds the programs for one platform (`hostworker`, `hostpair`, `workcore`, `breans-speech`), the commands, the WorkCore guide and signed data about additional tools. macOS and Linux on arm64 and amd64 are supported. Screen viewing needs a graphical session, a compatible desktop and OS permissions.

There are two independent ways to check an archive before anything from it runs:

- **By signature.** `verify.py` in the root of this repository checks the Breans signature. See [Download and verify](../README.md#download-and-verify).
- **By checksum**, with tools every system has. Get the exact SHA-256 of the archive from a channel you already trust, for example from the operator of your Breans site. A checksum from the same page as the archive only reveals a damaged download.

For the second way copy the following block, and put in the path of the archive, the checksum and the address of the site. The comparison ends before the archive is unpacked and before any Breans code starts.

<!-- verified-release-install -->
```sh
(
  set -eu
  umask 077
  archive='/absolute/path/to/release.tar.gz'
  expected_sha256='SHA-256 from the trusted channel'
  origin='address of the Breans site'
  printf '%s\n' "$expected_sha256" | grep -Eq '^[0-9a-f]{64}$' || {
    printf '%s\n' 'Set the trusted release SHA-256 as 64 lowercase hex digits.' >&2
    exit 1
  }
  case "$archive" in /*) ;; *) archive=$PWD/$archive ;; esac
  verified=$(mktemp -d "${TMPDIR:-/tmp}/breans-verified.XXXXXX")
  trap 'rm -rf "$verified"' EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM
  cp "$archive" "$verified/release.tar.gz"
  if command -v sha256sum >/dev/null 2>&1; then
    actual=$(sha256sum "$verified/release.tar.gz")
  else
    actual=$(shasum -a 256 "$verified/release.tar.gz")
  fi
  [ "${actual%% *}" = "$expected_sha256" ] || {
    printf '%s\n' 'Release SHA-256 mismatch. Installation stopped.' >&2
    exit 1
  }
  printf '%s\n' 'Release archive matches the trusted SHA-256.'
  mkdir "$verified/feed"
  unset TAR_OPTIONS
  tar -xzf "$verified/release.tar.gz" -C "$verified/feed"
  sh "$verified/feed/install.sh" --local-feed "$verified/feed" "$origin"
)
```

The checksum confirms the exact bytes of one archive, installer included. The installer then compares the files with the manifest and checks the Breans signature as usual. All of this happens on your computer. Connecting to an account needs the network, the printed public key and the command `breans enroll`.

The command shown on the site, confirmed in the browser, trusts the HTTPS address of the page and of the download. Every later update is accepted only with a valid signature. An installation from an archive also receives the mandatory updates from the given address after it is connected.
