package orchv1

import "strings"

// SendsDemand reports a command that sends a phrase to Yandex. The same
// command can serve a Work, so this is separate from PersonalAction.
func SendsDemand(command string) bool {
	words := strings.Fields(strings.NewReplacer(`"`, "", "'", "").Replace(command))
	return len(words) >= 2 && words[0] == "workcore" && words[1] == "demand"
}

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

// ChangesFiles reports the command that changes and creates files in a folder the owner allowed to change: "workcore file change"
// (D-240). The server and the computer ask this one function. Quotes are dropped first, because the program is run with them removed.
func ChangesFiles(command string) bool { return fileCommand(command, "change") }

// AsksFolder reports the command that opens a window on the computer, in which the owner chooses a folder: "workcore file ask" (D-240). It
// waits for a person there, so the conversation says that it does.
func AsksFolder(command string) bool { return fileCommand(command, "ask") }

func fileCommand(command, name string) bool {
	words := strings.Fields(strings.NewReplacer(`"`, "", "'", "").Replace(command))
	return len(words) >= 3 && words[0] == "workcore" && words[1] == "file" && words[2] == name
}

// OpensPage reports a personal action that takes an address to a site: words of the owner's private texts could leave with it.
func OpensPage(command string) bool {
	return PersonalAction(command) && strings.Fields(command)[1] == "page"
}

// ChangesOnlyJobFolder recognizes built-in writers whose outputs stay in the job folder (D-238).
// A new command, a desktop action or a Git option that can redirect a write needs its own review first.
func ChangesOnlyJobFolder(command string) bool {
	words := strings.Fields(command)
	if len(words) < 3 {
		return false
	}
	switch strings.Join(words[:3], " ") {
	case "workcore doc fill", "workcore doc from-text", "workcore doc from-table", "workcore doc change",
		"workcore video cut", "workcore video join", "workcore video fit", "workcore video captions",
		"workcore video sound", "workcore video frame", "workcore video kit", "workcore video render",
		"workcore video voice", "workcore video mix":
		return true
	}
	switch strings.Join(words, " ") {
	case "git init -b main", "git add -A", "git add -- {path}",
		"git -c core.hooksPath=/dev/null commit -m {message}",
		"git -c core.hooksPath=/dev/null commit -m {message} -- {path}":
		return true
	}
	return false
}
