// Package plannerv1 defines the private schedule contract between Planner and Messenger (IMPL-083 phase 3).
// Messenger verifies the method, path and body on each POST against issuer [ServicePlanner], route
// class [RouteClass] and the pair key PLANNER_MESSENGER_KEY.
//
// All replies carry v=1. A list reply always includes mode, epoch and an items array, including
// for an empty page. Regular reads require a kind and list one current intent per PlanID in
// ascending byte order. Handoff reads omit kind and list the immutable backlog of the active
// epoch in ascending (kind, PlanID) order. Compare cursor keys bytewise, including in SQL.
// After is empty on the first request. A nonfinal page is full and its Next equals the last
// item's [PageKey]. A final page has no Next. Both listing modes allow up to [MaxPageSize] items.
// A complete active exact sweep excludes missing slots from pressure and retires only wakes
// that have never been claimed. A claimed wake may still need to replay a terminal receipt.
// Keep still-scheduled exact slots in the listing during a pause or deferral.
//
// Messenger never fires a deadline itself: the Planner owns every one. The epoch is positive and leaseUntil
// is required on every page. A regular read at the advertised epoch lists the same items with the same pagination
// rules as the handoff and never arms wakes. An initial handoff probe (handoff=true, epoch omitted, After empty)
// returns the same nonempty token for the same live epoch, including after a lost response; a probe whose lease has
// run out starts a new epoch with a fresh handoff.
// A continuation names the epoch and never returns a token. An explicit stale epoch is a
// wire.CodeStaleAuthorityEpoch HTTP error.
//
// OpenAPI handoff request examples: {"v":1,"handoff":true,"limit":1} and
// {"v":1,"handoff":true,"kind":"","limit":1} are valid.
// {"v":1,"handoff":true,"kind":"feedback","limit":1} is rejected as an invalid request.
// Example first active handoff page for limit=1:
// {"v":1,"mode":"planner","epoch":7,"leaseUntil":"2026-12-06T12:00:15Z","leaseToken":"token-7",
// "items":[{"kind":"feedback","planId":"v1:feedback:WyJtMSJd","slotId":"s1","revision":1,
// "ownerId":"o1","conversationId":"c1","agentId":"a1","dueAt":"2026-12-06T12:00:00Z"}],
// "next":"feedback/v1:feedback:WyJtMSJd"}.
// A final empty page in epoch 7 uses the same mode, epoch and leaseUntil, "items":[] and no token or Next.
//
// Current intents require kind, canonical PlanID, scope IDs, positive revision, and slot ID
// with nominal DueAt. Exact owner-message plans require ExpiresAt equal to DueAt plus five minutes.
// EligibleAt, when present, only delays delivery. Revisions of the same slot keep the original
// nominal due time. A different DueAt on the same slot without EligibleAt is invalid.
// Each revision fixes the delivery terms, including EligibleAt, grace, scope and traceparent.
// Both sides truncate schedule and wake times to UTC microseconds before comparing them,
// deriving a slot ID or storing them. Enabled initiative derives DueAt and SlotID with [InitiativeSlot]
// from its scope, behavior version, effective X05, backoff and anchor or last slot. Its source may
// omit derived fields or send matching values. Disabled initiative (unknown or off X05, or no
// anchor) comes without a slot. Scope IDs and PlanID components are bounded by [MaxIDBytes].
// Slot IDs, plan IDs and optional W3C version-00 traceparent have their own bounds.
//
// Apply validates the request identity and looks up the receipt by (PlanID, SlotID).
// After checking the receipt's saved scope, Messenger returns it with replay=true even
// if the source was deleted after commit or the scheduler has changed epoch. For example,
// retrying a wake accepted in epoch 7 after both source deletion and rollover to epoch 8
// returns {"v":1,"status":"accepted","taskId":"task-1","replay":true} for its saved scope.
// An ordinary apply with no receipt checks the current source, scope, revision and due time and
// verifies the live epoch and lease under the shared scheduler fence in the effect transaction.
// An inactive_epoch reply stops effect-capable delivery of that epoch. It leaves receipt recovery open.
//
// For an unresolved claim whose lease no longer authorizes effects, Planner sends the same wake
// key and original epoch with receiptOnly=true. Messenger takes the shared scheduler fence before
// reading the receipt and verifies its saved scope. A matching receipt returns its original status
// and task ID, if any, with replay=true. The request never creates a task or advances a slot.
// Retain terminal receipts across epoch changes. When the receipt is absent, only a durably
// greater scheduler epoch proves the old writers have drained. Check the receipt after obtaining
// the fence and observing that epoch, then return {"v":1,"status":"receipt_missing"}. Without
// proof that there was no receipt, return retry_at. Invalid identity or
// scope remains an HTTP refusal. Neither expiry of the old lease nor absence from the lists
// proves the absence of a terminal receipt.
// HTTP errors carry wire.Error and leave delivery unresolved. A successful
// HTTP response carries a validated wake outcome. Accepted requires a task ID, rejected a
// lowercase reason code (letters, digits and underscore, up to [MaxReasonBytes]),
// and retry_at a retry time. Quiet, obsolete and inactive_epoch require only
// the status. Obsolete may include a current intent. Only accepted, quiet and rejected consume.
//
// Renew requires the current token, a complete handoff and a live HoldUntil. Planner sends the
// earliest of the local hold deadline, current scheduler lease end and exact-sweep start plus
// its freshness budget. Messenger calls OwnershipRenewRequest.Validate with its current
// database time (clock_timestamp) after taking the fence and immediately before the update.
// At or after HoldUntil it responds with wire.CodeInvalidRequest and leaves the current lease
// untouched. Messenger grants up to 15 seconds from
// its current time and caps the lease at the nearest active exact grace minus 90 seconds.
// Messenger owns the bridge exact path and the epoch rollover after expiry.
// Before a rollback, Messenger must also guard its new rows and accepted tasks. Planner's
// Down migration checks its local plans, outbox and active scheduler lease.
package plannerv1
