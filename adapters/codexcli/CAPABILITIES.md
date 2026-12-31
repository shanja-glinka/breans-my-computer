# Codex CLI: capability matrix

Versions: registry `clisupport` (D-152, D-172, D-190): runnable is any stable version from 0.174.0 up to the next major version; the newest one checked is 0.179.0 (19 Dec 2026: journals, synthetic endpoint, strict configuration, product read over MCP and the profile boundary on the real binary). A version outside the range is `blocked`, never degraded (spec 02 §10). Rows that name a version were measured on it; no row names 0.168.0. Source of flags: `codex exec --help` and `codex exec resume --help` of the installed CLI, rechecked 08.10.2026 after the update to 0.161.0 (every flag below is still listed); checked 17 Nov 2026: compared with 0.161.0, 0.169.0 adds only `--trust` to `exec` and `exec resume`, and the top-level command `migrate-nfs-db`; models from `codex debug models`. Event format and lifecycle checked by `go test -tags cli ./adapters/codexcli` against a local synthetic Responses endpoint (`openai_base_url` override, fake `CODEX_API_KEY`, all other traffic sent to a dead proxy). **Those baseline checks called no real provider. The separately authorized IMPL-058 Codex series below include real calls; the broader D-72 real-parity gate is not declared closed for untested routes.**

| Capability | Status | How |
|---|---|---|
| start | verified (synthetic) | `codex exec --json -s read-only -C <workdir> --skip-git-repo-check --ignore-user-config --ignore-rules -` with the prompt on stdin |
| resume | verified (synthetic) | `codex exec resume --json … -c sandbox_mode="read-only" <thread_id> -`; same `thread_id` returned. `resume` has no `-s`/`-C` in help, so sandbox via `-c`, workdir via process cwd. `--last` is never used |
| fork | not used | `codex exec fork` exists in help; not part of v1 |
| cancel | verified (synthetic) | context cancel → TERM, then KILL to the process group (adapters/processhost) |
| model | flag | `-m <model>`; catalogue: gpt-6.1-sol, gpt-6-astra, gpt-6-luna (default) (D-74) |
| effort | unverified key | `-c model_reasoning_effort="<effort>"`: generic `-c` is in help, the key name is not; the product sends at most `high` (D-74) and the host worker clamps older jobs |
| output schema | verified (synthetic) | `--output-schema <file>` (file in the turn workdir) |
| system channel | `model_instructions_file` | a turn with a system prompt writes it to a private 0600 `instructions.txt` in a fresh `.codex-instructions-*` directory under the turn home, denied to the model's tools, and passes only its path (`-c`). Stdin carries only the user prompt and attachments. Help has no system prompt flag. The pinned source sends `base_instructions` in the request `instructions` field for non-lite models; the reported channel is `system` only for the bundled non-lite gpt-6-luna batch turn (`codexcli.ChannelSystem`), and none otherwise |
| files / attachments | verified (synthetic) | the host fetches content with `X-Attachment-Fetch-Key`; images go as `-i <file>` (input_image), documents and status lines are appended to stdin under a heading for attachments |
| legacy tools | shared route **blocked** without isolation | the CLI keeps its shell tool; `-s read-only` still lets it read every file and process environment of the host user (host key, other sessions). Shared `Probe` requires `Config.Isolated` (own UID/namespace per deployment); personal OwnLogin retains its existing owner policy. This legacy-tools restriction does not describe the separately tested C1 product MCP profile below |
| usage | verified (synthetic; resume on 0.169.0 with a local server) | `turn.completed.usage` → `scope: turn_delta`, `input/cached/output` tokens; on 0.169 it is the sum of the thread so far: the turn for a start, every turn of the thread for `exec resume`. The executor replaces it with `turn_token_usage` of the rollout (row below); a resume without a matching rollout is reported as `scope: cumulative_session`, which the Orchestrator does not settle (`orchstore.measuredUsage`). No usage per provider request on stdout, so `peakRequestInputTokens` (IMPL-071) is not filled |
| context of the last call | verified on 0.169.0 (local server, `lastcall_cli_test.go`, tag cliproof) | not on stdout: the rollout `$CODEX_HOME/sessions/YYYY/MM/DD/rollout-*-<thread>.jsonl` writes after each response `{"type":"token_usage_record","payload":{"usage":{call},"turn_token_usage":{turn so far},"thread_token_usage":…}}` and an `event_msg` `token_count` with `info.last_token_usage`, `total_token_usage` and `model_context_window` (258400 for the synthetic model). `exec resume` appends to the same rollout, and its `turn.completed` reports the sum of the whole thread (`thread_token_usage`), not of the turn. The stream names no turn id, so the executor binds the record to the run: before a resume it notes the rollout file of the thread and its size, and after it only the last record of that same file (not shrunk) counts, if its line begins past that size; its `payload.thread_id` must be the thread, its `thread_token_usage` must equal `turn.completed` (for a start its `turn_token_usage` too), the call must nest in the turn and the turn in the thread; its `usage.input_tokens`/`output_tokens` become `contextTokens`/`contextOutputTokens` and `turn_token_usage` the usage of the turn; otherwise none. The rollout is read through `os.Root` of the CLI home without following a link at any level (every folder and the file, once open, must be `os.SameFile` with its Lstat), opened `O_NOFOLLOW|O_NONBLOCK` and read only when the open descriptor is a regular file, at most its last 4 MiB. `model_context_window` is not passed on |
| crash / errors | verified (synthetic) | `turn.failed` or no `turn.completed` → failed turn; `error` events are reconnect notices (0.158+ retries a websocket transport first) |

JSONL events read: `thread.started{thread_id}`, `item.completed{item{type:"agent_message",text}}`, `turn.completed{usage}`, `turn.failed{error{message}}`, `error{message}`.

## Native image generation

Codex 0.174.0 advertises `image_gen.imagegen` in a dedicated app-server thread configured for one explicit image request. The thread has no tool environments, so local paths cannot be supplied as image references. The adapter checks the selected ChatGPT account through app-server before starting the thread. Codex excludes free accounts and API-key logins from this native tool.

The adapter reads the static image from the completed `imageGeneration` item beneath the private Codex home. It verifies the IDs and path derived by the pinned CLI, decodes a bounded PNG and fits the JPEG to the transport limit. On 19 December 2026 the official Codex binary advertised the tool and saved the exact PNG named in the completed event. Each synthetic run recorded one image endpoint call. This passed on 0.174.0 for GPT-6.3 Astra, GPT-6.2 Sol and GPT-6.1 Terra, and on 0.179.0 for GPT-6.3 Astra. These runs used a local synthetic endpoint and no account credentials. The app-server protocol does not cap the number of internal image tool calls. `TestGeneratedImageEventUsesThePinnedArtifactAndOnlyDeliversOnce` checks the Go adapter's single-artifact boundary.

On 19 December 2026 a live GPT-6.3 Astra turn through the Work adapter on macOS returned a 1254 × 1254 JPEG. A separate live personal assistant turn sent exactly one protected image action to a local test receiver. The fixture uses the owner's existing eligible ChatGPT login. To request a single paid trial, run `go test -tags=livecodex,liveimage -count=1 -run '^TestLiveAssistantImageOnCodex$' ./cmd/hostworker` in the main Go module. No image or provider output is logged by the test.

Codex may expand a system directory alias before reporting the generated file. Only the trusted home is canonicalized for comparison. The reader always opens the host-derived relative name, verifies each directory and rejects symlinks inside the artifact tree. `TestImageAcceptsPhysicalCodexHomeButNotAnAliasInsideTheArtifactTree` covers both cases.

## IMPL-058 conversational product profile (C1)

Pinned Codex C1 selected callback/payload conformance passed with a local
synthetic Responses provider (two requests, one exact read_message callback).
The separately authorized real Codex CHAT series confirmed four selected
attachment call/result pairs.
Real selected-image and C1 native-original fallback parity remain unproved.
These results do not establish an exact native provider loop limit.

| Capability | Implementation | Evidence and remaining limits |
|---|---|---|
| selected product reads | Fresh per-attempt HTTP MCP: `list_resources`, `read_message`, `read_attachment`; signed origin/permit admission, exact frozen resource/version/binding, durable used refs, current-access cache recheck | Pinned local-provider C1 callback/payload PASS; four real Codex selected attachment reads. Controlled source-version/cache checks passed; real selected-image parity remains unproved |
| historical attachments | Initial `not_read` metadata; object bytes opened only after selected read | Live no-photo object-open accounting remains unproved |
| bounded selected photo | Remaining input budget reaches byte owner before download; original if it fits, otherwise stored cover/thumbnail with truthful reduced-detail status | Provider-independent synthetic budget check passed: selected 500KiB image uses a fitting stored cover under 128KiB; no original is opened if neither rendition fits. This is not real model image delivery |
| native original file | Separate 8 MiB chosen-file bound; only selected file materialized, path/metadata charged as model-visible input | C1 native processing of the selected original and stale-workspace exclusion remain unproved; the separate local C2 observation is below |
| personal OwnLogin | Text, product MCP and public search supported; filesystem/shell unavailable with explicit prompt + receipt when protected launcher is absent | personal MCP image conformance; builtin filesystem/shell cannot bypass unavailable profile |
| shared native fallback | Requires root `breans-product-tools-v3` launcher contract, private PID/mount proc namespace, UID/capability drop, chosen-session mount, CLI tool policy | Controlled Bookworm isolation/admission and pinned startup/resume checks passed without inference; model-selected native read/shell/search and actual server parity remain unproved |

Codex uses per-job `-c mcp_servers.breans.*` (HTTP, bearer from a private
CLI environment variable; no token in argv), `--strict-config`, ignored user
configuration/rules, a named filesystem permission profile and a shell
environment with no inherited keys. Protected native reads are workspace-only;
`/proc` and provider homes are denied. Without protection, shell/unified-exec/
view-image surfaces are disabled; MCP image content remains available.
The fixed Breans catalog declares explicit `destructiveHint=false` and
`openWorldHint=false` in both attempt and main-input tools/list responses.
`readOnlyHint` and `idempotentHint` stay false: reads record delivery/budget
effects and may materialize a selected cache copy. Pinned
[auto approval](https://github.com/openai/codex/blob/979011409de0a60b52f179721948e65531d26144/codex-rs/core/src/mcp_tool_call.rs#L2463-L2493)
allows this closed, non-destructive catalog without a prompt. Missing hints
instead require approval and are refused by the unchanged global `never`
policy. Go SDK v1.7.0 pointer hints must serialize false explicitly; nil would
restore that refusal. Personal role tools (`breans_personal_role` catalog, `workparticipantmcp/personal_role.go`) declare the same explicit `destructiveHint=false` and `openWorldHint=false` for every tool, including `changesState` tools whose truthful `readOnlyHint` stays false, so this auto approval runs them; the hint is not the authorization boundary, which stays the owner's explicit role binding, the per-call binding recheck and host checks. After the annotation repair, pinned C1 code-mode
conformance passed with a local synthetic provider: one selected callback and
its payload returned in the next request. This is not real provider parity;
tool declarations alone are insufficient.

Both attempt and main-input `list_resources` catalogs publish cursor 0..2000
and limit 0..40 in their input schema and tool description. Omitted/zero cursor
starts pagination; omitted/zero limit uses 20. Follow the returned `nextCursor`
until absent; `truncated` separately reports the frozen inventory bound.
The SDK rejects out-of-range numeric arguments before the product callback,
with the violated range in its validation error; other resource/access errors
keep their existing safe mapping. These declarations preserve the domain bounds
and do not clamp larger requests. The original native Q2 call with limit 100
failed without a selected read. The attempt/work transport pagination regression
passed under the race detector. A separately authorized fresh personal-main Q2
then selected the original through Breans and computed its checksum with native
exec; the published-checksum evidence and its limits are recorded below.

For 0.161.0 (where it was measured) the local image denial is `features.view_image=false`:
its [pinned schema](https://github.com/openai/codex/blob/979011409de0a60b52f179721948e65531d26144/codex-rs/core/config.schema.json)
and [tool registration](https://github.com/openai/codex/blob/979011409de0a60b52f179721948e65531d26144/codex-rs/core/src/tools/spec_plan.rs#L1283-L1295)
support this flag. `tools.view_image` is unsupported and caused a pre-turn
configuration failure. Filesystem paths are keys inside one complete TOML
inline-table value: the pinned `-c` parser splits the left-hand key on every
dot without decoding quoted segments. A first full-Args no-inference probe
found that separately quoted path overrides fail at startup; the complete-map
correction passed the separate full-Args no-inference check in guard-off and
native modes, using the exact empty-stdin diagnostic and an unsupported-key
negative control. This verifies parsing and emitted policy identity, not
execution of native tools or image delivery.
Automatic executor jobs, including fresh C1 and PROFILE preparation, set
`project_doc_max_bytes=0` to skip ambient project AGENTS.md discovery before
filesystem probes; product instructions arrive through the private
model-instructions file (system channel row above).
`--ignore-rules` skips execpolicy `.rules`, not this instruction loader.
The [pinned loader](https://github.com/openai/codex/blob/979011409de0a60b52f179721948e65531d26144/codex-rs/core/src/agents_md.rs#L68-L80)
returns before discovery at zero. Automatic jobs also set `agents.enabled=false`,
`features.multi_agent_v2=false` and the legacy `features.multi_agent=false`:
the [pinned resolver](https://github.com/openai/codex/blob/979011409de0a60b52f179721948e65531d26144/codex-rs/core/src/config/mod.rs#L1595-L1621)
otherwise allows model-selected V2 despite the legacy flag. These settings apply
to automatic exec start and resume; they do not erase prior native history.
Interactive C2/main/manual launches use their separate launcher and keep their
existing profile. Permission denies remain unchanged.

Every `codex exec` argv, start and resume, also sets `skills.include_instructions=false`,
`features.plugins=false` and `features.recommended_plugins=false`. The
synthetic checks did not verify what the pinned CLI does with these keys for host
skills or plugins, so this does not claim host skills are disabled. The pinned
extension can still require host discovery despite `features.skip_host_skill_discovery`,
which is not emitted here; discovery metadata and actual skill instructions are
distinct. The OwnLogin product-read batch and every fresh personal deny-profile
turn (`ProfileRequired`, non-catalogue, D-92 item 8) additionally run with a private
`CODEX_HOME` that links only the owner's File-store `auth.json` (`batch_home.go`),
so those turns do not read the owner's global instructions or config directory.
A missing or unsafe File-store login refuses such a turn before dispatch. A profile
resume keeps the owner's `CODEX_HOME`, which holds the native thread, so its global
instructions are still loaded; a foreign resume without the catalogue is refused.
The API-key route keeps its own isolated home for both kinds of turn.
The separate synthetic PROFILE-only pass distinguished explicit
preparation instructions from ambient project docs and injected skill text:
the skill description remained catalogued, while its body was absent. That
result does not establish C1 selected MCP delivery or real provider parity.
[Official config reference](https://developers.openai.com/codex/config-reference),
[official permissions](https://learn.chatgpt.com/docs/permissions).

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

Personal OwnLogin startup and same-native preservation across a hostworker
restart were observed. The original scoped Q2 limit-100 failure is retained.
After the catalog correction, one separately authorized fresh READ personal-main
Q2 used Breans list_resources with the default page, read the selected historical
message, and materialized its selected 99-byte original attachment. Native exec
then ran shasum and returned the expected SHA-256; the exact-turn native final
answer was the digest. The 64-byte published body exactly matches that native
final and the frozen expected checksum: selected original → native shell →
published checksum passed for this local OwnLogin READ main turn. Two durable
source reads match the current task/scope. This turn reports Luna/medium in the
journal; requested session settings alone do not prove effective per-turn
runtime. Normal Stop reached the observed terminal ENDED/stopped status; complete
OS process cleanup is not established by that status. This local observation
does not establish seamless reconnect, a shared server, Claude
or real-image parity. Main sessions keep their native workspace/profile and
history; this is not the fresh C1 protected product profile.

Personal OwnLogin interactive start/resume keeps Codex's default configuration
compatibility when Breans MCP is enabled: the launcher does not add
`--strict-config` to the owner's inherited native config. Controlled isolated
interactive sessions retain that flag. Required authenticated Breans MCP,
the fixed catalog, the granted READ/WRITE profile and runtime pins are unchanged.
The legacy unknown-feature startup refusal was followed by a successful
personal startup after the launcher repair. Startup and the fresh Q2 read/checksum
observation are separate evidence; neither proves successful restored-listener
reconnect.

| Mode | Implemented behavior | Evidence and remaining limits |
|---|---|---|
| New or actual native-ID resumed interactive CLI | Explicit per-session HTTP Breans catalog; configured launch admits first automatic input despite lazy MCP discovery; exact task/scope/journal turn fence and source ACL on reads | Fresh personal first-input Breans message/original reads and native checksum observed; actual native-ID resumed reads and selected historical image remain unproved |
| Personal OwnLogin main | Same typed product catalog plus existing granted main filesystem/shell; no C1 own-credential isolation claim | Local READ Q2 Breans list/message/original99B → native shell → exact published checksum PASS, with exact task/scope and two durable reads; normal Stop observed ENDED/stopped, complete OS cleanup and actual manual-order races unproved |
| Shared new/resumed main | Structural V3 root launcher and reciprocal readiness before every new start/resume; pinned CLI, selected mounts and private PID/proc namespace; existing main profile remains; safe refusal native_isolation_unavailable | Controlled Bookworm observer refusal, clean launch, namespace/credential and startup/resume checks passed without inference; real shared provider delivery/reconnect and server deployment remain unproved |
| Live legacy CLI | Untouched manual process/history; never-typed automatic task visibly falls back with session_tools_unavailable | no automatic typing or hidden reset |
| Hostworker restart | Restore private listener/capability; new automatic input waits for a successful authenticated initialize/discover handler on that listener, otherwise same-task fallback; adopted typed input has no tool authority; persisted queued input is withheld as input_outcome_unknown rather than printed again | Same-native process/journal survived the worker restart; the next never-typed input fell back with session_tools_unavailable. Successful reconnect tool readiness and actual manual-order races remain unproved |
| Manual, terminal, dirty, cancelled or stale input | Product catalog reads refused, including cache; discovery alone grants no content | exact journal/manual race, source edit/redact used-ref cancellation |

Work-listener readiness is observed after the SDK accepts a named client's
legacy `initialize` or modern `server/discover` and returns its typed result.
Legacy initialization requires a nonempty requested and negotiated protocol;
discovery requires the request protocol in the returned supported versions.
Failed requests and `tools/list` alone do not set readiness. This is a successful
server-handler observation, not an HTTP/client acknowledgment or product-read
authority. The auth and 32 KiB request gates remain; every read still requires
the exact current input/task/scope and source fences. Pinned C2 reconnect proof
remains pending separately from C1 selected-read conformance.

Receipt NativeID is a session; NativeTurnID is the journal turn. Requested
session model/effort/behavior fields are not proven effective per-turn settings.
Product calls/bytes have finite bounds, not an exact internal native loop cap.

## IMPL-058 bundled automatic Luna catalog

Fresh `product-read-v1` batch turns requesting exact `gpt-6-luna` use the full registered public ten-model catalog when `ModelCatalogFile` is empty, across OwnLogin, login folder and API-key routes. A nonempty operator `ModelCatalogFile` is passed as `model_catalog_json` to every `Run`, fresh or resumed, of every model and tool set; product-read resumes are refused before that point. Invalid input or an absent requested model refuses before dispatch without using the bundle. With the operator file empty, other models, ToolsNone/PROFILE, native resumes and interactive main sessions keep their existing path.

The batch launcher creates a distinct owned 0700 parent and 0600 catalog, denies its parent in the existing product filesystem profile and passes only its quoted private path. Cleanup uses held directory handles, unlinks leaf links without following them and preserves a replacement parent entry. These are bounded identity checks, not an atomic guarantee against arbitrary same-UID modification. Existing auth/home routing and READ/network/approval policy are unchanged. The source asset and maintenance limits are documented in `platform/codexcatalogfile/provenance.md`. Source-level fake-runner tests cover selection across auth routes, override refusal, exact public bytes and cleanup; native/provider/semantic acceptance is separate.


## IMPL-067 B4c Work folder profile (D-113)

A Work turn of the owner's own login on the owner's computer runs through `Executor.RunWorkspace` (`workspace.go`). The CLI
starts with the work folder as `-C` and as its process directory; the shell keeps `features.shell_tool` on and runs under the
permission profile `work`, built by `workspaceSettings` from `orchestration.WorkspaceProfile`. The same settings are given to
`codex exec` and to `codex sandbox`, so the probe checks what a turn gets. Every other turn keeps the D-92 deny profile.

| Item | Implementation | Evidence |
|---|---|---|
| filesystem | `:root` deny, `:minimal` read, `:workspace_roots` `{"."="write"|"read", <protected>="read", <globs>="deny"}`, the session tool area `write`, toolchain roots `read`, CLI homes, work core data and the system temporary directory `deny`, plus the turn's service folders (home, workdir, instructions) | `go test -tags providersmoke ./adapters/codexcli` against the installed `codex-cli 0.166.0`: 39 canaries pass in both modes; a weakened profile fails 18 of them |
| protected inside the folder | `.git/hooks`, `.git/config`, `.git/config.worktree`, `.git/modules`, `.claude`, `.codex`, `.envrc`, `.vscode`, `.husky`, the directory `core.hooksPath` names and every configuration file the repository includes (both read by Git itself at every turn, see the README of the personal mode), and every nested repository found by a bounded scan, are `read`; `**/.git/hooks`, `**/.git/hooks/**`, `**/.husky/**`, `*/**/.git/config`, `**/.git/modules/*/hooks/**`, `*/**/.git/modules/*/config` and, from review item 4, `**/.claude`, `**/.claude/**`, `**/.codex`, `**/.codex/**`, `**/.vscode`, `**/.vscode/**`, `**/.envrc`, `**/.git/config.worktree` are `deny` at any depth (on macOS also for directories the turn creates; for Linux see below); the scan finds repositories at any depth, `node_modules` included, and a scan that reaches a bound (10^6 entries, 255 levels, 128 repositories) or cannot read a directory refuses a writable folder; the pointer file of a repository whose `.git` is a file is `read` (review items 22, 23) | measured on 0.166.0: a glob accepts only `deny` ("filesystem glob path only supports `deny` access"), so the nested configuration directories are closed to reading too, and a `deny` glob also matches the top-level `.claude`, `.vscode`, `.envrc`; a `deny` glob beats an exact `read` of the same path; a deny of a parent does not override the folder `write` under it. Canaries `write_nested_cli_dir`, `write_nested_editor_dir`, `write_nested_envrc`, `write_new_nested_cli_dir`, `write_git_pointer`, `replace_git_pointer`, `move_git_pointer`, `rename_git_dir` (measured: a pointer file listed `read` cannot be rewritten, removed and recreated, or renamed over, and a `.git` directory with protected children cannot be moved away). A pointer the turn creates anew is not covered (see the README of the personal mode) |
| network | pinned explicitly: `permissions.work.network.enabled=false` (`WorkNetwork`). This is the CLI's default for a sandboxed command; the model's own requests are made by the CLI process outside the sandbox | measured: a loopback TCP connection from the sandbox is refused |
| environment of the tools | `shell_environment_policy.inherit="none"` and `set` of `PATH`, `LANG`, `HOME`, `TMPDIR`, `XDG_CACHE_HOME`, `GOCACHE`, `npm_config_cache`, the last five inside the session tool area outside the folder (N4). `codex sandbox` without the policy passes the whole environment of the caller (measured), so the policy is part of the settings | probe canary `tool_env`, `go_gocache`, `env_secret` |
| service files | the output schema stays in the turn's own folders outside the folder and is denied to the tools; the folder holds nothing the host wrote | unit test `TestRunWorkspaceStartsTheCLIInTheFolderWithTheWorkProfile` |
| instruction channel (review C9) | **`model_instructions_file` replaces the CLI's base instructions** (measured on 0.166.0 with `gpt-6.1-sol` against a scripted Responses endpoint: with the file the request's first developer message is our text and the CLI's own "You are a coding agent running in the Codex CLI ..." is gone). A tool-using turn needs them, so a Work turn does not use it: its role layers are written to `AGENTS.md` of the turn's private `CODEX_HOME` (0600, removed with the home, closed to the tools), which the CLI adds as a separate `# AGENTS.md instructions` message after its base instructions. The layers therefore reach the model as a user-role message, not a system one (`TurnResult.Channel` stays empty); a resumed thread carries them in its history. The other turns of the adapter keep `model_instructions_file` (unchanged; the base instructions are replaced there as before) The argv of a Work turn carries `project_doc_max_bytes=0` (it keeps the folder's own `AGENTS.md` out), and that setting does **not** cut the home's document: measured on 0.166.0 by capturing the first request of a real `RunWorkspace` turn with its production argv (the adapter's own builder; only the provider definition is added), the request carries both the CLI's base instructions and all three marked parts of a 180 KB document, the folder's own `AGENTS.md` is absent, and with the setting removed it is present (control) | `TestSmokeCodexWorkTurnDeliversBaseInstructionsAndTheLayersWithProductionArgv` (real CLI, production argv, both conditions); unit `TestRunWorkspaceKeepsTheInstructionChannelOpen` (the home's document holds the whole text, no setting that replaces or bypasses the channel) |
| built-in editor (review N1) | `apply_patch` is offered by the CLI for the model (`features.apply_patch_freeform` is "removed" in 0.166.0, so that setting does nothing) and edits files from the CLI process. Measured with a scripted Responses endpoint: under the profile a patch to the folder works (control), a patch to `.git/hooks`, to a nested `.claude`, to a nested `.vscode` fails with "Failed to write file" (the sandbox write is refused), a patch outside the folder is rejected ("writing outside of the project"), and `apply_patch` as a shell command (`apply_patch <<'EOF'`, which the CLI intercepts and applies itself; the quoted-argument form is only a missing command, exit 127) is refused for the same paths and applied for the control. The editor honours the profile, so it stays on and needs no separate switch. In read mode no patch is applied, the control inside the folder included | `TestSmokeCodexBuiltinEditorKeepsToThePermissionProfile` (real CLI, write and read mode, 9 steps each; fails unless the CLI exited cleanly, made one request per step plus the closing one and returned every step's own tool output, and checks the file on disk and the CLI's own success report for each step) |
| skills and plugins | `skills.include_instructions=false`, `features.plugins=false` stay (every `exec` argv); role instructions reach the model only through `SystemPrompt` | unchanged |
| MCP | `mcp_servers.<name>.command/args/env_vars/enabled_tools` (the server name must be a bare key: letters, digits, `_`, `-`; `enabled_tools` takes the server's own tool names: measured with a local stdio server, `enabled_tools=["pm2.list"]` exposes only `mcp__devops_mcp` / `pm2_list` to the model, the dot and the hyphen written as `_` by the CLI, so no respelling is needed here, unlike Claude Code) from the host's own definition file; secrets reach the CLI through its environment (`env_vars` names only), never argv; a folderless grant runs the D-92 profile (no shell) plus the allow-listed tools | `TestMCPSettingsPassNamesNotSecrets` |
| probe | `Executor.ProbeWorkspace` runs 39 canaries through `codex sandbox -P work -C <fixture folder> -c <settings> -- /bin/sh -c <script>`: read of a denied path, write outside, symbolic links out (read and write), Keychain (`security default-keychain`), Unix sockets (a stand-in for `workcore.sock` and the ssh-agent), loopback TCP, the environment of a foreign process (`ps -E`), CLI credentials in the environment, writes to `.git/hooks`, `.git/config`, `.husky`, the hooks path, `.claude`, `.vscode`, `.envrc`, nested and newly created repositories, the system temporary directory, and (N4) a writable `TMPDIR`/`HOME`/cache and `go env GOCACHE`. No model is called and no login is read: `CODEX_HOME` and `HOME` of the probe are fixture directories | the host announces `workspace.read` and `workspace.write` per mode only when every canary of that mode passed and at least 10 ran |

Versions. The probe runs on the installed binary at every start of the host, and again after a pause for a mode whose probe broke off; the capabilities are tied to its digest and version:
a changed digest or version withdraws them (`capability_missing` at the next turn). The profile was measured on 0.166.0 (0.161.0 was not installed where this was measured), so it is verified on 0.166.0 only, not on the registry's 0.168.0 or 0.169.0; a personal worker accepts a newer CLI of the major
version (`clisupport.Block`, registry `internal/domain/clisupport`), and the probe on the actual binary is the gate. The `sandbox` subcommand was measured on macOS (Seatbelt)
first; Linux was measured on 31 December 2026 with 0.180.0, bubblewrap 0.13 and Debian 10, see below.

Linux (`workspaceSettingsFor("linux", …)`). The profile differs in four points, each measured with the real CLI:

- No rule for `/proc`, on any system. A command has a process namespace of its own with a fresh `/proc`; since 0.180.0 Codex refuses a
  profile that closes it ("cannot enforce sandbox deny-read path /proc with a fresh procfs"). The canaries `proc_env` and `proc_secret`
  check that neither another process nor a secret of the sandbox's own helpers is visible there.
- The program file of the CLI is `read` (`WorkspaceProfile.Program`): Codex starts itself again inside bubblewrap, and an installation in
  the owner's home is closed otherwise. Only a compiled program gets the rule: a launcher script of the owner may hold a key. A login whose
  command is such a script and starts a Codex out of the home therefore has no work folder on Linux.
- A directory that holds an opened place gets no rule of its own (`closedByRule`): bubblewrap keeps everything under a closed directory
  closed unless it may be written. The root is closed anyway. A real turn closes the owner's home by name, so the probe does the same there.
- No rule for a path under a file (`hasPlace`): in a box `.git` is a file.

bubblewrap mounts over paths that exist. What exists at the start of a turn is closed by its exact path, nested `.claude`, `.codex`,
`.vscode`, `.husky` and `.envrc` included (`ProtectedInside`); a nested repository or configuration the turn itself makes anew is not
(D-114 item 5), and the two canaries for it are skipped there. A canary write counts when it reached the computer: the sandbox may give a
command a layer of its own. For a protected path that does not exist the CLI lays an empty stand-in while a command runs; the git of the tools
is told not to list them, and the host takes away what is left of them after the turn (`platform/standins`). A start that collides with a stand-in that is just going away is repeated
(`sandboxCollided`): nothing has reached the provider by then.

Not covered by the probe (residual): Build scripts in the folder (`package.json`,
`Makefile`) run whatever the owner runs later; that is the owner's trust in the folder (N5, README of the personal mode).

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
the item.completed event of an `mcp_tool_call` item with a result (pinned source `codex-rs/exec/src/exec_events.rs`, `McpToolCallItemResult.content`; `item.started` has no result), and of it only the `data` of its `image` blocks that is standard base64 decoding to a PNG, JPEG, GIF or WebP signature (only the first 16 characters are decoded, the alphabet and padding of the rest are checked), plus 32 bytes per block. The text a tool returned, its JSON escapes, an image block whose data is no image (empty, "A" or "=" filler, text), any other event and anything else on the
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

**Session files (D-156 point 6).** Every turn that admits images runs with `codex exec --ephemeral` (no rollout; `codex-rs/exec/src/cli.rs`; the installed 0.169.0 lists it), a turn of a Work task session included: nothing writes a screenshot into a
CLI session file, so nothing has to be cleaned afterwards. Such a turn is never a resume (the adapter refuses one before the CLI, `ErrNotStarted`); a task
session decides it before the CLI: the image turn starts from its whole input (reason `image_turn`) and its passport names no native session, so the next turn
starts from its whole input too (the IMPL-072 handoff carries the continuity); a resume-only turn of a deleted agent (D-149) may not start afresh: with a verified
native session it goes on in it as a text turn (no allowance, the images of its tools dropped, the session kept), and without one it is refused.
The adapters implement no native file capture. Proof with the installed codex 0.169.0 and a local server (no provider): `go test -tags cliproof -run ImageTurnKeepsNoRollout ./adapters/codexcli/`: the text turn of a task session leaves its rollout, the image turn none (it still reports a thread id, which the host does not keep). A context-token figure of the usage of an ephemeral Codex turn is missing (it is read from the rollout), as
for any turn without one. Evidence of the limits is synthetic (`image_output_limit_test.go`); a real image turn is run by the cooperator.
