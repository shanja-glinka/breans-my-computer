// Package agentsheet is the window an agent of a work opens for the person (D-183 items 4, 7–9, spec 09 `4): the checked value of
// its specification, the limits, the check that mirrors `projects/frontend/shared/src/lib/agentSheet/agentSheet.ts` (same limits,
// codes and paths), and the answer the person sends back — the readable markdown of the message and the structured payload the
// agent reads in the history (`sheetAnswer.ts`). The window belongs to the question of the agent (ask with sheet): its id is the id
// of that question, and its decision is the first answer of the question (the model of D-131, `domain/replychoice`), not a second
// one.
//
// The check is the authority of the server: a specification that breaks a limit is refused whole, with every problem found and its
// path, and nothing is cut or guessed silently (D-183 item 9). The package reads no clock and no store.
package agentsheet
