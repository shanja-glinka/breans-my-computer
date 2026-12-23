package agent

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/persona"
)

// MaxCharacterCardLength bounds [Behavior.CharacterCardText] in runes (D-170, 3600); it is [persona.MaxCardLength], the bound the card check holds.
const MaxCharacterCardLength = persona.MaxCardLength

// CardTraits returns the traits of b as the prompt assembler reads them: a version without a profile link carries nothing derived from
// a profile (AP-I11), so its traits are read through [persona.Traits.WithoutProfile]. The personality card is written from these
// traits and its digest is taken over them.
func (b Behavior) CardTraits() persona.Traits {
	if b.PersonaProfileID == "" {
		return b.Traits.WithoutProfile()
	}
	return b.Traits
}

// CardDigest returns the digest of the inputs a card for b is written from: the description of the owner (the system prompt) and the
// trait lines of [Behavior.CardTraits] ([persona.CardDigest]), and, when a trait line comes from a value the pinned profile supplied, the
// profile itself. The model, effort, role, strong language and mode are not part of it.
func (b Behavior) CardDigest() string {
	return persona.CardDigest(b.SystemPrompt, b.CardTraits(), b.PersonaProfileID)
}

// HasCharacterCard reports whether b renders a personality card: its traits are pinned to revision 6 and it holds the card text with
// its digest. A revision 6 without a card renders as revision 5.
func (b Behavior) HasCharacterCard() bool {
	return b.Traits.HasCardRevision() && strings.TrimSpace(b.CharacterCardText) != "" && b.CharacterCardDigest != ""
}

// RendersCharacterCard reports whether the prompt shows the card of b: it has one ([Behavior.HasCharacterCard]) and the inputs it was written
// from are those b holds now ([Behavior.CardDigest]). A version that fails either is rendered as revision 5, so a card never reaches a
// prompt of a version it was not accepted for.
func (b Behavior) RendersCharacterCard() bool {
	return b.HasCharacterCard() && b.CardDigest() == b.CharacterCardDigest
}

// WithCharacterCard returns b carrying the personality card text with the digest of the inputs it was written from, and pinned to
// compiler revision 6 (D-170). A card is stored only with non-blank text of at most [MaxCharacterCardLength] runes and a digest;
// otherwise it returns a [user.ValidationError]. The form of the text is checked where the card is accepted ([persona.ValidateCard]),
// not here.
func (b Behavior) WithCharacterCard(text, digest string) (Behavior, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return Behavior{}, newValidationError("characterCardText", "must not be empty")
	}
	if utf8.RuneCountInString(text) > MaxCharacterCardLength {
		return Behavior{}, newValidationError("characterCardText", fmt.Sprintf("must be at most %d characters", MaxCharacterCardLength))
	}
	if strings.TrimSpace(digest) == "" {
		return Behavior{}, newValidationError("characterCardDigest", "must not be empty")
	}
	b.CharacterCardText, b.CharacterCardDigest = text, digest
	b.Traits = b.Traits.PinCardCompilerRevision()
	return b, nil
}

// WithoutCharacterCard returns b without a personality card, at the current compiler revision (5): its traits render as the
// anchor list again.
func (b Behavior) WithoutCharacterCard() Behavior {
	b.CharacterCardText, b.CharacterCardDigest = "", ""
	b.Traits = b.Traits.PinCurrentCompilerRevision()
	return b
}

// CarryCharacterCard is the one rule by which a new behaviour version built from current keeps the personality card (D-170 item 3): next
// carries the card of current, with revision 6, when current renders it ([Behavior.RendersCharacterCard]: a card of the inputs current
// holds now) and the inputs of next — the description and the trait lines, [Behavior.CardDigest] — are those the card was written from;
// otherwise next has no card and is at revision 5. A card that cannot be stored with next (an error of the carried pair) is dropped the
// same way: carrying never fails a save. A change of the model, effort, role, strong language or mode does not change the inputs. Call it
// on the finished next version, after its traits and imitation package are set.
func CarryCharacterCard(current, next Behavior) Behavior {
	if current.RendersCharacterCard() && next.CardDigest() == current.CharacterCardDigest {
		if carried, err := next.WithCharacterCard(current.CharacterCardText, current.CharacterCardDigest); err == nil {
			return carried
		}
	}
	if next.CharacterCardText != "" || next.CharacterCardDigest != "" || next.Traits.HasCardRevision() {
		next = next.WithoutCharacterCard()
	}
	return next
}
