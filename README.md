# Breans — My Computer

The client connects your Mac or Linux computer to Breans. You can give a personal assistant access to selected folders or let the computer agent run commands with your user permissions. The local Work core keeps state and results on the computer.

[Download the latest build](https://github.com/shanja-glinka/breans-my-computer/releases/latest) · [Build from source](BUILDING.md) · [CI checks](https://github.com/shanja-glinka/breans-my-computer/actions/workflows/client.yml) · [Report a problem](https://github.com/shanja-glinka/breans-my-computer/issues)

## Before you connect

The program runs with your user's permissions. For a first try, choose a separate folder with a copy of a project. Commands can change files. You confirm the connection in Breans. Once connected, the client runs in the background, tries to set up start on login and receives signed updates from the site you chose.

- Breans receives connection details, permissions, tasks and results. The selected model provider receives the material it needs to answer.
- The computer key, the Telegram session and the local Work database stay on the computer. The local socket trusts programs of the same OS user.
- If a GitHub action or a command on your computer was interrupted, you can explain what happened in your own words. The lead receives your reply. The program blocks another action of the same kind on that assignment until you confirm the outcome.
- WorkCore checks your permission in Breans before each run of another person's role command. If the check fails, the command stays off. Your own commands and Breans commands run without a consent request. `breans workcore tools refuse` followed by the command fingerprint blocks it on this computer even if you turned it on in Breans. `breans workcore tools allow` lifts the local block.
- When you give it a meeting link, the bot joins as a guest from this computer and participants can see it. Speech is recognized on the computer by default. On a managed Linux server the administrator can explicitly route this account to a private recognition service. Only use that mode if the server is trusted to process the audio. The model provider receives the transcript text that the assistant reads. Audio is deleted after recognition and the transcript is kept for 30 days. This needs the Work core enabled with `breans work on`; the first meeting needs a browser and speech packs. The local service downloads available packs on demand.
- In a Breans call, the host can copy an invitation from Participants and send it in their private chat with this computer’s agent. Ask the agent to take notes and confirm the request in the call. The link alone cannot join the room. The installed computer uses a separate, short-lived credential from the meeting tool. Its browser receives audio with end-to-end encryption and cannot publish media. Everyone in the call sees when notes are enabled. Stop notes from Participants to disconnect the listener.
- A long job of the assistant works in a folder of its own inside the program's state on this computer and goes on there after a restart, a provider limit or a lost connection. After a restart the program checks unresolved process groups every 30 seconds. A new run waits until the previous one has ended. Creating a document, editing a video or making a local commit in the job folder still lets the job continue automatically. Finished files come to the chat once. The folder stays for 14 days after the last run, and deleting the chat does not remove it earlier. Finished jobs that together take more than 5 GB go sooner, the oldest first, after at least a day.
- While an agent works, and for two minutes after, the program keeps the computer from falling asleep on its own. It needs no administrator rights and leaves the screen settings alone. A closed lid, the Sleep command and an empty battery still put the computer to sleep, and the work goes on when it wakes. On Linux the system may refuse the request; the work then runs without it.
- Screen viewing and input control need separate permissions. Frames pass through Breans in memory. See [data and permissions](BUILDING.md#data-and-permissions) for details.

### Unlocking the computer key

On a Mac the login Keychain must be unlocked. On Linux the client uses user credentials from systemd 256 or later. A visible TPM2 must participate in sealing. On systems without a TPM, a machine secret managed by systemd or an unlocked Secret Service with `secret-tool` provides software protection. If none is available, setup stops. A copied program folder cannot unlock the keys on another computer. A full backup of a software keystore or unrestricted commands running as your OS user can still expose credentials.

An activation command works once for five minutes. Confirm the code on the page within five minutes of starting the request. After that the client reconnects after sign-in without another code. If the keystore is unavailable, restore access before retrying.

If the installer asks you to migrate an older pairing, wait until current tasks finish and run `breans secure`. This prepares a replacement key and stops the worker. Use a fresh installation command from the same Breans site and confirm its code in the browser. The client preserves the computer's permissions and re-encrypts the Telegram session and local SDK keys before removing the old key. If interrupted, run `breans connect` to resume. The client checks the replacement key with the server even after the code expires. Keep the existing files until it succeeds.

If the old pairing was revoked, belongs to a project, or was never activated, use `breans reset` and confirm that the next pairing should inherit the local Telegram and provider logins. Reset seals these credentials before removing the old pairing. Revoke the old registration in Breans if it still exists. Then install again and confirm a new pairing for the same owner. Project access requires a fresh grant. If a new installation stopped after creating its key, repeat the install command to recover the public identity from that key.

## Download and verify

Choose one archive in the [latest release](https://github.com/shanja-glinka/breans-my-computer/releases/latest). Run `uname -m` to find the processor architecture. On a Mac with Apple Silicon choose arm64 even in a Rosetta terminal; `sysctl -n hw.optional.arm64` prints `1` on such a Mac.

| Computer | Archive name ends with |
| --- | --- |
| Mac with Apple Silicon | `darwin-arm64.tar.gz` |
| Mac with Intel | `darwin-amd64.tar.gz` |
| Linux on x86-64 | `linux-amd64.tar.gz` |
| Linux on ARM64 | `linux-arm64.tar.gz` |

The release page shows the serial, the build label and the verification command for that version. Also download the sources of the **same tag** and open a terminal in the extracted source directory. Verification needs Python 3.9+ and Go 1.27.2. On the first run Go downloads dependencies through the public proxy. Use `--offline` with a populated cache.

```sh
python3 -B verify.py ARCHIVE --release LABEL --serial SERIAL --extract verified
```

The command builds the verifier from source and checks the manifest signature, the label, the serial and every file for your system. It creates the new `verified` directory only on success. If it fails, stop. To check an archive for another computer, add for example `--target linux-arm64`.

**Where trust comes from.** Compare the serial and label with the Breans interface. By default the program uses the [public keys](trust/release-keys.json) from this repository. For an independent check, pass an already trusted list obtained separately with `--trust`. If the archive and the verifier come from a single source, you are trusting that source. `SHA256SUMS` helps detect a damaged download. The Breans signature covers the package contents. It does not indicate an Apple signature or macOS notarization.

After verification, install the client without `sudo`. Replace `BREANS_URL` with the address of the Breans site where you connect the computer.

```sh
sh verified/install.sh --local-feed "$PWD/verified" "BREANS_URL"
```

In Breans open My Computer, choose manual connection and follow the terminal prompts. The site address remains the source of updates. Check the computer and permissions before you confirm. Never send connection codes to anyone.

## Manage access

In the table, `breans` stands for the command path that the installer prints in the terminal. In a standard installation it is `$HOME/.local/share/breans-my-computer/bin/breans`.

| Action | Command |
| --- | --- |
| Show version, connection and state | `breans status` |
| Preview a support report | `breans diagnostics` |
| Start the worker | `breans start` |
| Stop until the next start | `breans stop` |
| Stop and disable start on login | `breans autostart off` |
| Enable or disable local Work on the next worker start | `breans work on` or `breans work off` |
| List devices waiting for approval and devices already approved | `breans devices` |
| Approve a waiting device after comparing its code | `breans devices allow CODE` |
| Forget an approved device and close its access | `breans devices forget CODE` |
| List folders and access levels | `breans folders` |
| Allow the assistant to read a folder | `breans folders allow PATH` |
| Allow edits and new files in a listed folder | `breans folders write NAME` |
| Restore read-only access | `breans folders readonly NAME` |
| Remove a folder from the list | `breans folders forget NAME` |
| Check or stop TailRemote on an Apple Silicon Mac with macOS 13 or later | `breans screen status` or `breans screen stop` |
| Check for and apply a signed update | `breans update` |
| Also prepare the release's copies of Codex and Claude Code | `breans update --cli` |
| Uninstall the program, with confirmation | `breans uninstall` |

To disconnect completely, revoke the computer in Breans and separately revoke permissions you no longer need in external services. A standard uninstall keeps projects and local Work data.

### Approve a device for full access

Connecting the computer to Breans and approving a device are separate decisions. The computer keeps its own list of approved devices.

1. On the device you want to use, request approval in Breans. Keep the device code in view.
2. Answer in one of two places.
   - **At the computer.** Compare the code on the device with the one in the Mac dialog or the waiting entry in `breans devices`. If you initiated the request and the codes match, choose **Allow** or run `breans devices allow CODE` with that code. On Linux use the terminal. The first device is always approved here.
   - **On a device you have already approved.** The computer agent writes about the request in its chat. Compare the code under the message with the one on the new device and choose **Allow** or **Decline**. The approved device signs the answer and the computer verifies it, so the server cannot answer for you.
3. From the approved device, open full access for the computer chat and choose its duration. Approval alone leaves access closed.

If you did not make the request or the codes differ, refuse it or leave it unanswered. A pending request expires after ten minutes. If the dialog times out, you can still approve a matching request while it appears as waiting. After an explicit refusal the computer blocks another request from that device for ten minutes.

Close access in the chat to stop the full-access agent session. When time runs out, the terminal disconnects but work already started by the agent can continue. If you lose a device, use `breans devices forget CODE` on the computer to withdraw its approval and close its access. Devices it approved stay approved: `breans devices` shows who approved each one, so check that you know them all.

### Personal assistants and the computer agent

On a Mac the assistant can ask you to choose a folder it may read. A separate dialog asks whether it may change and create files there. You can also use the folder commands above on either system. For `NAME`, use the name shown by `breans folders`. Choosing a project folder for Work is a separate step.

For document and spreadsheet edits in a personal chat, the `owner-files` skill uses the folder permissions above. A specific edit to a single file you name can take effect immediately. With several files, you review the proposed changes before applying them. The chat shows the difference and lets you undo a single change or the whole set. The computer keeps previous versions locally for up to 30 days, subject to a 1 GiB limit. Undo stops if the file has changed since the edit.

The computer agent runs Claude Code or Codex in your home directory. Opening access from an approved device lets it run commands and change files with your user permissions, including outside the listed folders. Breans cannot undo direct commands. Close access in the computer chat when you finish. Reading a message from another person in email or an attachment pauses commands until you give a new instruction or confirm the action.

### Search demand

The **Search demand** skill can work from a Wordstat table you provide. For live requests, use your own Yandex Search API account and store `YANDEX_SEARCH_API_KEY` in the computer registry. Add `YANDEX_FOLDER_ID` only if you need to specify a folder. Allow `searchapi.api.cloud.yandex.net` on both entries. Yandex bills your account for each lookup. Keep credentials out of chat and command arguments.

The skill proposes useful pages and visible internal links. Ask separately for changes to your site. Search rankings are never guaranteed. See the [Wordstat commands](guide/WORKCORE.md#wordstat-commands) for scope, limits and dates.

### Team trials

A trial starts in its own Git worktree at the project's current commit. Uncommitted changes in your folder stay there. Your computer keeps the trial and its attempt number across restarts. It blocks external actions, including service calls and dependency downloads. A check counts only when the last run tested the version the team accepted.

Keeping a team does not move its changes into your project. You can apply the result separately after keeping the team. When you keep or remove a team, the computer releases its trial worktree once the work has stopped and the result is safe on its branch. If it cannot safely save or remove files, the copy stays in place.

## Check an update

The worker checks for signed updates automatically. Run `breans update` for a manual check and `breans status` to see which version is running.

| Result | What to expect |
| --- | --- |
| `current` | No newer release was accepted. |
| `requested` | The update is ready. Let the worker finish and switch versions. If you requested `--cli`, repeat that command after the switch. |
| `installed` or `waiting` | The active version has switched. `waiting` means the program still needs to confirm the new version. |
| `deferred` | The update could not finish. The program reports when it can retry automatically. |
| `disabled` | This build has no built-in update verification key. Use a verified release for automatic updates. |

For commands, local dialogs and the checks that cover them, see [Trace a request](BUILDING.md#trace-a-request).

## Check the sources

This repository is where the program is developed. `hostpair` handles the connection, `hostworker` carries out tasks, `workcore` stores state and the journal, and `breans-speech` transcribes dictation, meetings and recordings. The code that the program has in common with the Breans server is copied into [`shared`](shared/README.md). A build for reading and testing does not connect the computer or include the Breans distribution configuration.

```sh
python3 -B build.py ../breans-bin --target linux/amd64
go test ./...
```

[Building](BUILDING.md) describes the folders, the tests and what the official release adds.

Omit `--target` to build all four variants. On each architecture CI runs a local project with the executor turned off. It checks that repeating one command creates one task, that text is preserved and that a stop still holds after a restart.

Official files are built in a separate Breans pipeline with release settings and signing. Before publishing, CI checks the official signed manifest, the installation scripts and the guide, runs the verified WorkCore on each system and checks the contents of the four archives again. A local build gets a different label, so byte-for-byte identical binaries are not claimed. `provenance.json` links the commit and tree of this repository, the public tag, the deployed version and the package hashes. It describes the release. The signed document is `release.json`.

- [Release scripts](release/) · [Install from an archive](release/INSTALL.md) · [WorkCore guide](guide/WORKCORE.md)
- [Go components and resources](SBOM.cdx.json) · [Upstream notices](UPSTREAM-NOTICES.json) · [Rust/WASM notices](wasm/README.md)

The code is published for review. Publication does not add a separate open-source license to Breans' own code. Third-party components are covered by their authors' terms.

## Feedback

During the beta, use the latest published release. In [Issues](https://github.com/shanja-glinka/breans-my-computer/issues) include the system, architecture, version and steps to reproduce. Remove personal data, codes and keys. For confidential reports use the [private channel](https://github.com/shanja-glinka/breans-my-computer/security/advisories/new).
