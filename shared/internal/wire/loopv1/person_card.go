package loopv1

// ToolPersonCard lets an assistant keep what its owner said about themselves on the card all their assistants share (D-227 item 3). Its
// arguments are [PersonCardArgs]. It is optional in a frozen catalogue, so an input frozen before it stays complete.
const ToolPersonCard = "person_card"

// PersonCardArgs are the arguments of [ToolPersonCard].
type PersonCardArgs struct {
	Ops []PersonCardOp `json:"ops"`
}

// PersonCardOp is one change: add with kind and text, fix with id and the new text or kind, remove with id. Words are the owner's own words
// of this turn the change rests on, copied exactly.
type PersonCardOp struct {
	Op    string `json:"op"`
	ID    string `json:"id,omitempty"`
	Kind  string `json:"kind,omitempty"`
	Text  string `json:"text,omitempty"`
	Words string `json:"words"`
}

// PersonCardToolProfile reports whether a catalogue may carry the tool: the ordinary turns of a personal chat.
func PersonCardToolProfile(profile string) bool {
	return profile == ToolProfileText || profile == ToolProfileComputer
}

// CardBasis says what an input carries of its owner's card: the version its session is told with it, and the mark of what the owner had taken
// back by then. The host does not use it.
type CardBasis struct {
	Version   int64 `json:"version,omitempty"`
	TakenBack int64 `json:"takenBack,omitempty"`
}
