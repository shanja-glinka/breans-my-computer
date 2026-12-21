// Package persona holds the character model of an agent behaviour (block G
// of IMPL-037, AP-I05): the catalogue of 22 bipolar axes with five verbal
// anchors each (docs/concepts/agent-persona/05-TRAITS.md §3–§6), the value
// of one axis (not configured, no data, inherit, or a level with optional
// conditional rules and an origin), the structural conflict check and the
// revision-pinned deterministic compiler that turns accepted traits into
// the «Character» section of the instructions and supplies shared
// conversation guidance from revision 3, including when no axes are set;
// revision 4 permits context-appropriate friendly personal teasing;
// revision 5 (D-169) lets the character decide the stance, choices and
// reactions, not only the wording, and carries no bans in its text
// (06-COMPILER-AND-CONFLICTS.md §2–§6, D-150). Revision 6 (D-170) is a
// behaviour version that carries a personality card: Compile renders it
// exactly as revision 5 (the card is not known to it, so a card-less
// revision 6 keeps its character), and the package supplies the card's
// assets — the generator text and request ([CardRequest]), the trait lines
// and digest the card is written from ([CardTraitLines], [CardDigest]) and
// the check of its form ([ValidateCard]).
//
// The catalogue exists only here: the HTTP catalogue endpoint and the
// frontend read it, they never copy the 105 anchors. A level is never passed
// to an executor as a number, only as its verbal anchor. Correlated axes
// (friendly and assertive, sociable and brief) are never a conflict; only
// two different mandatory levels of one axis under the same or
// indistinguishable conditions, and an operator override in strict
// imitation, are.
//
// The package depends only on the standard library and on package user for
// the shared validation error. It knows nothing about HTTP, SQL or runners.
package persona
