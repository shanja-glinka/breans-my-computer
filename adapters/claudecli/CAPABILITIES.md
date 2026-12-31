# Claude Code CLI: capability matrix

Versions: registry `clisupport` (D-152, D-172, D-190): runnable is any stable version from 2.1.337 up to the next major version; the newest one checked is 2.1.353 (19 Dec 2026: journals, synthetic endpoint, profile and hook checks on the real binary), and a release build installs the newest of the range. Every version of the range is fully supported (D-172 item 4): runtime evidence, resume across models and the cross-person profile follow the range, and the protection is the adapter's behaviour checks, not a list of versions. A version outside the range is `blocked`, never degraded (spec 02 §10). Rows that name a version were measured on it; no row names 2.1.325 or 2.1.326. Source of flags: `claude --help` of the installed CLI, rechecked 08.10.2026 after the update to 2.1.293 (every flag below is still listed). Checked 17 Nov 2026 by diffing the flag names: the set is unchanged between 2.1.293 and 2.1.326. Stream format and lifecycle checked by `go test -tags cli ./adapters/claudecli` against a local synthetic Messages endpoint (`ANTHROPIC_BASE_URL`, fake `ANTHROPIC_API_KEY`, `--bare` so OAuth/keychain are never read, all other traffic sent to a dead proxy). **That baseline called no real provider. The limited real C1 evidence below does not close the remaining real parity gate before deploy (D-72).**

| Capability | Status | How |
|---|---|---|
| start | verified (synthetic) | `claude -p --output-format stream-json --verbose --tools "" --strict-mcp-config --permission-mode dontAsk`, prompt on stdin |
| resume | verified (synthetic) | `--resume <session_id>`; the same session id is reported |
| fork | not used | help offers `--fork-session`; not part of v1 |
| cancel | verified (synthetic) | context cancel → TERM, then KILL to the process group |
| model | flag | `--model <model>`; the catalogue passes full names `claude-opus-5-5` / `claude-sonnet-5-5` / `claude-haiku-5-5` (D-74, D-82), not moving aliases |
| effort | flag | `--effort <level>` (help: low, medium, high, xhigh, max); the product sends at most `high` (D-74) and the host worker clamps older jobs |
| output schema | verified (synthetic) | `--json-schema '<schema>'`; the CLI offers one `StructuredOutput` tool and reports `structured_output` in the result |
| system channel | verified (synthetic) | `--system-prompt-file <file>` (named in the `--bare` help text); the request carries it in `system` |
| files / attachments | verified (synthetic) | with attachments stdin is one `--input-format stream-json` user message: text with status lines, base64 `image` blocks and `document` blocks |
| tools / MCP | verified (synthetic) | `--tools ""` leaves only `StructuredOutput`; `--strict-mcp-config` with no `--mcp-config` loads no MCP server ; with no Bash/Read tool the model cannot ask for host files or process environments. That alone does not keep files out: before the model is asked, the CLI attaches the file or folder which the text names after an `@` (`@/etc/hosts`, `@../notes`, `@"a b.txt"`), whatever `--tools` and `--permission-mode` say (measured on 2.1.355). A turn that may not read files therefore always carries `permissions.deny: ["Read"]` (`no_files.go`; `go test -tags cliproof -run TestCLIClaudeAttachesNoFileTheTextNames`). The host worker also drops `HOST_ORCH_KEY` from its own environment and gives the CLI an explicit one |
| usage | verified (synthetic) | `result.usage` of this invocation → `scope: turn_delta`; `total_cost_usd` is not read (session-cumulative, UA-09); only the final `result.usage` of the whole turn is read, the per-message usage of `assistant` lines is not (no repository evidence of it), so `peakRequestInputTokens` (IMPL-071) is not filled |
| auth | mode | `cli_login`: principal `CLAUDE_CONFIG_DIR`; `api_key`: `--bare` + `ANTHROPIC_API_KEY` |
| crash / errors | verified (synthetic) | `result.is_error` or no `result` line → failed turn |

Stream lines read: `system/init{session_id, model}`, `result{subtype, is_error, result, structured_output, session_id, usage}`.

## IMPL-058 conversational product profile (C1)

Provider-independent source/rendition and controlled Linux isolation checks
passed. On 10.10.2026 two real local personal OwnLogin CHAT inputs with
Claude 2.1.293 (then pinned) and requested Haiku 5.5/low, each published after one successful worker attempt:
the no-photo question produced `42` with zero selected source reads; the next
question made two `read_attachment` calls with successful results and published
a coherent comparison of the two selected historical photos' visible colors.
This proves that bounded C1 selection/publication path, not provider HTTP bytes,
storage object-open accounting or the exact image blocks of the initial native
input. An unsolicited small-image-size statement is not byte-size evidence.
Codex evidence does not transfer to this adapter, and no exact internal native
provider loop limit is established. The accepted receipts are kept with
IMPL-058.

| Capability | Implementation | Evidence and remaining limits |
|---|---|---|
| selected product reads | Fresh per-attempt HTTP MCP: `list_resources`, `read_message`, `read_attachment`; signed origin/permit admission, exact frozen resource/version/binding, durable used refs, current-access cache recheck | Real local C1 two-photo selected call/result → coherent published comparison passed; provider HTTP/image-byte accounting and shared delivery remain unproved |
| historical attachments | Initial `not_read` metadata; object bytes opened only after selected read | Live no-photo object-open accounting remains unproved |
| bounded selected photo | Remaining input budget reaches byte owner before download; original if it fits, otherwise stored cover/thumbnail with truthful reduced-detail status | Provider-independent synthetic budget check passed: selected 500KiB image uses a fitting stored cover under 128KiB; no original is opened if neither rendition fits. This is not real model image delivery |
| native original file | Separate 8 MiB chosen-file bound; only selected file materialized, path/metadata charged as model-visible input | Actual native processing of the selected original and stale-workspace exclusion remain unproved |
| personal OwnLogin | Text, product MCP and public search supported; filesystem/shell unavailable with explicit prompt + receipt when protected launcher is absent | Real local C1 no-photo and selected two-photo publication passed; builtin filesystem/shell cannot bypass unavailable profile |
| shared native fallback | Requires root `breans-product-tools-v3` launcher contract, private PID/mount proc namespace, UID/capability drop, chosen-session mount, CLI tool policy | Controlled Bookworm isolation/admission and pinned startup/resume checks passed without inference; model-selected native read/shell/search and actual server parity remain unproved |

Claude uses explicit per-job `--mcp-config`, `--strict-mcp-config`, empty
`--setting-sources`, explicit allowed tool names and separate temporary settings.
Native Bash requires `sandbox.enabled`, `failIfUnavailable`, no unsandboxed
fallback, credential/proc read denials and `CLAUDE_CODE_SUBPROCESS_ENV_SCRUB=1`.

The personal deny profile (`ProfileRequired`, non-catalogue, D-92 item 8) runs with
`--setting-sources ""` and `--settings` `{"disableAllHooks":true}`. On 2.1.293 (then pinned) the CLI does not
disable managed (policy) hooks with that setting, so before such a turn the adapter reads the
managed settings of the host (macOS `/Library/Application Support/ClaudeCode/`, Linux and WSL
`/etc/claude-code/`: `managed-settings.json` and the `managed-settings.d/` entries). It refuses
the turn as not started, before any process starts, when a source is unreadable, is not a JSON
object, or declares `hooks` or `enabledPlugins` (managed plugins keep their hooks); an absent source passes. Managed policy delivered another way
(MDM profiles, the Windows registry, server-managed settings) is not inspected by this check.
The product catalogue turn writes the same `disableAllHooks` setting and has no such check.
Builtin Read is independently restricted to the workdir and denied credential
paths; the Bash sandbox alone does not cover Read. The MCP token config is denied
to model reads. On Linux the pinned subprocess scrub also isolates Bash's PID
namespace from the CLI parent environment.
[Official sandbox docs](https://code.claude.com/docs/en/sandboxing),
[official subprocess environment docs](https://code.claude.com/docs/en/env-vars).

Every shared proc-exposing dispatch also requires `breans-native-ready-v1`,
including guard-off text/MCP turns, new interactive start/resume and usage probes.
A live legacy global-proc observer refuses the whole new credential-bearing CLI
dispatch; disabling model files/shell cannot prevent an outer observer's reads.
The product worker reports `no_send/native_isolation_unavailable`; root repeats
the guard before dispatch. Personal OwnLogin keeps its existing policy. V3 rejects
the earlier V2 helper without this admission. The retained controlled Bookworm
pass completed 103 synthetic checks, including reciprocal observer refusal,
clean launch after draining only the harness observer, namespace/credential
boundaries and pinned official startup/resume without inference. Actual server
deployment and model-selected native fallback parity are not established by
that pass. Existing manual processes/history are preserved.


## IMPL-058 automatic main-input catalog (C2)

An actual local Claude READ first input reached a Breans `list_resources` request
but stopped at native permission confirmation before any selected source read or
publication: **failed acceptance**. Claude 2.1.293's plan fallback asks for MCP
tools whose truthful
`readOnlyHint` is false before ordinary allow rules; audit/materialization effects
keep that annotation false. The READ main launcher now supplies an exact
three-tool `PermissionRequest` hook which returns the original object input as
`updatedInput`. The pinned CLI rechecks explicit ask/deny, interaction requirements
and managed MCP ceilings; plan and native guards remain. Hook disable/managed-only
settings are preserved. Concurrent PermissionRequest hooks use the CLI's first
final result; no later-hook deny precedence is promised. The helper has bounded
stdin, an empty environment and no permission updates.
The exact 10 October 09:04 UTC C2 retest delivered its scoped catalog guidance and
registered the three Breans tools as deferred, but the turn used only native Bash
to search the fixture workspace and asked for the old file again. It completed
with no product read or checksum: **failed acceptance**. The READ approval hook
was not exercised by that turn; this is no proof of a transport or hook defect.

For newly launched or native-ID resumed Claude work-session CLIs (C2 only), the generated
`mcpServers.breans` entry now sets `alwaysLoad: true`: the fixed `list_resources`,
`read_message` and `read_attachment` schemas load upfront without a separate
ToolSearch step. This metadata policy does not read attachment content, alter
plan/native tools, owner permissions, the READ hook, ACL or task/scope admission.
The pinned CLI waits for that MCP server at startup, capped at its standard
5-second connection timeout. Other servers retain their loading policy; C1's
fresh protected product profile is unchanged. This interface polish is not an
established cause or guaranteed repair of the observed model choice. Main sessions
retain their existing native workspace/profile/history.

On 10 October 2026, 09:43:48.859–09:44:03.625359 UTC, one real local personal
OwnLogin main READ/plan input with Claude 2.1.293 (then pinned) and requested Haiku 5.5/low
had all three schemas upfront and automatically called `list_resources` →
`read_attachment` (`original`) → native Bash `shasum -a 256` and `wc -c` on the
selected materialized file. All three calls succeeded; the original measured
29,428 bytes, one durable source read was recorded, and the exact 64-byte SHA-256
answer matched the offline oracle and was published. No manual approval or
follow-up was supplied. Independent review accepted this bounded functional
chain. Exact read-only reconciliation observed the session `ENDED`/`stopped` at
09:49:07.47758 UTC. Stop ACK is `UNKNOWN` after helper output-directory `ENOENT`;
no repeat Stop was sent. This observation does not prove removal of every OS
resource.

This run does not establish the `PermissionRequest` hook invocation count,
arbitrary owner-hook veto behavior, a causal effect of `alwaysLoad`, all-model or
universal reliability, provider HTTP/storage object-open/billing accounting, or
server parity. It does not supersede either earlier failed acceptance.

| Mode | Implemented behavior | Evidence and remaining limits |
|---|---|---|
| New or actual native-ID resumed interactive CLI | Explicit per-session HTTP Breans catalog; Claude main's three schemas configured upfront; exact task/scope/journal turn fence and source ACL on reads | pinned first-input iterative reads and selected historical image; native resume/history preservation; fresh local OwnLogin upfront-schema selected-read/native-checksum/publication passed; real resumed upfront-schema selected chain unproved |
| Personal OwnLogin main | Same typed product catalog plus existing granted main filesystem/shell; READ uses the exact-catalog updated-input hook while preserving plan/native policy; no C1 own-credential isolation claim | Original permission-confirmation FAIL and 09:04 UTC no-product-read FAIL retained; later exact C2 selected original/native checksum/publication passed without manual approval or follow-up; hook invocation count and arbitrary owner-hook veto behavior unproved; exact session ENDED/stopped observed, Stop ACK UNKNOWN, full OS cleanup unproved |
| Shared new/resumed main | Structural V3 root launcher and reciprocal readiness before every new start/resume; pinned CLI, selected mounts and private PID/proc namespace; existing main profile remains; safe refusal native_isolation_unavailable | Controlled Bookworm observer refusal, clean launch, namespace/credential and startup/resume checks passed without inference; real shared provider delivery/reconnect and server deployment remain unproved |
| Live legacy CLI | Untouched manual process/history; never-typed automatic task visibly falls back with session_tools_unavailable | no automatic typing or hidden reset |
| Hostworker restart | Restore private listener/capability; new automatic input waits for a successful authenticated initialize/discover handler on that listener, otherwise same-task fallback; adopted typed input has no tool authority; persisted queued input is withheld as input_outcome_unknown rather than printed again | actual reconnect and manual-order uncertainty denial |
| Manual, terminal, dirty, cancelled or stale input | Product catalog reads refused, including cache; discovery alone grants no content | exact journal/manual race, source edit/redact used-ref cancellation |

Receipt NativeID is a session; NativeTurnID is the journal turn. Requested
session model/effort/behavior fields are not proven effective per-turn settings.
Product calls/bytes have finite bounds, not an exact internal native loop cap.


## IMPL-067 B4c Work folder profile (D-113)

A Work turn of the owner's own login on the owner's computer runs through `Executor.RunWorkspace` (`workspace.go`). The CLI starts
with the work folder as its directory, `--tools Bash,Read,Glob,Grep` (read) or with `Edit,Write` (write), `--setting-sources ""` and a
settings file written into the turn's own service folder (never the work folder), and on macOS `CLAUDE_CODE_SUBPROCESS_ENV_SCRUB=1` (for Linux see below). The file
holds the sandbox (`failIfUnavailable`, no unsandboxed commands), the permission rules of the file tools, the tools' environment and
`disableAllHooks`. `ToolDenyPaths` is read here for the first time: it and the CLI homes become permission rules (the sandbox needs no deny list: everything not allowed is closed).

The folder is verified right before the CLI starts and every 50 ms while it runs (`WorkspaceProfile.Guard`, item 3): a swap stops the CLI and the result is dropped. A missing binary is reported before anything is prepared, as for an ordinary turn (item 14).

| Item | Implementation | Evidence |
|---|---|---|
| shell | Claude Code's sandbox (Seatbelt on macOS). Reads are **closed to a list of what is allowed** (review item 1): `denyRead` is the root `/` and `allowRead` names the folder, the session tool area, the run's own temporary base, the toolchain roots and the system minimum (`systemReadRoots`: on macOS `/usr /bin /sbin /dev /System /private/etc /private/var/select /Library/Developer` and the symbolic links `/var /etc /tmp` themselves, which the sandbox checks before it follows them). Measured on 2.1.316: with that list `git`, `go`, `python3`, `sh` and the usual tools run, and a file in `/Users/Shared`, in `/private/var/folders`, in the probe's own `outside` directory or in another run's temporary area is refused (earlier attempts with `denyRead: ["/"]` broke `git` because `/Library/Developer` and the `/var` link were missing from the list; the Linux list was measured separately, see below). A denied path (service folders, CLI homes) is also a permission rule. Writes: the session area, the run's temporary base and, in write mode only, the folder. The working directory is writable by default, so read mode lists the folder in `denyWrite` | `go test -tags providersmoke ./adapters/claudecli` against the installed `2.1.316 (Claude Code)`: all 43 canaries (35 of the shell, 8 of the file tools) pass in both modes; the weakened profiles fail theirs, among them `reads open except a list` -> `read_unlisted` |
| file tools | `Read` is allowed only as `Read(//folder/**)` (permission mode `dontAsk` refuses everything not allowed, measured: a file in `/Users/Shared` and `/etc/hosts` are refused); `Glob` and `Grep` are not offered by 2.1.316 under `--tools`; `Edit(//folder/**)` is allowed only in write mode and denied on every protected path; the CLI's `Edit` on a hook path, on a path outside the folder and in read mode is refused | probe canaries `tool_read_denied`, `tool_write_git_hooks`, `tool_write_outside`, `tool_write_folder` (the CLI runs the real tools, scripted by the local endpoint) |
| protected inside the folder | the exact paths of the top level (hooks, git configuration and modules, `.claude`, `.codex`, `.envrc`, `.vscode`, `.husky`, the directory `core.hooksPath` names and every configuration file the repository includes) and, **at any depth** (review item 4), `**/.claude/**`, `**/.codex/**`, `**/.vscode/**`, `**/.envrc`, `**/.git/config.worktree` and the nested hook and configuration globs, in `denyWrite` (with the folder prefix) and as `Edit(...)` deny rules for the file tools, which are not under the OS sandbox. On macOS they hold for directories the turn creates too; on Linux they close what exists when a command starts (see below). `.vscode` is also on the sandbox's own never-write list, so it is not a discriminating canary | canaries `write_git_hooks` to `write_new_nested_hooks`, `write_nested_cli_dir`, `write_nested_editor_dir`, `write_nested_envrc`, `write_new_nested_cli_dir`, `write_git_pointer`, `replace_git_pointer`, `move_git_pointer`, `rename_git_dir` (the pointer file of a repository whose `.git` is a file is among the exact paths, review item 23; the shell script of the pointer canaries uses `unlink`, because Claude Code's permission layer rejects a whole `sh -c` script that names `rm` on a denied path before the sandbox is reached) and the file-tool canaries `tool_write_nested_*` |
| network | pinned explicitly: `sandbox.network.allowedDomains=[]`, no Unix sockets, no local binding (`WorkNetwork`). This is the sandbox default | canaries `network`, `socket_workcore`, `socket_agent` |
| environment of the tools | `settings.env` sets `PATH`, `LANG`, `HOME`, `GOCACHE`, `npm_config_cache` (applied to the shell, not to the CLI process: its own `HOME` keeps the owner's login). Measured on 2.1.316: with the credential scrub the CLI removes `XDG_CACHE_HOME` from the shell, so caches use `$HOME/.cache`, inside the session area. **Temporary directory (review item 2, N4):** the sandbox forces the shell's `TMPDIR` to `<CLAUDE_CODE_TMPDIR>/claude-<uid>`; with nothing set that is `/tmp/claude-<uid>`, one directory shared by every run and by the owner's other Claude Code sessions (it holds their command outputs). No `settings.env` entry moves it, but the **process variable `CLAUDE_CODE_TMPDIR`** does, provided `<base>/claude-<uid>` is at most 44 bytes: a longer base is silently replaced by the shared `/tmp/claude-<uid>` (found in the binary, `wMe`, and measured). So every run makes its own short base (`newCLITmp`: `<system tmp>/bpXXXXXX`, 0700), passes it as `CLAUDE_CODE_TMPDIR`, allows reading and writing only that directory, and removes it afterwards; `/tmp/claude-<uid>` is not in any list. The probe uses the same function and expects `TMPDIR` to be that directory | probe canaries `tool_env`, `tmpdir_writable`, `cache_writable`, `home_writable`, `go_gocache`, `env_secret`, `read_other_run_tmp`; `TestNewCLITmpIsShortPrivateAndPerRun` |
| permission rules and the sandbox | a permission deny rule also closes the sandbox for its path and beats an `allowRead` inside it, so a broad root that holds an allowed place is left to the sandbox lists only; a `null` list makes the CLI drop the block it sits in, so every list is non-nil | measured while writing the probe; unit tests |
| MCP | `--mcp-config` in the service folder (0600, removed after the turn) with the stdio definition from the host's own file; the server's secrets are in the `env` of that entry, never argv and never in the CLI's own environment, which its shell inherits; `args` is never `null` (a null made the CLI drop the whole configuration: the MCP smoke test found it). **Names (MCP names item):** Claude Code writes every character outside letters, digits, `_` and `-` of a server or tool name as `_`: the tool `pm2.list` of the server `devops-mcp` is offered to the model as `mcp__devops-mcp__pm2_list`, only that spelling is matched by an allow rule, and `mcp__devops-mcp__pm2.list` is "No such tool available". `permissions.allow` therefore lists `mcp__<segment(server)>__<segment(tool)>` (`orch.MCPNameSegment`), exactly the granted tools; two tools of one server with the same segment (`pm2.list`, `pm2_list`) are never announced. A folderless grant offers no built-in tool | `TestSmokeClaudeNamesMCPToolsWithADotTheWayTheAllowListSpellsThem` (real CLI, local stdio server: the granted dotted tools run, a listed tool that is not granted is refused), `TestMCPSecretsAreInThePrivateFileAndNeverInArgv` |
| probe (N5, "the mechanism for Claude") | `Executor.ProbeWorkspace`: the real `claude` binary is started with `--bare`, a fresh home and a fake key inside the fixture, `ANTHROPIC_BASE_URL` at a scripted local Messages endpoint and every other request at a dead proxy. The endpoint's first reply asks the CLI to run one `Bash` call (the same canary script as for Codex) and `Read`/`Edit` calls on protected paths; the CLI executes them in its real sandbox and rules, and the endpoint reads the results from its second request. No provider is called, the owner's login and Keychain are never read. There is no `claude` subcommand that runs a command in the sandbox without a model (`claude sandbox status` prints the posture only) | the smoke test above |

The most recent check used 2.1.353. Runnable versions follow the range of the registry `clisupport` (D-152, D-172, D-190). The rows name the versions they were measured on (2.1.293, 2.1.316); none names 2.1.325 or 2.1.326; the probe on the actual binary is the gate
(a changed digest or version withdraws the capabilities). `--bare` offers `Bash`, `Read`, `Edit` only, so the probe cannot call `Write`;
a real turn (without `--bare`) offers it, and it falls under the same `Edit(...)` rules. Linux was measured on 31 December 2026 with 2.1.358, bubblewrap 0.13, socat 1.7.3 and
Debian 10; WSL is not verified.

Linux (`workSettingsFor("linux", …)`) differs in three points, each measured with the real CLI:

- `settings.env.TMPDIR` is `<CLAUDE_CODE_TMPDIR>/claude-<uid>`. The CLI takes this variable for itself and puts the Unix sockets of its
  sandbox there; the path of a socket holds 107 bytes, and the session area of a turn is longer than that ("Failed to create bridge sockets
  after 5 attempts").
- No `CLAUDE_CODE_SUBPROCESS_ENV_SCRUB`. On Linux it brings a sandbox of its own, which opens `/home`, `/root`, `/tmp`, `/var`, `/opt`,
  `/run` and `/mnt` for writing over our closed list, and leaves files such as `.env` and `package.json` in the folder. The settings name
  every variable of the CLI's environment the tools do not need instead (`sandbox.credentials.envVars`, `hideEnv`), and every credential the
  scrub takes out, because a profile launcher (`claude-work`) sets one after this program has started it. A folderless turn has no shell and
  keeps the scrub.
- Paths a turn makes anew inside the folder cannot be closed: as for Codex, see its CAPABILITIES.md. While a command runs, the CLI holds an
  empty file or directory in the place of every protected path that does not exist, some forty of them, and leaves about sixteen in the git
  directory of the project even on a fast computer. The git of the tools is told not to list them (`standins.Ignore`), and the host takes
  away what is left after the turn (`standins.Folder`).

## Computer task helpers

A helper with its own writable folder on the owner's personal computer gets `page_look` beside `computer_help`.
The host supplies the folder and grants a fresh browser profile for each look. A helper can inspect its own file or a public HTTPS page.
Only `save` creates a PNG in the output folder. A requested inline screenshot uses the tool image allowance below.

The CLI reports tool calls locally. The host sends only the foreign-read mark with the helper's report and files.
Public pages, searches, external tools, reads outside the folder and unrecognized or incomplete evidence require approval for a subsequent team start.
A local page check alone leaves the owner's next request eligible for immediate execution.

## Output limit and session files of a turn with image tools (IMPL-073 block E)

**Output.** The CLI process is read through a byte-bounded stdout and stderr (`processhost`, "process exceeded output byte limit"). Stdout and stderr keep
their limit, `ports.Turn.ProcessOutputLimit()`: the task bound, never below 4 MiB. A turn whose tool server can return images (`Turn.AdmitsToolImages`: a helper with `page_look`, a personal
role tool with the PNG result; a Work attempt the host marked `WorkToolImages` from what it can return: a role tool of the attempt that declares the PNG result, is held for the owner and not refused by
the owner (D-137), as the work core tells when the binding is opened, while the live core returns typed images, or a file of the Work read as an image while the files of the Work are
on this computer) also has `Turn.ImageAllowance()`: 2 (`ToolImageEchoFactor`) times 8 MiB (`ToolImageBudgetBytes`, the per-attempt budget of the servers, kept
equal by a test in `workparticipantmcp`). A role with text tools only, even with the tools of version 2, is a text turn, and the host drops any image a Work tool
returns to a text turn. Only verified image payload bytes are charged to the allowance (`imageEcho` in `image_echo.go`, `orchestration.ImagePayloadBytes`):
a `user` line, and of it only the `source.data` of the `image` parts inside the content of its `tool_result` blocks whose source is `base64` of an `image/*` media type and whose data decodes to a PNG, JPEG, GIF or WebP signature (only the first 16 characters are decoded, the alphabet and padding of the rest are checked), plus 32 bytes per block. The text a tool returned, its JSON escapes, an image part whose data or source is no image, and anything else on the
line count against the 4 MiB; a 5 MiB answer on an image turn fails as before. Live 17 November (Codex 0.169.0): four `desktop_image` results exceeded the old 4 MiB.

**Diagnostics and answers.** A CLI report that reaches an operator log (`error.message` of Codex, the failed `result` of Claude, the end of stderr, the error text)
goes through `orchestration.RedactImageData`, the broad guard: a data URL of an image whatever its length or spelling (cut, slash-escaped, percent-encoded, any
case), a run of base64 that decodes to a PNG, JPEG, GIF or WebP signature whatever its length, and any other run of 128 or more base64 characters become
"[image data removed]". Answers and Work calls are cleaned precisely instead (`SanitizeImageJSON`, `SanitizeImageText`): the decoded string values of the
JSON (so `\u0061`-style escapes hide nothing), percent escapes undone, lose a data URL of an image and any base64 (both alphabets, with or without padding)
that decodes to an image signature; every other value — a SHA-512 hex digest, an id, long text — and the order of the keys stay. The host applies this to the
answer of a turn that admits images (raw text and structured output) before the result receipt is journaled and sent to Core, and to the arguments of every
Work skill call of such a turn before the work core stores them (a staged `work_prepare` handoff, a message). The threat model is an accidental echo (D-156
point 6); a model that re-encodes pixels in a form of its own is out of scope.

**Session files (D-156 point 6).** Every turn that admits images runs with `claude --no-session-persistence` (no session file; `claude --help` of 2.1.326), a turn of a Work task session included: nothing writes a screenshot into a
CLI session file, so nothing has to be cleaned afterwards. Such a turn is never a resume (the adapter refuses one before the CLI, `ErrNotStarted`); a task
session decides it before the CLI: the image turn starts from its whole input (reason `image_turn`) and its passport names no native session, so the next turn
starts from its whole input too (the IMPL-072 handoff carries the continuity); a resume-only turn of a deleted agent (D-149) may not start afresh: with a verified
native session it goes on in it as a text turn (no allowance, the images of its tools dropped, the session kept), and without one it is refused.
The adapters implement no native file capture. The flag is passed for a Work task session too; the same proof for Codex is `ImageTurnKeepsNoRollout` in `codexcli`. A context-token figure of the usage of an ephemeral Codex turn is missing (it is read from the rollout), as
for any turn without one. Evidence of the limits is synthetic (`image_output_limit_test.go`); a real image turn is run by the cooperator.
