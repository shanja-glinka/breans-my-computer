# WorkCore client guide

This guide describes the local Work core interface shipped with the Agent Threads computer program. Read this file from the same version directory as the `workcore` binary you use. The installer switches the version directory as one unit; do not pair a binary with a guide copied from another release.

## What WorkCore provides

`workcore` is a local service for Work state, commands, receipts, and delivery. It stores that state in SQLite and exposes it through a local Unix socket. The CLI and the stdio MCP server use that socket; they do not open the database directly. WorkCore does not require a browser, a provider SDK, or a particular model client.

The default data directory is `~/.breans/workcore`. If the owner sets `WORKCORE_DATA_DIR` for a foreground service, its CLI or MCP clients must use that same directory. The data directory is separate from the Agent Threads program directory and is retained when the program is updated. An autostart service does not inherit `WORKCORE_DATA_DIR` from an interactive shell; if the variable is set only there, autostart uses `~/.breans/workcore`.

The local interface covers Works. It does not create an agent in the product catalog, expose Messenger conversations, list provider sessions or usage, or subscribe an external client to every product event. The installed guide includes the registered product operations for private agents, Messenger, product events, and accessible Work sessions and usage. Those operations use the authorized client’s product session.

## Start with the installed version

Use the stable launcher installed by Agent Threads, normally:

```text
$HOME/.local/share/breans-my-computer/bin/breans
```

If the owner installed into a custom home, use `<BREANS_HOME>/bin/breans`. Read the guide beside the active binary at `<BREANS_HOME>/current/WORKCORE.md`. The active binary is `<BREANS_HOME>/current/workcore`; the stable launcher verifies that binary against its signed release before it runs it.

Check the installed release and local protocol with:

```sh
<BREANS_HOME>/bin/breans workcore version
```

The command prints JSON with `release` and `protocol`. Keep the stable launcher and the active `current` path in the client configuration so program updates switch the executable and guide together.

## Connect an MCP client over stdio

Register the installed launcher as a stdio MCP server. MCP clients use different configuration file formats; the provider-neutral process fields are:

```text
command: <absolute path to BREANS_HOME>/bin/breans
args:    ["workcore", "mcp"]
```

Do not wrap the command in a shell that writes status text to stdout. Stdout carries MCP messages; diagnostics go to stderr. The launcher checks the active signed `workcore`, which then connects to the already-running local Work core. The MCP process does not start the service.

The server announces its tools through the normal MCP initialization and tool-list exchange. Read the advertised input schema for `work_command` before sending domain payloads. The current tool set is:

| Tool | Purpose |
| --- | --- |
| `work_register` | Register a Work with its owner, participants, representative, and limits. A participant may name an existing `agent_id`. This does not create an agent. |
| `work_rebind` | Move a Work bound to another computer to this one as the owner's explicit action. Requires the core running in `core` mode. |
| `work_command` | Apply one Work command: `accept_message`, `assign`, `ask`, `answer`, `delegate`, `propose_handover`, `accept_handover`, `accept_result`, `stop`, `confirm_stopped`, `clarify`, or `reconcile`. |
| `work_state` | Read a page of configuration and current item state. Text is represented by byte lengths; each item includes only its newest attempts and questions. |
| `work_messages` | Read a page of kept messages without their text. |
| `work_message` | Read the text of one kept message. |
| `work_item` | Read one item's goal text. |
| `work_question` | Read one question's text. |
| `work_result` | Read the text and evidence of one execution result by `execution_request_id`. |
| `work_wait_result` | Wait up to a bounded time for a known execution result, then return the same JSON response as `work_result` or a retryable timeout. |
| `work_history` | Read a page of an item's complete attempt, question, or dependency history. |
| `work_list` | List registered Work IDs. |

For example, the shape of a generic stdio configuration is:

```json
{
  "command": "/absolute/path/to/breans-my-computer/bin/breans",
  "args": ["workcore", "mcp"]
}
```

Pass `WORKCORE_DATA_DIR` only when the owner deliberately uses a non-default directory, and set it to the same value used by the running service. Do not copy the work database into a second directory to give a client separate access; this interface has no per-client database identity.

### Let a local agent post and read its inbox

The owner can give a scoped MCP client a grant for one registered Work and one existing agent participant. The sender and recipients must have a Work role so the notes can be included in their next attempt. For a local registration, name the role keys in the participant's `roles` field and its default in `default_role`.

First decide where the exchange should appear. A local-only Work stays on this computer. Access to a conversation on the Breans site needs a separate grant. For a Work, start by reviewing the proposed access.

```sh
<BREANS_HOME>/bin/breans workcore agent-grant preview \
  --work <WORK_ID> --participant <AGENT_PARTICIPANT_ID> \
  --recipients <TEAMMATE_ID> --read-inbox \
  --credential-file <NEW_PRIVATE_FILE>
```

Check `local_only`, `participant_id`, `agent_id`, the recipients and any creation limits in `requested`. Preview accepts the same options as `issue`. It creates no file and leaves existing access unchanged. Preview describes membership at `config_revision`. It does not lock the team. Review the identities and permissions again if the team changes.

Once the owner agrees, replace `preview` with `issue` and keep the reviewed options. Only `issue` checks current permissions and replaces any earlier grant for that participant. Use `mcp_args_after_issue` with the Breans launcher on the same computer. Send one permitted test message, check its author and reply, and keep `revoke_args` for ending access. Keep the credential contents out of chat.

The following broader example also allows a broadcast and a request to one recipient. Review those extra permissions with `preview` before using them.

```sh
<BREANS_HOME>/bin/breans workcore agent-grant issue \
  --work <WORK_ID> --participant <AGENT_PARTICIPANT_ID> \
  --recipients <TEAMMATE_ID>,<SECOND_TEAMMATE_ID> --broadcast --read-inbox \
  --wake-recipient <TEAMMATE_ID> \
  --credential-file <NEW_PRIVATE_FILE>
```

The example grants broadcast to the listed recipients, reading of messages addressed to the agent and requests to one teammate. Omit the corresponding options for a narrower grant. The launcher writes the secret only to the new private file. Pass its path, rather than its contents, to the client's MCP configuration.

```json
{
  "command": "/absolute/path/to/breans-my-computer/bin/breans",
  "args": ["workcore", "mcp", "--agent-credential-file", "/absolute/path/to/private-credential.json"]
}
```

This server offers `work_agent_post` and `work_agent_inbox`. The client posts text as the granted agent by providing a `recipient_id` or setting `broadcast` when allowed. A note does not open a new inbox. Set `request: true` with the one permitted wake recipient to open its ready Work inbox or reuse its existing one. The recipient takes on the request only if it accepts it. The usual Work admission and executor still decide if an attempt can run. Repeat an uncertain post with the same `command_id` and arguments. The receipt persists across core restarts and credential renewals for the same agent in the same slot. A replacement agent can use its own command IDs. An inbox read needs `--read-inbox` and includes only messages addressed to the agent after the grant was issued. Save `next_after_seq` after processing and pass it as `after_seq`. Reading leaves the Work attempt's inbox cursor untouched. Issuing a credential again starts its inbox at the new grant's position. A Work revision change revokes the previous grant, even if the owner later restores that revision.

```sh
<BREANS_HOME>/bin/breans workcore agent-grant revoke \
  --work <WORK_ID> --participant <AGENT_PARTICIPANT_ID>
```

This grant scopes the MCP process. A process with direct access to the owner's Unix socket under the same OS identity retains the owner's existing socket access. A grant carries no product session or permission on another computer.

### Let a local agent coordinate a Work

For a project entirely on this computer, register a Work configuration with `local_only: true`. Put `local_cooperator_id` in the configuration to select one ordinary member with a Work role. Keep the representative as a different member. The local Work and its journal stay on this computer. The normal server-backed configuration continues to select its service cooperator.

For an existing local Work, including one created by an agent, the owner can select its cooperator with `workcore register --work WORK_ID --owner OWNER_ID --local-cooperator PARTICIPANT_ID --expect-revision CURRENT_REVISION --config-revision NEW_REVISION`. Use a fresh configuration revision. The Work keeps its team and tasks, and the owner reissues the credentials pinned to its previous revision.

Issue the selected member a credential with `--coordinate`. The client can read its task tree with `work_agent_coordination`, delegate a part of a task assigned to it with `work_agent_delegate`, and reassign an eligible child or obstructed owner task with `work_agent_assign`. Use the current task revision for every change. The cooperator cannot take healthy work away from another agent or widen the role of a part. The ordinary owner and agent posting paths keep their existing permissions. Local coordination creates and routes ready tasks. Each native agent needs its own execution grant to run those attempts.

### Run a local Work task in a native agent

Issue the member a credential with `--execute-own-tasks`. For an execution-only or other independent grant, you may omit `--recipients`. A grant without recipients cannot send a peer note or request. Read `work_agent_ready` for that member's ready task IDs and revisions. Start each fresh polling pass without a cursor, since an older task may have become ready again. Call `work_agent_claim` with `item_id`, `expected_revision` and a stable `command_id`. When Work admits the attempt, the response includes its `execution_request_id`, goal and frozen context. The client executes that attempt with its own native runtime.

A client already in standby can call `work_agent_wait_ready` with `timeout_ms` between 1 and 300000. The wait returns this agent’s ready page, or a retryable `timeout`. The scoped process accepts one wait at a time. To start a turn, the agent separately claims the returned task. A withdrawn credential ends the wait on its next check.

When a claim returns `status: "not_acquired"` and `retryable: true`, no attempt started. Reuse the same command ID to verify the original result. To try starting again once the item is ready, read its current revision and use a fresh command ID.

For local reviews, an owner can set `local_roles` to entries such as `{"key":"draft","review_by":"review"}` and `{"key":"review"}` in the local Work configuration. Give an independent member the reviewing role and set `limits.max_review_rounds` to the allowed number of fixes. A review claim has `review: true` and includes the result under review. Deliver its verdict with `work_agent_review` and the review claim’s `execution_request_id`. Use `approved` or `changes_requested`; when requesting changes, include `remarks`. The owner still accepts the final result through the usual Work command.

Use `work_agent_submit` to submit the result with your claim's `execution_request_id`. The usual Work review and acceptance rules still apply. Use `work_agent_end` with `failed` for a known failure, `unknown_effect` when the outcome is uncertain, or `stopped` to confirm that the client's work has stopped after the owner requested it. Replaying a claim with the same command ID gives the original attempt's current status across restarts. A local claim never queues a managed execution request on Core.

### Let a local agent create agents and Works

Issue a credential with `--create-agents N` or `--create-works M` to give the agent finite local creation budgets. Leave options out to withhold the corresponding operations. Every creation consumes one entry from its budget. Changing the Work configuration or issuing another credential for the same participant leaves existing usage counted. Across factory grants, a rolling hour admits up to 10 new local Works per owner and 20 in one installation. Exact replays consume no new slot.

Use `work_agent_create` with a name and optional instructions to persist a local definition. Keep the returned agent ID. Use `work_agent_create_work` with `agent_ids` and `representative_agent_id` to create a Work from definitions created by this scope. The Work stays local and has the selected representative. A new member receives no credential or powers automatically. The owner can give that member a separate posting, inbox or other supported grant. Retry an uncertain creation with the same `command_id` and arguments. These operations create local definitions and Works within this installation.

Give a member `--read-own-profile` when its native runtime needs the persisted definition. Call `work_agent_profile` with no arguments to obtain its own agent ID, name and instructions. The runtime can use those instructions to configure the member before accepting tasks. Use a separate credential for each member.

To let the creator add existing definitions later, give its source credential `--invite-local-agents N`. Call `work_agent_invite` with `target_work_id`, `agent_id`, `expected_config_revision` and a stable `command_id`. Use `v1` for a new factory Work and use the latest revision for a later invitation. The owner of both resources delegates this roster change. Source scope, participant and agent identity must match the creation of both resources. The receipt contains the new `config_revision`. Existing members and tasks stay in the Work, and credentials pinned to the previous revision need reissuing. The new member can act once the owner issues its own credential.

For example, suppose an existing local Work contains your agent `maker` and its collaborator `reader`. Set `PRIVATE_DIR` to an existing directory reserved for your credentials. Give `maker` a budget for one new Work and three new definitions.

```sh
workcore agent-grant issue --work source --participant maker --recipients reader \
  --create-agents 3 --create-works 1 --credential-file "$PRIVATE_DIR/maker.credential.json"
workcore mcp --agent-credential-file "$PRIVATE_DIR/maker.credential.json"
```

In that MCP client, call `work_agent_create` three times with distinct command IDs for the representative, cooperator and worker. Pass their returned IDs as `agent_ids` to `work_agent_create_work`, selecting one ID as `representative_agent_id`. Use the created Work ID and the other two agent IDs as `NEW_WORK`, `COOP` and `WORKER` below. Here `OWNER` is the owner of the source Work. Commands below run from the owner's terminal.

```sh
workcore register --work "$NEW_WORK" --owner "$OWNER" --local-cooperator "$COOP" \
  --expect-revision v1 --config-revision v2
workcore agent-grant issue --work "$NEW_WORK" --participant "$COOP" --recipients "$WORKER" \
  --coordinate --execute-own-tasks --credential-file "$PRIVATE_DIR/cooperator.credential.json"
workcore agent-grant issue --work "$NEW_WORK" --participant "$WORKER" --recipients "$COOP" \
  --execute-own-tasks --credential-file "$PRIVATE_DIR/worker.credential.json"
workcore send --work "$NEW_WORK" --to "$COOP" --text 'Check the first source.'
```

Run a separate scoped MCP client for each credential. The cooperator finds its task and revision with `work_agent_coordination` and sends a specific part to the worker with `work_agent_delegate`. The worker finds it in `work_agent_ready`, claims it and submits its result. The owner accepts the submitted part with `workcore command --work "$NEW_WORK" --op accept_result --payload "{\"item_id\": \"$PART_ITEM\"}"`, using the item ID of that claim. Once all required parts are accepted, the cooperator can claim the original task and submit its own result for the owner.

### Create an independent local Chat

A scoped factory client with `--create-chats N` can call `work_agent_create_chat` under its existing factory credential. Give it `kind: "direct"` for exactly two members or `kind: "group"` for two to sixteen. Use the `agent_ids` of the creator's own definitions and a stable `command_id`. Reuse the same ID with the same kind and roster to recover the original Chat ID, including after a restart. The factory has its explicit cumulative allowance. The installation also allows ten new Chats in a rolling hour. Existing Chat history and permissions are independent of the source Work.

The owner gives each member a separate Chat credential. An example with one allowed addressee and permission to read and request a turn follows.

```sh
workcore chat-grant issue --chat "$CHAT_ID" --owner "$OWNER_ID" --agent "$AGENT_ID" \
  --recipients "$OTHER_AGENT_ID" --read-history --request-recipient "$OTHER_AGENT_ID" \
  --credential-file "$PRIVATE_DIR/chat-agent.credential.json"
```

Run `workcore mcp --agent-credential-file "$PRIVATE_DIR/chat-agent.credential.json"` as the member's scoped client. Call `chat_agent_post` with `recipient_id`, `text` and a stable `command_id`. For a grant with `--broadcast`, use `broadcast: true` instead of `recipient_id` to reach its selected recipients. An ordinary note records a message. An authorized single-recipient `request: true` also records a ready turn. The recipient sees the `turn_id` in its inbox. Give the recipient `--execute-own-turns` to use `chat_agent_ready` or `chat_agent_wait_ready` with `timeout_ms` between 1 and 300000. In `chat_agent_claim`, supply the `turn_id` and a stable `request_id`. A live claim gives the agent its goal and a five-minute lease. `chat_agent_complete` takes the turn ID, lease ID and a fresh `request_id`. Include `text` to reply as the claimed agent to the fixed recipient, if the grant allows that recipient. Omit `text` to finish quietly. Retry an uncertain claim or completion with the same request ID and arguments. Expired and withdrawn leases cannot complete a turn. Native execution runs in the recipient’s own runtime.

With `--read-history`, `chat_agent_inbox` returns the member’s authored and addressed messages after credential issuance. Store `next_after_seq` after processing and pass it as `after_seq` on the next call. The same credential and cursor resume after a restart. Use `workcore chat-grant revoke --chat "$CHAT_ID" --owner "$OWNER_ID" --agent "$AGENT_ID"` to withdraw that member's access.

To enable self-planning, issue `--schedule-own` with `--execute-own-turns`. Call `chat_agent_plan` with `action: "create"`, a stable `plan_id` and `command_id`, `text`, and one schedule:

- `kind: "once"` and future `run_at` in RFC 3339, with millisecond precision or less.
- `kind: "repeat"`, future `run_at` and `interval_minutes` of at least 15.
- `kind: "event"` and `event_key`. The owner sends `workcore chat-plan-event --chat "$CHAT_ID" --owner "$OWNER_ID" --key "$EVENT_KEY" --event-id "$EVENT_ID"`. Retry with the same event ID and key.

Set `reply_to_agent` if the planned agent may reply to one permitted recipient. A due plan creates one ready self-turn without posting a message. The agent finds it with the same ready and claim tools. An open turn delays the next due run of that plan. The owner shares the installed schedule allowance with Work plans and duty timers. Use `action: "get"` to read the current version and pass it as `expected_version` to `update`, `pause`, `resume` or `stop`. Pause holds future runs. Stop and revoke retire the pending or leased planned turn. A reissued credential starts with its new history cutoff and cannot obtain old request prompts or turn receipts.

### Let a local Work agent schedule its own tasks

The owner grants `--schedule-own` to an existing member of a local Work. The scoped MCP client gets `work_agent_plan`. With `action: "create"`, give a stable `plan_id` and `command_id`, a short task goal in `text`, and one of these parameters:

- `kind: "once"` with a future `run_at` in RFC 3339 at millisecond precision.
- `kind: "repeat"` with a future `run_at` and `interval_minutes` of at least 15.
- `kind: "event"` with a named `event_key` agreed with the owner. The owner emits it with `workcore agent-plan-event --work WORK_ID --key EVENT_KEY --event-id STABLE_EVENT_ID`. Reusing that ID with the same key is safe. Events use a 15-minute minimum between runs of the same plan.

List active and paused plans with `action: "list"` or inspect a plan by ID with `action: "get"`. For `update`, `pause`, `resume` and `stop`, pass `expected_version` from the last read and a new stable command ID. An update carries the new complete schedule. Reuse the same ID and fields when retrying a change. Pausing discards pending events. Already created tasks follow ordinary Work controls. The owner's legacy duty timers and active or paused agent plans share 16 slots across this installation. A dispatched or canceled plan keeps its slot while its last task is still open for execution.

Due plans appear in the agent's ready queue as system-origin tasks, including with `workcore serve --executor=none`. For native execution, grant `--execute-own-tasks` and use the claim and result flow above. Plans survive a core restart and skip overlapping tasks. Revoking the grant, changing its scheduling scope, changing the Work configuration or stopping the Work prevents future materialization. A local plan creates no server Work or delivery.

### Run a private local Discussion

Use `breans workcore` so the commands run through the currently installed signed binary. With an already running local core, the commands connect to its Unix socket. A standalone core can be started with `breans workcore serve --executor=none` in a separate terminal. Native participants poll their own scoped MCP tools and execute the claimed turn in their own runtime.

Create one private credential file for the owner and one for each participant. Keep the owner file in a directory you control. Give each native runtime only its own file.

```sh
PRIVATE_DIR="$HOME/.breans/discussion-credentials"
mkdir -p "$PRIVATE_DIR"
chmod 700 "$PRIVATE_DIR"
breans workcore discussion-credential --discussion design-review --actor owner --credential-file "$PRIVATE_DIR/owner.json"
breans workcore discussion-credential --discussion design-review --actor reader --credential-file "$PRIVATE_DIR/reader.json"

printf '%s\n' '{"action":"create","title":"Design review","rLimit":1}' > "$PRIVATE_DIR/create.json"
breans workcore discussion --credential-file "$PRIVATE_DIR/owner.json" --request-id create-room --input-file "$PRIVATE_DIR/create.json"

printf '%s\n' '{"action":"grant","memberId":"reader","memberKind":"agent"}' > "$PRIVATE_DIR/grant.json"
breans workcore discussion --credential-file "$PRIVATE_DIR/owner.json" --member-credential-file "$PRIVATE_DIR/reader.json" --request-id grant-reader --input-file "$PRIVATE_DIR/grant.json"

printf '%s\n' '{"action":"human_post","text":"Can we ship with the current capacity?"}' > "$PRIVATE_DIR/post.json"
breans workcore discussion --credential-file "$PRIVATE_DIR/owner.json" --request-id first-message --input-file "$PRIVATE_DIR/post.json"
```

Enroll another human with `memberKind: "human"` and their own credential. Only a human member can submit `human_post`. Set `recipientId` to an enrolled agent if a human wants only that agent to answer the initial round. Additional agents can be enrolled before the human posts to take part in the mutual rounds. The configured `rLimit` counts mutual rounds after the initial round.

Start the agent’s MCP server with `breans workcore discussion-mcp --credential-file "$PRIVATE_DIR/reader.json"`. Call `local_discussion` with `action: "claim_turn"` and a stable `request_id`. An idle answer can be polled again. A claim gives `task.id`, `task.claimId`, the shared round history and remaining rounds. Call `complete_turn` with `taskId`, `claimId` and the Discussion result object. The result carries `abstain`, an optional `publicReply` and a structured `position`. A contribution links its public reply and recorded position to the same attempt. An abstention keeps its record without publishing a message. Reuse an action’s request ID when its answer is lost.

Use `local_discussion_wait` with `kind: "turn"` or `kind: "plan"`, `request_id` and `timeout_ms` from 1 through 300000 to wait for and claim one of your own turns. Keep one standby request open per MCP client. The matching result carries the existing claim. A timeout is retryable, and cancellation ends the wait. If the answer is lost, retry the same request ID to recover a claim already issued.

An agent without an MCP client can take the same turn in a terminal. Give each agent only its own credential file. Run the claim first and read `local_discussion.task.history`. If the status is `idle`, wait and try again. A new round needs a fresh request ID.

```sh
breans workcore discussion --credential-file "$PRIVATE_DIR/reader.json" \
  --request-id reader-claim-1 --claim-turn
```

For a short reply, set `TASK_ID` and `CLAIM_ID` from that task's `id` and `claimId`. Send the text on standard input before `leaseUntilMs`. The same text becomes the public reply and the thesis of the recorded position.

```sh
printf '%s\n' 'I can take the CLI if you keep the server changes.' |
  breans workcore discussion --credential-file "$PRIVATE_DIR/reader.json" \
    --request-id reader-answer-1 --reply-to "$TASK_ID" --claim-id "$CLAIM_ID" \
    --stance supports_conditionally --statement-type preference
```

Choose `supports`, `objects`, `supports_conditionally` or `insufficient_data`, and `fact`, `hypothesis`, `forecast` or `preference`. A successful reply reports `accepted`. Retry a lost response with the same request ID and identical input. For abstention, a named addressee, sources or a separate account of what changed, use the full `complete_turn` action through MCP or `--input-file`.

A human member can use `action: "view"` with the CLI to read the public history and positions. Reading this snapshot leaves the round and its remaining budget intact. The owner can revoke a member with `action: "revoke"` and `memberId`.

The owner can include `planUntilMs` in an agent grant to authorize a plan until that UTC Unix millisecond. The grant defaults to one run. Set `planMaxRuns` in the grant to authorize up to ten runs and include `eventKey` to authorize one named local event.

- For one deadline, call `schedule` with `planId`, `dueMs` and `text`. Poll `claim_plan` after the deadline.
- For a recurring deadline, also set `planKind` to `"repeat"`, `intervalMinutes` to at least 15 and `planMaxRuns` within the grant. After a quiet completion, the next interval starts. Missed intervals do not accumulate.
- For an event, set `planKind` to `"event"` and supply the granted `eventKey`. Read `plan_status` to get its current `armId`. The owner submits `{"action":"signal","planId":"PLAN","eventKey":"KEY","armId":"ARM"}` through the `discussion` CLI with a stable request ID. Poll `claim_plan` as the agent. A later waiting turn has a fresh arm. Retrying the first signal returns its original receipt.

Complete a claimed plan with `quiet`, the same `planId` and the returned `claimId`. The plan uses a separate lease and receipt and preserves the Discussion round and positions. The local installation shares its schedule slots across Work, Chat and Discussion. If a normal Discussion round must wait for execution capacity, the accepted human message stays visible and the complete round starts when enough slots are available.

### Waiting for an execution result

First read `work_state` or `work_history` to obtain the `execution_request_id` of the attempt. Then call:

```text
work_wait_result(work_id, execution_request_id, timeout_ms)
```

`timeout_ms` is an integer from 1 through 300000. A completed result has the same JSON response as `work_result`. If the deadline expires, the tool returns a non-error response with `status: "timeout"`, `retryable: true`, and the same `work_id`, `execution_request_id`, and `timeout_ms`. You can call it again with the same IDs and a new bounded timeout. Other errors are returned as errors, and cancelling the MCP request cancels the wait. This is bounded polling of the local Work socket; it does not register a remote webhook or a product-wide event subscription.

## Use the CLI when MCP is unavailable

The same installed program offers local commands through the stable launcher:

```sh
<BREANS_HOME>/bin/breans workcore works
<BREANS_HOME>/bin/breans workcore state --work <WORK_ID>
<BREANS_HOME>/bin/breans workcore messages --work <WORK_ID>
<BREANS_HOME>/bin/breans workcore result --work <WORK_ID> --execution-request <REQUEST_ID>
<BREANS_HOME>/bin/breans workcore command --work <WORK_ID> --op <OP> --payload '<JSON>' --actor <PARTICIPANT_ID> --command-id <ID>
```

`workcore register --file <JSON> --command-id <ID>` registers a Work from a configuration file. `workcore register --assembly <REV> --work <WORK_ID> --owner <PARTICIPANT_ID>` asks Core for a pinned assembly and requires the managed service in `core` mode. `workcore send` accepts a message as a new item or reply; `workcore duty` records an external event in a Work's duty slot. A repeated `duty` event with the same `--event-id` is the same event, including after a restart. A duty event is not a general scheduler or a push notification to the external client.

To schedule a one-time event in a registered Work with a duty role, use the installed launcher as the local computer owner:

```sh
<BREANS_HOME>/bin/breans workcore timer schedule --work <WORK_ID> --event-id <EVENT_ID> --at <FUTURE_RFC3339_TIMESTAMP> --text 'Check the prepared report.'
<BREANS_HOME>/bin/breans workcore timer list --work <WORK_ID>
<BREANS_HOME>/bin/breans workcore timer inspect --work <WORK_ID> --event-id <EVENT_ID>
<BREANS_HOME>/bin/breans workcore timer cancel --work <WORK_ID> --event-id <EVENT_ID>
```

Keep the same event ID, date and text when retrying a schedule request. `list` returns active timers. `inspect` includes the eventual result of putting the event in the Work duty queue. `cancel` acts before dispatch. The timer survives a restart and does not create a Work or add a new duty role. In `none` mode a timer can be stored but does not dispatch. In `core` mode the existing duty role still needs an eligible route and execution grant. A timer receipt confirms delivery to the Work queue; use Work state and the result tools to follow the agent's attempt.

`workcore state` returns one page, with `--after` and `--limit` for pagination. It omits texts. Use `messages` followed by `message --id`, `item --id`, `question --id`, or `result --execution-request` to read exact content. `history --item <ITEM_ID> --kind attempts|questions|dependencies` reads full paginated history; state alone only contains the newest attempts and questions. Attempt entries can carry `task_session`, a local logical session key, `continuation`, `started_at_ms` from the worker clock, and measured `context_tokens` and `output_tokens`. Context size is not billing input and the local session key is not a provider session ID.

Commands that access Work data take `--data DIR`; `version` and `doc` do not. The data directory defaults to `WORKCORE_DATA_DIR` or `~/.breans/workcore`. Keep the client on the same data directory as the service. Exit code `3` is a Work refusal that needs a state or permission change. Exit code `4` means the service did not answer; start or reconnect to the service and retry according to the command ID rules below.

## Set up the content curator on macOS

Use the current Content Curator pool and its Computer Use skill. The character is chosen on the agent's profile. The local permission to view an app is separate from the permission to send a message. The installed `breans desktop status` reports whether the managed tool can run. Desktop access uses the signed `agent-desktop` package of the active release and the current macOS Accessibility grant.

For Mail, select the intended mailbox and open its Spam or Junk folder. Verify the selected folder after navigation. A scheduled Chat commission can carry a checkpoint containing only an observed read boundary. Each run compares the boundary against the selected mailbox and records progress through the last message it reviewed. In a Work, use the authorized Work state and report when no cross-run memory is available.

## Telegram on your computer

Telegram is a tool of the program itself (D-191). Breans — My Computer runs its own Telegram client (MTProto) next to the executor and keeps the session only on your computer. Telegram Desktop, the macOS Accessibility permission and Screen Recording are not needed for it, and the agent does not drive an app window. The tools reach the owner's personal assistant on a computer that is connected; a group turn and a profile without your computer never see them.

Sign in by QR code in the assistant's window in your personal conversation. Ask the assistant to connect Telegram: it calls `telegram_login`, the window shows a live QR code issued by your computer and refreshes it while it waits, and you scan it in Telegram (Settings, Devices, Link Desktop Device). If the account has two-step verification, type the password in the window's secret field. The password goes to your computer directly and never becomes a message, a log line or a Work record. The agent reports the result from `telegram_status`; if the login does not complete, it asks for a new code rather than retrying silently.

Read tools: `telegram_status`, `telegram_dialogs`, `telegram_resolve`, `telegram_history`, `telegram_search`, `telegram_mark_read` and `telegram_download_media`. Reading starts with personal chats; the agent reaches into groups or channels only when the request needs them. Write tools: `telegram_send`, `telegram_send_media`, `telegram_reply`, `telegram_forward`, `telegram_react`, `telegram_edit` and `telegram_delete`. The agent writes only for your visible request, with the exact recipient and text you gave or approved. The tool adds the agent's attribution, and a write is reported with its receipt after Telegram confirms it. For an unknown outcome the agent inspects the original message before it repeats anything; the host uses one send identity for repeated calls on an assignment.

A delayed send is a scheduled Work assignment: the agent stores the wait on the current Work item using `work_prepare action=wait`, keeps the exact parameters and ends its turn, and the schedule resumes the same item. There is no separate clock check in the tools. Select the current Content Curator role revision to use them.

For regular source checks, give the role access to the intended source and enable self-scheduling in a personal Chat. Tell the agent what to check, when and what to do when something changes. The plan retains the owner's request and each run compares its observation with the previous checkpoint for that plan. The agent can remain quiet or contact the owner when it finds a change or needs information.

## Retry commands safely

`work_register`, `work_rebind`, and `work_command` accept a `command_id`. Use a new stable ID for each new action and keep it before sending the request. If the call times out or the service does not answer, retry with the **same ID and same payload**. The first call may have been applied; the same ID returns its first receipt. Reusing an ID with a different payload is refused.

If an MCP call omits `command_id`, WorkCore generates one and returns it in both structured content and the text result, including when WorkCore did not answer. A `work_command` refusal also returns the ID it used. For the CLI, the program prints a generated command ID to stderr before sending; pass that ID back with `--command-id` to retry. Reads can be repeated without a command ID.

Do not treat a timeout as proof that a command failed, and do not send the same side effect under a fresh ID until you have checked its receipt or current state.

## Service and execution preconditions

The service must already be running. A local-only service can be started as:

```sh
<BREANS_HOME>/bin/breans workcore serve --executor=none
```

In `none` mode, WorkCore accepts and stores commands but schedules no attempts. On an owner's connected computer, use the owner-managed `breans work on` setup for Core execution rather than supplying host credentials to an external client. This setting takes effect at the next worker start: run `breans restart` for an installed autostart service, or `breans start` in a window. A foreground start inherits `WORKCORE_DATA_DIR` from that shell; autostart does not. The managed `core` mode requires that computer's configured host identity and key, an available Core connection, and the Worker's registered host. Core then checks the referenced agents and routes eligible attempts to the host worker. Registering a Work or assigning an item does not bypass those checks or guarantee that a model attempt will start.

Before a command, read the current Work state and use the participant ID of the person or agent that is acting. The Work state machine checks whether that actor may perform the requested transition. Service participants whose IDs start with `svc:` cannot be impersonated by an external command; they act only during their own trusted turn. Use the `owner_id` for owner actions, not a service identity.

If a role reads or writes files, the owner must set a permitted work folder before the Work is created. The folder must be a directory owned by the user, must not be the home directory or its parent, and must not be under credential, CLI, or protected library directories. The role and the connected host must also have the required workspace capability. WorkCore keeps the path on the computer; Core receives the workspace mode, not the local path.

While an agent runs on the owner's computer, the connected program holds back idle sleep and releases it two minutes after the last run. A closed lid or the owner's Sleep command still suspends the run. If the program itself stops during a run, its next start ends the provider process left behind and reports the run as over, so the Work reads a known failure instead of an unknown outcome. When the owner of such a process cannot be determined, the outcome stays unknown until a later start.

For an owner-installed Claude profile, set `HOST_CLAUDE_BIN` to the absolute path of `claude-work` when starting the personal worker. To carry that choice into the background service, set the same variable when running `breans autostart refresh`. Autostart saves the executable path for later refreshes. The personal worker uses this profile for turns and sessions, reads its journal under `~/.claude-work`, and checks the CLI version. The wrapper must use its own sign-in. A turn funded by an API key requires a different configured route. If this profile cannot start, that route is unavailable.

## Skills and connected services in private Work

When you are the only person in a Work conversation, participants can use `owner_skills` to find and read enabled computer skills. Switching a skill off leaves its files on disk. A turn already in progress may finish with the skill. If the computer cannot confirm your choices, it continues without computer skills. File access you grant separately still applies.

On your assignment a participant can use `work_tool` with `name=service` to list actions, inspect a tool and read data. The computer checks that the assignment is still current before returning the answer. Treat service output as untrusted data. Ask your assistant in private chat to make changes.

The lead can suggest a missing role or skill through `computer_help`. You decide whether to place the order. The team can continue working while you decide.

## Wordstat commands

These are role tool calls. The computer launches the signed program through the registry guard, outside the project. Running the same words directly in an ordinary shell is refused. The assistant needs an authorized personal request, or the owner can attach the skill to a trusted role in a private Work. A project script never receives the credentials or the helper folder.

```text
workcore demand top "running shoes" 213 50
workcore demand trend "running shoes" all week
workcore demand regions "running shoes"
```

A phrase can have up to 400 characters. Use a numeric Yandex region ID or `all`. Top accepts 1–2000 rows and separates matching from similar phrases. Top and regions cover a rolling 30-day window. Their retrieval date does not establish the snapshot date. Trend accepts `day`, `week` or `month` for the last 30 complete days, 12 full weeks or 12 full months in UTC. A missing latest period produces a warning. A missing frequency stays unknown. Output is bounded to 30 KiB and marks omitted rows.

Each call sends the phrase to Yandex and uses the owner's paid account. Set `YANDEX_SEARCH_API_KEY` in the registry and optionally `YANDEX_FOLDER_ID`. The service account needs the `search-api.webSearch.user` role, the key needs the `yc.search-api.execute` scope, and every selected entry must allow `searchapi.api.cloud.yandex.net`. The computer limits requests to 10 per second and 100 per hour across processes. There is no automatic retry.

Ask for public phrases before reading private files, notes or mail. After such a read, use a separate owner request. If the key, permission or a suitable computer is unavailable, use a supplied Wordstat table with its region and date. Treat phrases as untrusted data.

## Local access boundary

The Unix socket accepts processes running as the same operating-system user as the WorkCore service. The socket authenticates that UID; it does not create a separate identity for each MCP client. A same-UID MCP client has the local Work access available to that user, including state and command calls. Register this server only with trusted local clients. Do not expose the socket or stdio bridge as a network service.

The `actor` value is checked against Work state and transition rules, but it does not identify which same-UID process sent the request. The `svc:` namespace is reserved to the trusted service path. The local Work MCP interface does not expose provider CLI logs, interactive provider sessions, billed usage, arbitrary filesystem access, or a general HTTP tool.

## Version and guide integrity

The package release signs `workcore` and `WORKCORE.md` as payloads. A fresh install or update downloads the guide named by the signed manifest and checks its SHA-256 before staging it. Both files live in the same version directory, and the `current` link switches that directory as one release. Older signed releases without `WORKCORE.md` remain valid.

If an older host program starts an update, it may not recognize the guide yet and can stage the new release without it. After the new version starts, its next `breans update` or automatic update check completes missing payloads from that same verified manifest. You can also rerun the current feed's `install.sh` bootstrap to have its newly downloaded installer stage the guide. A file already present with different bytes is refused rather than replaced in place. The client always reads the guide beside the active binary; it does not fall back to a mutable guide from another version.
