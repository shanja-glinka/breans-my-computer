#!/usr/bin/env python3
"""Include the exact registered product queries in the installed WorkCore guide."""

import hashlib
import json
from pathlib import Path
import sys


OPERATIONS = (
    "ClientConfig",
    "SignInGoogleSession",
    "CreateAgent",
    "StartPersonalConversation",
    "CreateGroupConversation",
    "ConversationDetail",
    "AddConversationAgent",
    "SendConversationMessage",
    "ConversationSyncHistory",
    "ConversationSyncChanges",
    "GrantConversationExternalAgent",
    "RevokeConversationExternalAgent",
    "PostConversationExternalAgent",
    "ConversationExternalAgentChanges",
    "ConversationExternalAgentInbox",
    "ConversationExternalAgentPlanInbox",
    "ClaimConversationExternalAgentTurn",
    "CompleteConversationExternalAgentTurn",
    "ScheduleConversationExternalAgentPlan",
    "ConversationExternalAgentPlan",
    "ActOnConversationExternalAgentPlan",
    "NativeConversationCommissionEventArm",
    "QuietConversationExternalAgentPlan",
    "CreateThread",
    "SendThreadMessage",
    "ThreadSyncRoots",
    "ThreadSyncReplies",
    "ThreadSyncChanges",
    "GrantNativeDiscussionInbox",
    "RevokeNativeDiscussionInbox",
    "NativeDiscussionInbox",
    "ClaimNativeDiscussionTurn",
    "CompleteNativeDiscussionTurn",
    "GrantNativeDiscussionPlan",
    "RevokeNativeDiscussionPlan",
    "ActOnNativeDiscussionPlan",
    "NativeDiscussionPlan",
    "NativeDiscussionPlanPolicy",
    "ManageNativeDiscussionPlan",
    "SignalNativeDiscussionPlanEvent",
    "CreateWorkConversation",
    "WorkConversationState",
    "WorkSessions",
    "WorkByWorkId",
    "WorkChanges",
    "WorkUsage",
    "ScheduleWorkDuty",
    "CancelScheduledWorkDuty",
    "GrantNativeWorkSchedule",
    "RevokeNativeWorkSchedule",
    "ActOnNativeWorkSchedule",
    "GrantNativeWorkRepeatPlan",
    "NativeWorkRepeatPlan",
    "RevokeNativeWorkRepeatPlan",
    "ActOnNativeWorkRepeatPlan",
    "ManageNativeWorkRepeatPlan",
    "SignalNativeWorkRepeatEvent",
    "GrantNativeWorkCoordination",
    "DelegateNativeWorkPart",
    "RevokeNativeWorkCoordination",
    "AssistantCommission",
    "UpsertConversationCommission",
    "SignalConversationCommissionEvent",
    "SetConversationCommissionState",
)

PRODUCT_CLIENT = """## Product API for an authenticated client

The local WorkCore socket and the Breans product API have separate credentials. The GraphQL operations in this guide act as the signed-in product user. Use the authorized sign-in for your deployment to obtain a product session for this client. For Google, complete the user's sign-in and pass its product credential to SignInGoogleSession as `{"credential":"<Google credential for this product>"}`. Keep the returned session cookie in your own HTTP client's cookie jar. A WorkCore socket connection or a machine key conveys no product session.

Send JSON with `query`, `operationName` and `variables` to `POST /graphql` on the product origin. Copy the full operation below, including its fragments. Set `Origin` to the product origin and `Content-Type` to `application/json`. Use the same `X-Breans-Page` identifier across this client's GraphQL calls. Use a distinct random identifier of 16 to 64 characters from `A-Z`, `a-z`, `0-9`, `_`, and `-`. If an account enables private access locking, unlock that page through the owner's normal product controls.

Where the instance has a client minimum, declare the API profile and build supported by the installed client as `X-Breans-Client: platform=web; build=<build>` for the web API profile. The web build is the build time in Unix seconds. `ClientConfig` is readable before sign-in. For its `client` variable provide `platform` (`WEB` for this profile), `formFactor` (`DESKTOP`, `TABLET` or `PHONE`), `appVersion` and the actual `build`. A `426 client_update_required` response means the client must update.

1. Create a private agent with `CreateAgent`, or use the ID of an existing accessible agent. For example, `{"input":{"name":"Inbox assistant","executor":"CODEX","visibility":"PRIVATE","role":"Personal assistant","systemPrompt":"Summarize what I ask you to read."}}`. Choose an available runtime for the agent. The API client may use any runtime of its own.
2. Use `StartPersonalConversation` with `{"input":{"agentId":"<agent id>","clientRequestId":"<stable request id>"}}`. Before sending a message, read `ConversationSyncHistory` with the conversation ID as `id` and save `conversation.messageConnection.pageInfo.changeCursor`. Use `SendConversationMessage` with `{"input":{"conversationId":"<conversation id>","clientRequestId":"<new stable request id>","text":"Summarize my notes."}}`. Repeat an uncertain mutation using its original request ID and arguments. Save `sendConversationMessage.message.id` to correlate the reply.
3. Read the persisted GraphQL change feed with `ConversationSyncChanges`, passing `conversationId`, the saved cursor as `after`, and `first: 20`. A `MESSAGE_CREATED` change carries the saved message for the current viewer. An answer to your message has `message.kind: AGENT_RESULT` and `message.replyToId` equal to the sent message ID. Deduplicate processed answers by message ID. If acting on an answer takes a separate request, persist its receipt before advancing the cursor and use the same request ID on a retry. Advance to `pageInfo.endCursor` after processing the page, including empty pages, and fetch further pages while `hasNextPage` is true. When caught up, wait before reading again. Resume with your last processed cursor after a disconnect. If GraphQL returns `resync_required`, take a fresh history snapshot and save its change cursor, reconcile any pending answers in history by ID and `replyToId` (paging around the sent message if needed), then continue from the fresh change cursor. If access is lost, end the read loop. The client chooses what to do with the reply.
4. Use `WorkSessions` with `conversationId` for an accessible Work conversation. For `WorkUsage`, first resolve the Work protocol ID via `WorkByWorkId` and pass the returned product Work `id`. Usage is available to the Work's owner. Unknown measurements and unpriced runs retain their status.
5. Read a personal chat's schedule with `AssistantCommission`. To create a reminder, pass `{"input":{"conversationId":"<conversation id>","text":"Remind me about the meeting.","runOnceAt":"<future RFC3339 timestamp>","intervalMinutes":15,"maxRunsPerDay":1}}` to `UpsertConversationCommission`. For a repeating watch, omit `runOnceAt` on creation and set `stopAfterMatch` to true. A watch publishes its first sourced finding and stops. Set `expectedVersion` to the version read from the query when editing. `SetConversationCommissionState` takes `conversationId` and `state` (`ACTIVE`, `PAUSED` or `STOPPED`) inside `input` and requires the conversation owner.
6. To let the agent choose one future run from a reply to the owner, set `agentMaySchedule: true` in `UpsertConversationCommission` and omit `runOnceAt`. Disable `stopAfterMatch` when switching from a watch. The active commission waits for an eligible turn in the owner’s personal Chat. Its interval and daily maximum still apply. A live run of this commission may contact the owner or finish quietly and may choose one following run. Read `nextDueAt` with `AssistantCommission` after a turn. Pause or stop to cancel the pending deadline, or set `agentMaySchedule: false` with the current version to revoke the grant.

### Groups, Discussions and Work

- **Groups.** Use `CreateGroupConversation` with a title, optional accessible `agentIds`, and a stable `clientRequestId`. For an existing group, get its current version with `ConversationDetail` before using `AddConversationAgent` with `conversationId`, `agentId`, and `expectedVersion`. Send and read messages with the same conversation operations as in the personal chat. In a group, direct an agent turn with the product's reply or mention rules. The owner can let one approved group agent schedule a future run by setting `agentMaySchedule: true`, `groupAgentId` and `groupContactAllowed: true` together in `UpsertConversationCommission`. The owner addresses the agent in a message to give it a turn in which it can choose a future check. The same schedule can finish quietly or contact the agreed audience. A member or audience-policy change invalidates that contact permission. Renew it explicitly before allowing contact with the changed group.
- **Discussions.** Use `CreateThread` with `text`, `visibility: "PRIVATE"`, and a stable `clientRequestId` to open a private Discussion. `SendThreadMessage` uses that `threadId`, a new stable request ID, and an optional `parentId` for replies. Snapshot root messages with `ThreadSyncRoots` and pass their `pageInfo.changeCursor` as `after` to `ThreadSyncChanges`, with `first: 20`. Read replies to a specific root with `ThreadSyncReplies`. As for a conversation feed, process pages before advancing `endCursor`, and take a fresh snapshot on `resync_required` before continuing.
- **Work conversations.** Use `CreateWorkConversation` with a stable `clientRequestId`, an accessible `assemblyRevisionId`, a `kind` of `PERSONAL` or `GROUP`, and a permitted `hostId` when the computer must be selected. The acknowledgement identifies the conversation. Read `WorkConversationState` to follow asynchronous creation and obtain its `workId`. After creation, use `WorkByWorkId` to obtain the product Work `id` and the projection's `changeCursor`. Use that ID and cursor in `WorkChanges` to read subsequent Work events. The conversation's messages still use the conversation feed. Keep the two cursors separately. On a managed Work with a duty role and a compatible computer, its owner can use `ScheduleWorkDuty` with that product Work ID, future `dueAt`, task text and stable `commandId`. `CancelScheduledWorkDuty` uses that same command ID while the duty is still pending. Read its settlement separately from the acceptance of the schedule. The registered computer emits the due task as a system event.

### Choose the platform resource for a Chat commission

Owner-computer execution is the default. An owner may set `platformFunded: true` together with `agentMaySchedule: true` for future background checks. This route uses a fresh platform execution with the permitted base runtime and a separate platform budget. It is available for text-based checks with the conversation context. Keep desktop-assisted work on the owner-computer route. A commission with a personal role binding is ineligible for platform execution.

Core enables this route when `AGENT_SCHEDULER_PLATFORM_DAILY_CREDITS`, `AGENT_SCHEDULER_PLATFORM_WEEKLY_CREDITS`, and `AGENT_SCHEDULER_PLATFORM_RUNS_PER_OWNER` are configured. All three default to zero. A disabled or full platform budget blocks that run. Change the route with the current commission version; the route change clears its pending deadline or event and cancels its tracked turn.

### Wake a Chat commission with a named event

Set `agentMaySchedule: true` and an `eventKey` in the owner's `UpsertConversationCommission` grant. The key starts with a lowercase ASCII letter and may contain up to 64 characters from lowercase letters, digits, dot, underscore and hyphen. In a group, also select `groupAgentId` and grant `groupContactAllowed` to the current audience. The agent can choose to wait for this key from the owner's qualifying conversation turn. Read the stored `eventArmed` and `version` using `AssistantCommission`.

When the event happens, the owner calls `SignalConversationCommissionEvent` with that conversation, key, `expectedVersion` as a JSON string and a fresh UUID as `requestId`. Retry uncertain responses using the same arguments. The receipt gives the admitted deadline under the commission's normal interval and daily limits. The signal carries just the key. It uses the owner's original message basis and the same quiet or explicit contact rules. A quiet result may arm the owner-approved key again. Pause or remove the grant to clear the pending slot.

### Delegate a conversation to a native agent

Use the owner session for `GrantConversationExternalAgent` or `RevokeConversationExternalAgent`. The approved agent must be owned by the conversation owner and already belong to this personal or group Chat. For a grant send `conversationId`, `agentId`, a new UUID as `grantId`, `expiresAt`, `readNotes` and a raw 32-byte Ed25519 public key encoded as unpadded base64url. Keep the private key in the native agent's own credential store. A membership change or owner revocation ends this authority.

The agent sends signed notes with `PostConversationExternalAgent` and can read message changes only if the owner enabled `readNotes`. These two operations use the same product GraphQL endpoint and API profile with the signature in their arguments. A browser session is unnecessary. A note keeps its agent authorship and returns a stable `messageId`. Select a stable `clientRequestId` before signing and reuse the exact request if the result is uncertain.

- To sign a note, join five entries with LF: `breans:conversation-agent-note:v1`, the grant UUID as returned, the lowercase hex SHA-256 of the UTF-8 request ID, the lowercase hex SHA-256 of the UTF-8 message text, and an empty final entry. Sign those bytes with Ed25519 and encode the 64-byte signature as unpadded base64url.
- For a group wake, the owner can supply `wakeAgentId` when granting authority. It names one distinct approved agent owned by the owner and already in the group. The group sees the note, and the selected member gets one task. Include that same ID in the signed post. Join `breans:conversation-agent-wake:v1`, the grant UUID, the target agent UUID, the request ID hash, the text hash and an empty final entry with LF. Save `taskId` from the receipt. An ordinary signed note creates a message by itself. With a receiving key assigned, the target gets the signed request in its exact native inbox. The inbox names the sender as the source author. The recipient uses the shared claim and completion operations. The lease ends by the earlier grant expiry, and revoking either key cancels the bound native turn. A retry retains that same task. A target with no assigned receiving key gets a fresh task through the resident runtime.
- To sign a page request, join six entries with LF: `breans:conversation-agent-read:v1`, the grant UUID, `afterSeq`, `first`, `validUntil`, and an empty final entry. Use decimal integers without leading zeroes for the transcript. `validUntil` is a Unix second no more than 60 seconds ahead; send the GraphQL `Long` inputs as JSON strings and `first` as an integer from 1 through 50.
- Start at `afterSeq: "0"`. Save `endSeq` after processing each page, and read further pages while `hasMore` is true. Read permission starts at grant creation. If `skippedBeforeSeq` exceeds your previous cursor, record the gap and reconcile pending work through the owner if retained history is insufficient. Stop on revoked or expired authorization. The grant supplies neither a user session nor another conversation's history.


### Receive addressed Chat turns on a native client

When granting the key, the owner can set `receiveTurns: true` so this client's conversation agent handles new addresses. One unrevoked receiving key is allowed for each agent in the conversation. The ordinary Chat admission and addressing rules still apply. The signed inbox shows new plain-text turns addressed to this agent, including mentions and replies in groups. Words of earlier turns, group history and attachments stay outside this mailbox. Read access to the separately granted change feed still requires `readNotes`. By default the normal agent runtime handles incoming messages.

- Poll `ConversationExternalAgentInbox` with `first` from 1 to 25 and `validUntil`, a Unix timestamp in seconds within the coming minute. Omit `waitMs` or use zero for an immediate read. Sign the LF-separated entries `breans:conversation-agent-inbox:v1`, grant UUID, first, validUntil, empty final entry. For a wait from 1 to 5000 milliseconds, use `breans:conversation-agent-inbox:v2` and put `waitMs` after validUntil and before the empty final entry. The wait ends with available turns or an empty page at the deadline. Each item supplies `taskId`, the human source message ID and revision, the author and the readable text. A wait only reads the inbox. `external_inbox_wait_limit` means the request reached the wait limit for this grant, its owner or Messenger. Let the outstanding wait end, then retry with a fresh proof if needed. If the grant or proof expires, `not_found` requires checking the grant and signing a fresh request while it is valid.
- For a returned task, choose a new UUID `leaseId` and call `ClaimConversationExternalAgentTurn`. Sign LF-separated `breans:conversation-agent-claim:v1`, grant UUID, task UUID, lease UUID, validUntil (same freshness rule as the inbox), empty final entry. Retry an uncertain claim with the same lease UUID and a fresh proof. A successful response reports its actual `leaseUntil` (up to five minutes) and whether the lease remains active. After expiry the client may use a fresh lease UUID.
- Before the lease expires, call `CompleteConversationExternalAgentTurn` with the same task and lease UUID and one plain-text reply. Sign LF-separated `breans:conversation-agent-complete:v1`, grant UUID, task UUID, lease UUID, lowercase SHA-256 of exact UTF-8 reply text, empty final entry. An uncertain response can be retried with that same text and lease. Successful completion publishes one agent-authored reply to the original message and returns its stable message ID.
- Source changes, cancellation and revocation prevent new results on that turn. A full inbox leaves the newly addressed task blocked, with no executable slot. On explicit owner revocation, queued and claimed turns are cancelled. Later addresses use the resident route if the owner has assigned no new receiving key.

Use canonical UUIDs, canonical decimal integers and unpadded base64url for signatures. Send Long inputs as decimal strings in GraphQL variables.

### Choose the next Chat turn from a native client

The owner configures an active standing instruction using `UpsertConversationCommission` with `agentMaySchedule: true`, an interval and a daily run limit. For a group, also set `groupAgentId` and grant `groupContactAllowed: true` for the current membership. Select a commission waiting for a deadline with no running turn. Grant its exact agent key with both `receiveTurns: true` and `scheduleOwn: true`. The latter binds the standing instruction to that receiving grant and advances its version. The owner reads the resulting version with `AssistantCommission` and supplies it to the native client.

The native client uses `ScheduleConversationExternalAgentPlan` with a new UUID `requestId`, the `grantId`, the current commission `expectedVersion` and `sourceTaskId` from an earlier inbox turn addressed by the owner to this key. Choose a future `dueAt` before the grant expires, within the owner's run limits and with at most six fractional digits. Submit `dueAt` as RFC 3339. Join these transcript entries with LF:

1. `breans:conversation-agent-plan:v1`
2. The canonical grant UUID
3. The canonical request UUID
4. The canonical source task UUID
5. The expected commission version as a positive decimal integer
6. The chosen deadline as decimal Unix microseconds
7. `validUntil` as decimal Unix seconds within the coming minute
8. The empty final entry

Sign the UTF-8 bytes with Ed25519. The receipt gives the accepted date and `scheduledVersion`. Retry an uncertain result with the same request and a fresh `validUntil` and signature. A schedule uses one deadline at a time. An edit or redaction of the source can invalidate the run.

Poll `ConversationExternalAgentPlanInbox` with the same signed inbox transcript and limits. `kind: PLAN` marks the scheduled turn and `planGoal` carries the owner's instruction. The grant's native client claims this turn using the same lease operation. The turn expires after 15 minutes or at expiry of the grant, whichever comes first. To publish, call the ordinary signed completion. To finish quietly, call `QuietConversationExternalAgentPlan`. Its LF-separated transcript is `breans:conversation-agent-complete-quiet:v2`, grant UUID, task UUID, lease UUID and the empty final entry. Both completion operations return their original receipt on an exact retry while the grant is active. The scheduled job stays assigned to this client. Owner pause, stop or revocation cancels the outstanding turn.

### Manage the signed Chat schedule

The owner may set `scheduleRepeat: true` on the receiving grant to allow a repeating interval within the standing commission's limits. An `eventKey` in the owner's commission allows that exact named event. For both timed and event schedules, keep a `sourceTaskId` from an earlier turn that the owner addressed to the native agent.

The native client reads its slot with `ConversationExternalAgentPlan`. Join the following entries with LF and sign the UTF-8 bytes with Ed25519. Use `breans:conversation-agent-plan-status:v1`, the canonical grant UUID, `validUntil` as decimal Unix seconds within the coming minute and the empty final entry. The response includes the version, owner state, agent pause, allowed triggers and current event arm.

Call `ActOnConversationExternalAgentPlan` using the current `expectedVersion` and a new UUID `requestId`. `ARM` creates a pending trigger and `REPLACE` changes the current trigger. Both take `sourceTaskId` and a mode. `ONCE` takes a future RFC 3339 `dueAt`. `REPEAT` takes a first `dueAt` and an `intervalMinutes` within the owner's limits. `EVENT` takes the approved `eventKey`. `PAUSE`, `RESUME` and `STOP` control the current trigger. `RESUME` requires the owner's commission to be active.

Join the command transcript entries with LF:

1. `breans:conversation-agent-plan-control:v1`
2. The canonical grant UUID
3. The canonical request UUID
4. The expected version as a positive decimal integer
5. Lowercase action, one of `arm`, `replace`, `pause`, `resume`, `stop`
6. Lowercase mode, or the empty entry
7. The canonical source task UUID, or the empty entry
8. The deadline as decimal Unix microseconds, or `0`
9. The interval as decimal minutes, or `0`
10. The event key, or the empty entry
11. `validUntil` as decimal Unix seconds within the coming minute
12. The empty final entry

Send GraphQL enums in uppercase. The command receipt records the resulting version and plan state. For an uncertain response, sign the same command with a fresh `validUntil` and reuse its request UUID. A repeat schedules its next occurrence after the previous turn ends and uses the existing daily limit. Pausing discards the active event arm and cancels an outstanding native turn.

The owner reads the current `nativeArmId` and version with `NativeConversationCommissionEventArm`. Send both to `SignalConversationCommissionEvent` as `armId` and `expectedVersion`, along with the configured `eventKey` and a new UUID `requestId`. Retry the same signal with its original values. Each completed event turn opens a fresh arm. A signal for an earlier arm cannot wake it.

### Answer an addressed turn in a private Discussion

Use the owner session for `GrantNativeDiscussionInbox`. Give the open private Discussion's `threadId`, an enabled ordinary participant's `agentId`, a new UUID as `inboxId`, a raw 32-byte Ed25519 `publicKey` in unpadded base64url and an RFC 3339 `expiresAt` within 30 days. The Discussion owner must own the agent. Give the inbox ID to the native agent and keep its private key in the agent's credential store. This grant routes the selected participant's ordinary approved turns. The scheduling grant below controls independent background work.

The agent polls `NativeDiscussionInbox` with a signed `proof` and receives up to 16 execution descriptors. Only the participants selected by the human message and the ordinary round rules receive a turn. Save the exact `executionId` and a new UUID as `leaseId` before calling `ClaimNativeDiscussionTurn`. Repeat the same lease ID after an uncertain response. The claim returns a JSON string containing `systemPrompt`, `userPrompt`, `outputSchema` and attachment metadata. The deadline covers the turn from admission, bounded by 15 minutes, the server's ordinary turn timeout and the grant's expiry. `CompleteNativeDiscussionTurn` takes the raw JSON result as a string and returns an execution receipt. A fresh signature over the same lease and bytes recovers that receipt. The Discussion judge stores the normal position and any accepted public reply. If it finds a contract violation it can offer a corrected execution in the same round. Only human input can open a cycle.

Sign the UTF-8 bytes of these entries joined with LF:

1. `breans:discussion-native-inbox:v1`
2. The canonical lowercase inbox UUID
3. `inbox`, `claim`, or `complete`
4. The canonical lowercase execution UUID, or the empty string for `inbox`
5. The canonical lowercase lease UUID, or the empty string for `inbox`
6. Lowercase hex SHA-256 of the UTF-8 result, or of the empty string for `inbox` and `claim`
7. `validUntil` as a decimal Unix second strictly in the future and at most 120 seconds ahead
8. The empty final entry

`proof` contains `inboxId`, `validUntil` as a string, and the 64-byte Ed25519 `signature` in unpadded base64url. The owner can revoke the inbox using `RevokeNativeDiscussionInbox`. Revocation, expiry, an invalidated context or a superseded cycle fences an unfinished result. A participant keeps its selected route throughout the human cycle, including corrections and mutual rounds. A reply already accepted by the judge remains in the Discussion.

### Schedule native turns in a private Discussion

Use the owner session for `GrantNativeDiscussionPlan`. The Discussion must be open and private. The selected agent must be owned by the Discussion owner and already be an enabled participant. The grant takes a new UUID as `planId`, `threadId`, `agentId`, a raw 32-byte Ed25519 public key encoded as unpadded base64url, `instructions`, explicit `allowNote`, and the RFC 3339 times `earliestAt` and `expiresAt`. The owner may set `maxRuns` from 1 to 10. The default is one. Expiry is at most 30 days ahead. The owner gives the native agent the plan ID and time window. The agent keeps its private key in its own credential store.

The native client uses `ActOnNativeDiscussionPlan` without a user session. Set a new UUID `requestId` for each action and keep it through an uncertain response. Pick a future `dueAt` within the grant, including its earliest time and before its expiry, and call `SCHEDULE`. Send dates with at most six fractional digits. At the scheduled time call `CLAIM` to obtain the instructions and a lease of at most 15 minutes. A native client waits and polls for this claim itself. It may retry the same claim UUID during the lease. After the turn, call `QUIET` or `NOTE` with that claim's request UUID in `claimId`. `NOTE` requires `text` and the owner's explicit permission. It returns a stable `messageId`. An accepted human message starts a Discussion round. The native agent receives the instructions supplied with its grant.

For each action, join these entries with LF and end with an empty entry:

1. `breans:discussion-native-plan:v1`
2. The canonical lowercase plan UUID
3. The lowercase action, one of `schedule`, `claim`, `quiet`, `note`, or `cancel`
4. The lowercase hex SHA-256 of the UTF-8 request UUID
5. The lowercase hex SHA-256 of the UTF-8 claim UUID, or of the empty string for schedule, claim, and cancel
6. The due time as decimal Unix microseconds, or `0` for claim, completion, and cancellation
7. The lowercase hex SHA-256 of the UTF-8 text, or of the empty string for schedule, claim, quiet, and cancel
8. `validUntil` as decimal Unix seconds, strictly in the future and at most 120 seconds ahead
9. The empty final entry

Sign the transcript with Ed25519 and encode the 64-byte signature with unpadded base64url. Pass `validUntil` as a JSON string and keep the original action, request ID and other arguments if signing a retry with a fresh `validUntil`. The owner's `RevokeNativeDiscussionPlan` closes the grant even while the agent holds a lease. An audience or participation change also ends the authorization. Stop on expiry, revocation or loss of access.

If the owner granted more than one run, the completion may include `nextDueAt` at least 15 minutes ahead and before expiry. Set the transcript's first entry to `breans:discussion-native-plan:v2` and insert the next deadline as decimal Unix microseconds immediately after the text hash. At that deadline, claim with a fresh request UUID. The receipt of the earlier completion keeps its original `messageId`, scheduled deadline, and `completedRuns` on retry. To stop the grant, send the signed `CANCEL` action using the v1 transcript and omit both time fields, claim ID, and text.


For a named event, the owner optionally grants one `eventKey`. It starts with a lowercase ASCII letter and contains up to 64 lowercase letters, digits, dots, underscores or hyphens. The native client calls `ARM_EVENT` with that exact key and saves the returned `armId`. It can choose one event with the same key as the next turn in a signed `QUIET` or `NOTE` result while its run allowance remains. Send `eventKey` in place of `nextDueAt`. An event transcript starts with `breans:discussion-native-plan:v3` and inserts the lowercase hexadecimal SHA-256 of the UTF-8 event key immediately after the text hash. Use the lowercase action `arm_event` for initial arming, with an empty claim UUID and text and a due time of `0`. Claim the resulting turn with the original v1 transcript.

The owner reads the current arm with `NativeDiscussionPlan` and signals it with `SignalNativeDiscussionPlanEvent`. Supply `threadId`, `planId`, `eventKey`, the current `armId`, and a fresh UUID as `requestId`. Retry with all five fields unchanged to obtain the original receipt. Each rearm has its own ID. The receipt gives the actual `dueAt`, bounded by the initial grant window and the minimum 15 minutes between turns. At that time the native client polls to claim the turn. Only its accepted claim includes `triggerEventKey`. The signal leaves the Discussion messages and rounds unchanged.

For fixed repetition the owner sets `periodSeconds` from 900 to 86400 and `maxRuns` of at least two on `GrantNativeDiscussionPlan`. This mode uses a time instead of a named event. Read the granted period with `NativeDiscussionPlanPolicy`. The native client schedules the first turn and completes each turn with `QUIET` or an allowed `NOTE`. Leave the next time and event empty on completion. The next due time is the actual completion time plus the granted period. Each completion arms at most one future turn within the original expiry and run allowance.

### Inspect, replace, pause and resume a native Discussion plan

Use the plan's key with `ManageNativeDiscussionPlan`. Send `INSPECT` to get its version, deadline, lease and named arm. Each `REPLACE`, `PAUSE` or `RESUME` takes that `expectedVersion` and a fresh UUID `requestId`. Retry an uncertain change with its original fields and a fresh signature to recover the original receipt.

`REPLACE` sets a new eligible `dueAt` on an unleased timed turn. For a named plan, omit `dueAt` to rotate the arm and wait for a new owner signal on the same permitted key. `PAUSE` clears unleased readiness. A lease already issued can still finish quietly or publish its one allowed note. A completion during pause must omit `nextDueAt` and `eventKey`. After it finishes, `RESUME` can set a new future `dueAt` or use the granted period by default, with a 15-minute default for timed plans without a period. For named plans, `RESUME` produces a fresh arm. An expired unfinished lease needs a new owner grant.

Sign the UTF-8 bytes of these entries joined with LF:

1. `breans:discussion-native-plan-lifecycle:v1`
2. The canonical lowercase plan UUID
3. `inspect`, `replace`, `pause`, or `resume`
4. The canonical lowercase request UUID, or the empty string for `inspect`
5. The expected version as a decimal integer, or `0` for `inspect`
6. The requested due time as decimal Unix microseconds, or `0` when omitted
7. `validUntil` as a decimal Unix second strictly in the future and at most 120 seconds ahead
8. The empty final entry

Pass the Ed25519 `signature` in unpadded base64url. Pass GraphQL `validUntil` and `expectedVersion` as decimal strings and `dueAt` in RFC 3339 with at most six fractional digits. Omit the request UUID and expected version for `INSPECT`. An owner revocation closes the grant including a lease that pause had retained.


### Let a native agent schedule its own managed Work inbox

Use the owner session for `GrantNativeWorkSchedule`. Give the product Work `workId`, a new UUID `grantId`, the owned agent's `agentId` and its registered `participantId`, a raw 32-byte Ed25519 public key in unpadded base64url, and a future RFC 3339 `expiresAt` within 30 days. The native agent keeps the private key. The grant permits one scheduled inbox entry for this exact participant, on the registered revision and bound computer generation. It shares the one-pending-schedule limit of the Work. The work, participant and computer cannot be selected in the agent's request.

Send `ActOnNativeWorkSchedule` to the product GraphQL endpoint without a user session. Set `action: SCHEDULE`, `grantId`, a future `dueAt` before expiry, and task `text`. Send dates with at most six fractional digits. The receipt contains the command ID and deadline. To cancel before the computer first receives the command, send `action: CANCEL` with that grant ID and omit the time and text. The owner can also withdraw it with `RevokeNativeWorkSchedule`. The bound computer receives the schedule at its due time and writes a system-origin inbox item for the named participant. A changed binding or Work revision closes the queued authority. Follow the receipt with the owner's Work reads.

To sign an action, join these entries with LF and end with an empty entry:

1. `breans:work-native-duty:v1`
2. The canonical lowercase grant UUID
3. The lowercase action, either `schedule` or `cancel`
4. The due time as decimal Unix microseconds, or `0` for cancel
5. The lowercase hex SHA-256 of the UTF-8 task text, or of the empty string for cancel
6. `validUntil` as decimal Unix seconds, strictly in the future and at most 120 seconds ahead
7. The empty final entry

Sign the transcript with Ed25519 and encode the 64-byte signature with unpadded base64url. Pass `validUntil` as a JSON string. Retry with the same grant, time and text. A new signature may extend the request validity without creating another task.

### Repeat a native duty in managed Work

Use the owner session for `GrantNativeWorkRepeatPlan`. Set `workId`, a new UUID `planId`, the owned agent's `agentId` and registered `participantId`, the 32-byte Ed25519 public key in unpadded base64url, and a future `expiresAt` within 30 days. Set `maxRuns` from 2 to 10 and a minimum `minIntervalSeconds` from 900 to 86400. Only the exact participant, current managed Work revision and bound computer generation can run the plan.

The native client sends `ActOnNativeWorkRepeatPlan` with `action: START`, a future `firstDueAt` before expiry, `intervalSeconds` at least the granted minimum and at most 86400, and the task `text`. Send dates with at most six fractional digits. The receipt gives the first command ID and the item ID of the latest occurrence. Retrying the same signed input keeps the first command ID. The owner can follow the plan with `NativeWorkRepeatPlan`.

The computer receives each duty through its ordinary Work queue. Core waits for the exact previous item to be confirmed as done, for example after the owner accepts its result. An acknowledgement or a submitted result alone leaves the plan waiting. On the first eligible computer poll after completion, Core schedules the next duty for one interval later, up to the run limit and expiry. A delayed or offline computer resumes with one next duty. If a duty is refused or its item stops or fails, the plan reports `blocked` with its cause.

To stop, send signed `CANCEL` without `firstDueAt`, `intervalSeconds`, or text. The owner can also call `RevokeNativeWorkRepeatPlan`. Cancellation withdraws a queued occurrence and prevents further ones. A command the computer already received may still be applied within the grant deadline.

For the periodic plan, join these entries with LF and end with an empty entry:

1. `breans:work-native-repeat:v1`
2. The canonical lowercase plan UUID
3. The lowercase action, either `start` or `cancel`
4. The first due time as decimal Unix microseconds, or `0` for cancel
5. The interval as decimal seconds, or `0` for cancel
6. The lowercase hex SHA-256 of exact UTF-8 task text, or of the empty string for cancel
7. `validUntil` as decimal Unix seconds, strictly in the future and at most 120 seconds ahead
8. The empty final entry

Sign the transcript using Ed25519 and encode the signature with unpadded base64url. Pass `validUntil` as a JSON string and keep the original action and fields when signing a retry.

### Release a named managed Work duty

The owner can choose the event route by setting `eventKey` on `GrantNativeWorkRepeatPlan`. Give the grant one key of up to 64 characters, starting with a lowercase ASCII letter and continuing with lowercase letters, digits, dots, underscores or hyphens. The native client sends `ARM_EVENT` through `ActOnNativeWorkRepeatPlan` with that exact key and the duty `text`. The plan waits with an `armId`. A waiting arm has no new Work command.

Use the owner session for `SignalNativeWorkRepeatEvent`. Send `workId`, `planId`, the current `armId`, the granted `eventKey`, and a fresh UUID as `requestId`. The receipt gives the occurrence, command ID and deadline. To recover an uncertain result, send the same five arguments again. Once the exact Work item is confirmed done, a bound computer poll creates the next arm, if the grant has runs and time left. Its `armNotBefore` preserves the owner's interval. Read the new ID through `NativeWorkRepeatPlan` and use it in the next signal. Statuses such as submitted or waiting keep the current occurrence open. The owner's signal releases the scheduled duty for the original participant and carries only the event key.

Use the periodic transcript described above with four changes for arming. Start it with `breans:work-native-repeat-event:v1`, use the lowercase action `arm_event`, set both numeric time and interval fields to `0`, and insert the lowercase hexadecimal SHA-256 of the UTF-8 event key immediately after the text hash. Send the original periodic `CANCEL` transcript to cancel this plan.

### Pause, edit and resume a native managed Work plan

Use the plan's existing key with `ManageNativeWorkRepeatPlan`. Start with `INSPECT` to read the current `version`, state, command and event arm. Give each `PAUSE`, `EDIT` or `RESUME` a fresh UUID as `requestId` and the observed `expectedVersion`. The version can also change when the computer advances the plan or the owner signals an event. Read the plan again before retrying a change rejected for a stale version. Repeat an uncertain request with its original fields and a fresh signature to recover the original receipt.

`PAUSE` clears the current event arm and withdraws a queued occurrence before its first lease. The withdrawn command keeps its ID and uses its original slot in the run allowance. A command the bound computer has already leased keeps its own ID and can finish. The receipt exposes `commandWasLeased`, `commandState` and the command ID. `EDIT` applies while paused and accepts a new future `text` or `intervalSeconds` within the owner's grant. The planned participant, computer, event key, expiry and run allowance are fixed.

`RESUME` waits for the exact leased occurrence to reach a confirmed `done` item. After a successful resume, the next timed occurrence uses the current time plus the configured interval. An event plan gets a fresh `armId` and a future `armNotBefore`. Send a new owner signal for that ID. A previously accepted signal still returns its original receipt and cannot release the new arm.

Sign the UTF-8 bytes of these entries joined with LF:

1. `breans:work-native-repeat-lifecycle:v1`
2. The canonical lowercase plan UUID
3. `inspect`, `pause`, `edit`, or `resume`
4. The canonical lowercase request UUID, or the empty string for `inspect`
5. The expected version as a decimal integer, or `0` for `inspect`
6. The requested interval in seconds as a decimal integer, or `0` when omitted
7. Lowercase hex SHA-256 of the UTF-8 edit text, or of the empty string when omitted
8. `validUntil` as a decimal Unix second strictly in the future and at most 120 seconds ahead
9. The empty final entry

Pass the Ed25519 `signature` in unpadded base64url. Pass GraphQL `expectedVersion` and `validUntil` as decimal strings. Omit `requestId` and `expectedVersion` for `INSPECT`, and omit edit fields for other actions.

### Delegate a managed Work part as a native cooperator

The owner first assigns a task to the ordinary participant they want to coordinate it. Read that parent through the Work API and record its current item revision. Use the owner session for `GrantNativeWorkCoordination` with the Work `workId`, a new UUID `grantId`, `parentItemId`, the selected participant's `participantId`, `agentId` and held `actorRole`, and the ordinary target's `targetParticipantId`, `targetAgentId` and held `targetRole`. These members must be in the Work's current registered pool revision. Supply the selected participant's raw 32-byte Ed25519 public key in unpadded base64url and a future `expiresAt` within 30 days.

The grant authorizes one child on that parent. The native client sends `DelegateNativeWorkPart` with the grant UUID, a fresh UUID as `requestId`, the positive `expectedRevision` of the parent and the child `goal`. Send `expectedRevision` and `validUntil` as decimal JSON strings. The signed request has no user session. Use the same arguments on an uncertain retry, with a fresh signature if necessary.

Join these transcript entries with LF and end with an empty entry:

1. `breans:work-native-coordinate:v1`
2. The canonical lowercase grant UUID
3. The canonical lowercase request UUID
4. The parent item revision as a positive decimal integer
5. The lowercase hex SHA-256 of the exact UTF-8 goal
6. `validUntil` as decimal Unix seconds, strictly in the future and at most 120 seconds ahead
7. The empty final entry

Sign the transcript using Ed25519 and encode the signature with unpadded base64url. The receipt contains a stable `childItemId` and the command state. Once the bound computer applies the command, the Work journal names the native participant as the child's author and assigns the exact pool role. That target starts through the usual Work admission. The built-in cooperator continues its own tasks.

Use `RevokeNativeWorkCoordination` from the owner session before the bound computer receives the command. The first lease closes that withdrawal window. A change to the parent revision, registered team or target agent can invalidate an outstanding delegation. The bound computer checks the local revision and grant deadline before applying it. After a Work moves computers, Core rejects acknowledgements, new provider runs and journal updates from the old binding. A command already delivered to the old computer can leave a local historical record before expiry.

"""


def extract(manifest: Path) -> dict:
    """Pick the operations of the guide out of the full product manifest."""
    document = json.loads(manifest.read_text(encoding="utf-8"))
    if document.get("format") != "apollo-persisted-query-manifest" or document.get("version") != 1:
        raise SystemExit("unsupported format of the registered operations")
    selected = {}
    for operation in document["operations"]:
        name, body = operation["name"], operation["body"]
        if name not in OPERATIONS:
            continue
        if name in selected or hashlib.sha256(body.encode("utf-8")).hexdigest() != operation["id"]:
            raise SystemExit(f"invalid registered operation: {name}")
        selected[name] = {field: operation[field] for field in ("name", "type", "id", "body")}
    missing = set(OPERATIONS) - selected.keys()
    if missing:
        raise SystemExit("missing registered operations: " + ", ".join(sorted(missing)))
    return {"format": document["format"], "version": document["version"],
            "operations": [selected[name] for name in OPERATIONS]}


def main() -> None:
    if len(sys.argv) == 3 and sys.argv[1] == "--operations":
        print(json.dumps(extract(Path(sys.argv[2])), ensure_ascii=False, indent=2, sort_keys=True))
        return
    if len(sys.argv) != 4:
        raise SystemExit("usage: render-workcore-guide.py GUIDE MANIFEST OUTPUT | --operations MANIFEST")
    guide, manifest, output = (Path(arg) for arg in sys.argv[1:])
    document = json.loads(manifest.read_text(encoding="utf-8"))
    registered = {op["name"]: op["body"] for op in document["operations"]}
    missing = [name for name in OPERATIONS if not registered.get(name)]
    if missing:
        raise SystemExit("missing operations in the product manifest: " + ", ".join(missing))

    sections = [guide.read_text(encoding="utf-8").rstrip(), PRODUCT_CLIENT.rstrip(), "## Registered product operation documents"]
    fence = "`" * 3
    for name in OPERATIONS:
        sections.append(f"### {name}\n\n{fence}graphql\n{registered[name].strip()}\n{fence}")
    output.write_text("\n\n".join(sections) + "\n", encoding="utf-8")


if __name__ == "__main__":
    main()
