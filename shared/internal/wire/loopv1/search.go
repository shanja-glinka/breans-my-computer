package loopv1

// ToolSearchChat lets an assistant search its own conversation by words (D-227 item 2). Its arguments are [SearchChatArgs]. It is optional
// in a frozen catalogue, so an input frozen before it stays complete.
const ToolSearchChat = "search_chat"

// SearchChatArgs are the arguments of [ToolSearchChat]. From and To are a date or a time on the person's clock, the last day included
// whole. Author is me (the assistant itself), owner (the person it answers) or a part of a shown name.
type SearchChatArgs struct {
	Query  string `json:"query"`
	From   string `json:"from,omitempty"`
	To     string `json:"to,omitempty"`
	Author string `json:"author,omitempty"`
}

// SearchChatToolProfile reports whether a catalogue may carry the tool: the ordinary turns of a personal chat and the turns of a group. The
// placed runs of an assignment never have it.
func SearchChatToolProfile(profile string) bool {
	return profile == ToolProfileText || profile == ToolProfileComputer || profile == ToolProfileGroupText
}
