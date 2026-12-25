# Breans — My Computer

The client connects your Mac or Linux computer to Breans. The assistant uses it to carry out tasks in a folder you choose, while the local Work core keeps state and results on the computer.

[Download the latest build](https://github.com/shanja-glinka/breans-my-computer/releases/latest) · [Build from source](BUILDING.md) · [CI checks](https://github.com/shanja-glinka/breans-my-computer/actions/workflows/client.yml) · [Report a problem](https://github.com/shanja-glinka/breans-my-computer/issues)

## Before you connect

The program runs with your user's permissions. For a first try, choose a separate folder with a copy of a project. Commands can change files. You confirm the connection in Breans. Once connected, the client runs in the background, tries to set up start on login and receives signed updates from the site you chose.

- Breans receives connection details, permissions, tasks and results. The selected model provider receives the material it needs to answer.
- The computer key, the Telegram session and the local Work database stay on the computer. The local socket trusts programs of the same OS user.
- When you give it a meeting link, the bot joins as a guest from this computer and participants can see it. Speech is recognized on the computer. The model provider receives the transcript text that the assistant reads. Audio is deleted after recognition and the transcript is kept for 30 days. This needs the Work core enabled with `breans work on`; the first meeting downloads about 780 MB of tools.
- Screen viewing and input control need separate permissions. Frames pass through Breans in memory. See [data and permissions](BUILDING.md#data-and-permissions) for details.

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
| Stop until the next start | `breans stop` |
| Stop and disable start on login | `breans autostart off` |
| Check for updates | `breans update` |
| Uninstall the program, with confirmation | `breans uninstall` |

To disconnect completely, revoke the computer in Breans and separately revoke permissions you no longer need in external services. A standard uninstall keeps projects and local Work data.

## Check the sources

This repository is where the program is developed. `hostpair` handles the connection, `hostworker` carries out tasks, and `workcore` stores state and the journal. The code that the program has in common with the Breans server is copied into [`shared`](shared/README.md). A build for reading and testing does not connect the computer or include the Breans distribution configuration.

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
