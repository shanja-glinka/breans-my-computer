package loopv1

// ToolCalendar lets the owner's personal assistant read the owner's calendars and change them by the owner's own request (IMPL-123, D-225).
// Its arguments are calendarv1.Args. It is optional in a frozen catalogue, so an input frozen before it stays complete.
const ToolCalendar = "calendar"

// CalendarToolProfile reports whether a catalogue may carry the tool: the ordinary turns of the owner's personal chat. A group and the
// placed runs of an assignment never have it.
func CalendarToolProfile(profile string) bool {
	return profile == ToolProfileText || profile == ToolProfileComputer
}
