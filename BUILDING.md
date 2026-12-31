# Building Breans — My Computer

The build produces four programs. `hostpair` connects the computer, `hostworker` carries out tasks, `workcore` runs the local Work core and `speech` handles recognition. Installation renames `speech` to `breans-speech`. The speech command and the Go client come from one module pinned in `go.mod`. The service reports that module version. They target macOS and Linux on arm64 and amd64. Being able to build for a system does not by itself confirm that every function works there.

## Quick start

Use Python 3.9 or later and the exact Go version of `go.mod`. The result appears in a new directory outside the repository.

```sh
python3 -B build.py ../breans-bin --target darwin/arm64
```

Choose darwin/arm64, darwin/amd64, linux/arm64 or linux/amd64. Omit `--target` to build all 16 executables. Go downloads modules from the public Go Module Proxy and checks them against `go.sum`. Use `--offline` with a populated module cache. The build needs no account, no `.env`, no Breans server and no Telegram application variables.

In the output directory `BUILD.json` names the commit, the Go version, the targets, and the size and SHA-256 of every file, and `SHA256SUMS` lists the checksums. `WORKCORE.md` is generated from the `guide` inputs. Local builds are labeled `dev-source-…`. The official package adds trust keys, CLI and tool metadata, the Telegram application parameters and its own label, so its bytes differ.

## Where things are

| Folder | What it holds |
| --- | --- |
| `cmd` | The three local programs, and `personalclis`, which prepares the list of provider CLIs for a release |
| `app`, `domain`, `ports` | What the program does, its rules and the interfaces it needs |
| `adapters`, `platform` | Provider CLIs, files, SQLite, Telegram, the browser, meetings, video and other outside things |
| `shared` | A copy of the code that the program has in common with the Breans server, see [its README](shared/README.md). Do not edit it here |
| `release` | Installer, launcher, lifecycle commands, the official build recipe and their tests |
| `guide` | The WorkCore guide for local clients and the product requests it quotes |
| `ci`, `verify.py`, `trust` | Checks of this repository, verification of downloads and the public keys |
| `third-party`, `wasm` | Notices of the Go modules and of the SVG rasterizer |

The programs in `cmd` connect application services to adapters. The services in `app` use domain rules and call interfaces in `ports`. The [lint configuration](.golangci.yml) checks the import boundaries.

## Trace a request

Start with [the launcher](release/breans.sh) for an installed command. Its `help_commands` lists the available actions. The installer uses `hostpair` for enrollment. The worker keeps the connection open and can start the local Work core. The launcher checks the Work core against the signed release before running a `breans workcore` command.

| What you see | Where the decision happens | Check |
| --- | --- | --- |
| Computer enrollment code | [`installStart` and `installWait`](cmd/hostpair/install.go) request confirmation and finish enrollment with the computer key. | [Confirmation, expiry and recovery](cmd/hostpair/install_test.go) |
| **Allow** or **Don't Allow** for a device, `breans devices` | [`Book.Handle`](app/devicetrust/devicetrust.go) records a pending request and asks the [Mac dialog](adapters/devicedialog/devicedialog.go). [`devicesCommand`](cmd/hostworker/devices.go) reads and changes the same local list. | [Code shown, approval and refusal](app/devicetrust/devicetrust_test.go) |
| **Allow** or **Decline** on an approved device | [`Book.decide`](app/devicetrust/decide.go) verifies a [signed decision](domain/devicegrant/devicegrant.go) bound to the computer, the waiting key, the answer and a one-time challenge. The first answer counts and closes the Mac dialog. | [Forged, replayed and late answers](app/devicetrust/decide_test.go) |
| Open or close full access in a chat | [`Book.open`](app/devicetrust/devicetrust.go) verifies a [signed challenge](domain/devicegrant/devicegrant.go) bound to the computer, conversation and duration. [`WorkSessions.consent`](app/hostworker/worksession_devices.go) checks the active grant. | [Explicit closure and expiry](app/hostworker/worksession_devices_test.go) |
| **Choose the project folder** | [`serve.go`](cmd/workcore/serve.go) wires [`FolderRequests`](app/workruntime/folder_requests.go) to [`Dialog.Pick`](adapters/folderdialog/folderdialog.go). A typed path uses [`BrowseFolder`](app/workruntime/folder_browse.go) for completion. | [Picker replies and retries](app/workruntime/folder_requests_test.go), [path limits](app/workruntime/folder_browse_test.go) |
| Choose a folder the assistant may read, `breans folders allow` | [`deskRun.ask` and `allow`](cmd/workcore/desk_cli.go) accept a path from [`PickReadable`](adapters/folderdialog/folderdialog.go) or the terminal and check it before saving the permission. | [Allowed folders and file reads](cmd/workcore/desk_cli_test.go) |
| Allow edits and new files, `breans folders write` or `readonly` | [`askFolderWrite` and `folderWrite`](cmd/workcore/desk_change.go) handle the [Mac prompt](adapters/folderwritedialog/folderwritedialog.go) and local commands. [`newHostFileChanges`](cmd/hostworker/personal_role_runner.go) connects the worker's file change requests to the prompt. | [Write permission and prior read](cmd/workcore/desk_change_test.go) |
| View or control a screen | [`screenRequest` and `serveScreen`](app/hostworker/screen.go) check access and control. The launcher's `screen_command` manages the separate TailRemote app. | [View and control](app/hostworker/screen_test.go), [local setup](release/test_screen.py) |
| `breans update`, automatic updates | [`runPersonalAction`](cmd/hostworker/update.go) handles manual checks. [`startPersonalUpdates`](cmd/hostworker/personal_lifecycle.go) runs the background path. Follow [release selection](shared/internal/app/personalupdate/updater.go) through [activation and confirmation](shared/internal/app/personalupdate/activate.go). | [Local state](cmd/hostworker/personal_lifecycle_test.go), [`--cli` selection](release/test_update_cli.py), [signed package lifecycle](release/test_release_bundle.py) |

The device and folder dialogs use macOS. On Linux, compare the code in the terminal, use the [device and folder commands](README.md#manage-access) and enter a project path in Work. Screen setup requires Apple Silicon and macOS 13 or later.

## Local speech

The worker verifies the installed command against its own signed release and repairs it by digest when an older updater omitted it. It owns the service in a private `speech` directory under the worker state root. The Work core asks the worker to start the service before connecting. The service receives audio directly from the client. The first successful transcription retires only the previous <code>tools/meetings/2026.12.1</code> recognition set.

The executable ships without engines or models. The pinned catalogue fetches published engines and models on demand. The opt-in tests TestLiveDictation and TestLiveVoice use empty temporary homes. Run with -tags live and supply -speech.exe (the matching executable) and -speech.wav (a speech recording).

## Tests

To find a check, search for the action or state in the package from the table. For example, the access test checks that closing one conversation stops its full-access session while another conversation continues.

```sh
git grep -n 'ReasonDeviceConsent' -- 'app/hostworker/*_test.go'
go test ./app/hostworker -run '^TestClosingAnAccessEndsWhatItOpened$'
```

```sh
go test ./...
(cd release && python3 -B -m unittest discover -p 'test_*.py')
python3 -B -m unittest discover -s ci -p 'test_*.py'
python3 -B ci/check.py --target linux/amd64
```

Tests that need a real provider, a real browser or a real meeting have build tags and do not run by default. The checks that run the program together with the server are in the server repository, which is not public.

After a change of `go.mod` run `python3 release/inventory.py`, after a change of `adapters/videoengine/resvgwasm/Cargo.lock` run `python3 release/wasm_notices.py`. `ci/check.py` refuses outdated lists.

## Data and permissions

The owner confirms the computer's enrollment code in Breans. The computer keeps its own key and exchanges registration, permissions, tasks and results with Breans. Selected model providers receive the inputs they need for a turn. GitHub is handled by Breans. The Telegram integration connects to Telegram and keeps its session on the computer. WorkCore stores local Work state and results in SQLite. Its Unix socket trusts the OS user ID, so use trusted local clients. Role and project permissions govern access to the selected Work folder and to platform execution. Screen viewing and input have separate authorizations. Frames pass through Breans in memory and stay out of chat history and session logs. Stop the local worker, disable start on login, revoke the server registration and revoke external access separately. A standard uninstall preserves WorkCore data and user projects.

Process control needs `ps` with the `lstart` field (procps or procps-ng on Linux). The installed program synchronizes startup with `lockf` on macOS or `flock` on Linux. Background startup uses launchd or user systemd.

## Official releases

[Local builds](build.py) produce executables, the rendered WorkCore guide, checksums and build metadata. [CI](ci/check.py) checks inputs and build output and runs a [smoke test](ci/smoke.py) on a matching native target. For a public download, [the publisher](ci/publish.py) checks the signed feed and [the packer](release/pack-release.py) selects files for each target. The release notes are generated separately. Editing the repository README does not change the installation archive or its notes.

`release/build.sh` is the official recipe. It needs the lists of provider CLIs and tools (`go run ./cmd/personalclis`) and takes the release label from the deployment that will publish the package. Signing happens in the Breans pipeline. The archive tool takes an already signed feed, checks the selected files against its manifest and writes an archive. Signature trust and installation are checked separately on an approved package.

The CycloneDX 1.6 inventory is marked incomplete: it lists the linked Go modules and the embedded third-party video assets. The Rust toolchain and WASI system components, the provider CLIs, the desktop agent, ffmpeg, speech engine packs, models and voices are supplied separately.

## Contributions and support

For a change, describe the affected system and permission boundary and attach focused build or test results. For support, give the OS, architecture, build label or commit and short steps to reproduce. Remove credentials and personal content from logs. See the [home page](README.md#feedback) for reporting channels.
