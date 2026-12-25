package orchv1

import "strings"

// PersonalAction reports a command of a tool that acts for the owner on their computer outside a folder of a run: "workcore page",
// "workcore file", "workcore notify" (D-223 item 6) and "workcore note" (D-225 item 8). The server and the computer ask this one function: such a command runs only at
// the owner's request in their personal conversation.
func PersonalAction(command string) bool {
	words := strings.Fields(command)
	if len(words) < 2 || words[0] != "workcore" {
		return false
	}
	switch words[1] {
	case "page", "file", "notify", "note":
		return true
	}
	return false
}

// OpensPage reports a personal action that takes an address to a site: words of the owner's private texts could leave with it.
func OpensPage(command string) bool {
	return PersonalAction(command) && strings.Fields(command)[1] == "page"
}
