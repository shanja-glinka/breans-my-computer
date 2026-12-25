// Package fakecli implements [ports.CLIExecutor] without any process or
// model: the Go port of the TypeScript fake executor (agents-runner
// src/adapters/fake) plus failure cases the host protocol must survive. It
// is the only executor of dev, stage and tests before the deploy gates
// (D-72).
//
// The answer is chosen by the run schema, in the order of the TypeScript
// fake:
//
//   - a digest property (and neither position nor title) — the ambient
//     digest of the participant block Core writes (opinion prompt, D-60);
//   - a title property without position — the first sentence of the user
//     prompt, sentence end kept, at most 80 characters (D-43);
//   - axisLevels and utterances — a prepare-profile answer citing only the
//     chosen author's lines (persona.PreparationSchema, IMPL-037 block F);
//   - reply, text and obligations properties together — a turn of the pool-setup
//     cooperator (IMPL-067 slice 9C-1): a reply and, when the prompt shows no
//     instruction, one proposed instruction for the first agent and role;
//   - action, text and evidence properties together — the strict action schema of a
//     turn of a Work (IMPL-067: v1, v2, coop1 of the cooperator, ambient1 of the
//     ambient): a submit with a result that names the goal or the last line of the
//     prompt; the cooperator publishes the status of the work once, on the turn whose
//     prompt says that none is published yet (basisSeq is the event the prompt names),
//     and submits otherwise. The executor also runs a Work grant (RunWorkspace) and
//     passes the folder probe, touching no folder, so a personal fake host takes a Work;
//   - a reply property, or no properties at all — a Messenger text reply;
//   - anything else — the output pair of a discussion turn
//     (contract.Schema): a demonstration position chosen by the agent's
//     name, a public reply in round 0 and, in a mutual round, a reply only
//     as [MutualReplyMode] allows ([ReplyAddressed] by default: when another
//     agent named this agent after the agent last spoke).
//
// The texts, stances and demonstration positions are copied from the
// TypeScript fake so UI and E2E expectations stay the same. Differences:
// lengths are counted in characters (runes), not UTF-16 units. The host
// worker fetches attachments; their status notes are appended to
// position.assumptions as the TypeScript fake did. The output is not
// validated against the run schema here.
//
// Usage is a complete turn delta of the fake's own character counts. It is
// marked synthetic, so Orchestrator never settles it, unless the executor is
// built with [Executor.WithMeasuredUsage] (the HOST_FAKE host): then a reply
// settles its product hold like a real CLI's measured usage.
//
// Markers, read from the system and user prompts:
//
//   - [fake:invalid] — answer text that is not JSON, output null;
//   - [fake:fail] — fail after start (a possible send);
//   - [fake:notstarted] — fail before start (proven no-send);
//   - [fake:timeout] — hang until cancelled;
//   - [fake:delay=<ms>] — answer after the delay;
//   - [fake:partialusage] — report usage with complete=false;
//   - [fake:stance=<s>] — stance and text of the position in the output
//     pair; a value that is not a contract stance is ignored;
//   - [fake:abstain] — abstain: no public reply, position only;
//   - [fake:addressee=<name>] — reply and address it to name, whatever the
//     mutual reply mode;
//   - [fake:format=markdown|html] — a v2 Messenger reply as a fixed Markdown
//     or HTML sample with a table or a fenced code block (plain otherwise);
//   - [fake:file=<name>] — a v2 Messenger reply with one file of that name
//     made from content; in a live conversation a text longer than one
//     message, which the product delivers as a file of its own name;
//   - [fake:remind=<minutes>] — in a live conversation, a reminder set with
//     the assignments tool before the answer.
package fakecli
