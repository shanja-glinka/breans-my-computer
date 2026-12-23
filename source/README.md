# Breans — My Computer client sources

This snapshot lets you inspect and build `hostpair`, `hostworker` and `workcore` in a separate directory. It contains the build inputs, the WorkCore guide, the installation and release sources and provenance records. The programs target macOS and Linux on arm64 and amd64. Being able to build for a target OS does not by itself confirm that every function works there.

## Quick start

Use Python 3.9 or later and the exact Go version in `SOURCE.json`. Place the source directory outside other projects and run this command in it. The result appears in a new sibling directory.

```sh
python3 build.py ../breans-bin --target darwin/arm64
```

Choose darwin/arm64, darwin/amd64, linux/arm64 or linux/amd64. Omit `--target` to build all 12 executables. Go downloads modules from the public Go Module Proxy and checks them against `client/go.sum`. Use `--offline` with a populated module cache. The build needs no Git, monorepo, service account, `.env`, access to a Breans server or Telegram application variables.

`SOURCE.json` records the snapshot kind, the Git tree and commit when available, the Go version and the targets. `DEPENDENCIES.json` lists the Go packages and inputs of each target, embedded resources and third-party module versions with checksums. `SHA256SUMS` covers the snapshot contents. The builder checks it before running Go and rejects changes, symbolic links and unlisted files. For a separate check use `shasum -a 256 -c SHA256SUMS` or `sha256sum -c SHA256SUMS`. Checksums reveal changed files. Confirm the origin of the list separately.

In the output directory `BUILD.json` links file sizes and SHA-256 digests with the source and release inventories, the Go version and the targets. `WORKCORE.md` is generated from the `guide` inputs. Its notes on verifying and installing the official package apply to the official release. Local builds are labeled `dev-source-…` or `dev-tree-…`. The official package adds trust keys, CLI and tool metadata, Telegram application parameters and its own label.

Process control needs `ps` with the `lstart` field (procps or procps-ng on Linux). The installed program synchronizes startup with `lockf` on macOS or `flock` on Linux. Background startup uses launchd or user systemd.

### Data and permissions

The owner confirms the computer's enrollment code in Breans. The computer keeps its own key and exchanges registration, permissions, tasks and results with Breans. Selected model providers receive the inputs they need for a turn. GitHub is handled by Breans. The Telegram integration connects to Telegram and keeps its session on the computer. WorkCore stores local Work state and results in SQLite. Its Unix socket trusts the OS user ID, so use trusted local clients. Role and project permissions govern access to the selected Work folder and to platform execution. Screen viewing and input have separate authorizations. Frames pass through Breans in memory and stay out of chat history and session logs. Stop the local worker, disable start on login, revoke the server registration and revoke external access separately. Standard uninstall preserves WorkCore data and user projects.

### Evidence, contributions and support

The `release` directory contains the exact installer, launcher, lifecycle script, signed-feed archive tool and the official build recipe from the selected tree. `RELEASE-SOURCE.json` records their roles, original paths, Git blob IDs and SHA-256 digests, including the shipped source of the CLI metadata tool. Use `build.py` for standalone source builds. The official recipe requires the monorepo and release inputs. The archive tool takes an already signed feed, checks selected payloads against its manifest and writes an archive. Signature trust and installation are checked separately on an approved package.

The snapshot contains a CycloneDX inventory of selected Go dependencies, embedded third-party video assets and release sources, an upstream notice inventory and file checksums. Review the notices and the complete distribution terms before shipping a package. For changes, document the affected platform and permission boundary and attach focused build or test results. For support, provide the OS, architecture, build label or snapshot identity and short reproduction steps. Remove credentials and personal content from logs. See the repository home page for beta support and reporting channels.

The CycloneDX 1.6 inventory is marked incomplete. The `wasm` directory next to the snapshot has its own Cargo dependency list and notices; that list does not cover the Rust toolchain or WASI system components. Provider CLIs, the desktop agent, ffmpeg, speech tools and voices are supplied separately and are not downloaded by the builder.
