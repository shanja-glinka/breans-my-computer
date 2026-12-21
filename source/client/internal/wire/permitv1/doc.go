// Package permitv1 is version 1 of the product dispatch permit and
// Messenger ledger contract (MSA-A01, 10-IMPLEMENTATION-DESIGN §4.2, §4.4).
// Core owns agent_quota_ledger. Messenger reserves the conversation owner's
// budget per task; Orchestrator turns a reservation into a permit before
// dispatch, looks it up after a lost answer, returns it only with a no-send
// proof and settles usage once per receipt. DTOs only.
package permitv1
