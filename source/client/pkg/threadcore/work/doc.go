// Package work holds the pure transitions of the Work protocol of the thread
// core (AFD, IMPL-067 B2a).
//
// A State is a snapshot of one work: its configuration, items (assignments),
// attempts, questions, accepted messages and the next sequence number of its
// journal. Every
// operation is a method on State. It takes a command, returns the next State
// with the events it journals and the outgoing requests it creates, and returns
// a typed refusal when the command is not allowed. The receiver is never
// changed, so a caller that gets an error keeps the State it had.
//
// The package performs no I/O, reads no clock and generates no identifiers: the
// caller passes every identifier and every time-dependent value in a command.
// It imports only the standard library and pkg/threadcore.
//
// Item states follow the contract. accepted is an accepted item without an
// executor yet, ready has an executor and its prerequisites are done, running
// has one attempt in progress, waiting always carries a WaitReason (dependency,
// question, input or executor), submitted holds a delivered result that the
// owner has not accepted, done is an accepted result, stopping waits for the
// confirmation of a cancel, stopped and failed are the end states of a stop
// and of exhausted retries. A terminal attempt never ends its item by itself.
//
// Cooperation (IMPL-067 slice 10A, D-117, D-118). A participant has a kind: a member of the team, or a service
// participant of the work (the cooperator svc:cooperator and the ambient svc:ambient), told apart by the kind and
// never by a role. An item has a kind: a task, which closes with an accepted result, or an inbox, coordination or
// observation item, which closes by itself when it is submitted. Participants send each other messages (a note, a
// request, an answer) and ask each other questions; delivery, provision and acceptance are three facts. A record is
// delivered when it is kept, provided when an attempt whose snapshot held it ended as submitted, suspended or continued
// (the inbox cursor of the recipient moves up to the snapshot), and accepted only when the recipient takes a request
// as an obligation (AcceptRequest). An internal part is closed without the owner only by its author (AcceptPart). The
// ambient is never addressed (ErrForbidden with CodeAmbientNotAddressable). The time of a command comes in NowMs
// (Schedule, WaitFor, Tick), never from a clock; zero means the command carries no time and no limit by time is
// checked, except that a wait always needs it and its reconsideration time is held within the limits of the work (clamped, not refused). The package still reads no clock and generates no identifier: the caller derives the ids of messages,
// obligations and inbox items from the command reference.
//
// The ambient is given the events of the range an observation asks about, a page at a time, which the host reads from its
// journal (ScheduleInput.Events); only what a turn that did not fail was shown counts as studied (IMPL-067 F-024). The
// repeated failures of the cooperator are reviewed once per episode by a member that holds a reviewing role, in a context of
// its own, and otherwise go to the person (coop_review.go).
//
// A part the representative accepts after it has answered the person opens a report item, a root task of the person whose
// result tells the person the outcome of that part and closes it by itself (report.go, IMPL-077 O2): the answer is the only way a
// participant speaks to the person, so a check finished after it would otherwise never reach them. A part keeps the assignment
// it belongs to from the moment it is handed out (Item.AnswerOf).
//
// Command deduplication is not part of this package. The store keeps one
// receipt per command, so a repeated command is applied through the store once;
// the operations here still make a repeated result or a repeated acceptance
// change nothing.
package work
