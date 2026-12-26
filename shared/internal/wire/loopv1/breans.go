package loopv1

import (
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"
)

// ToolBreans lets the owner's personal assistant change Breans itself by the owner's words: a setting, a name, a member of a group, or the
// sheet that only the owner may fill in. Its arguments are [BreansArgs]. It is optional in a frozen catalogue, so an input frozen before it
// stays complete.
const ToolBreans = "breans"

// CapabilityBreans is the executor's ability to take a catalogue with the tools whose operations live on the server ([Manifest.UsesBreans]).
// The program passes their arguments on unread, so a new operation needs no new program.
const CapabilityBreans = "assistant_loop_breans_v1"

// BreansToolProfile reports whether a catalogue may carry the tool: the live turns of the owner's personal chat alone. A group, a run of an
// assignment and a turn of the agent's own initiative never have it.
func BreansToolProfile(profile string) bool {
	return profile == ToolProfileText || profile == ToolProfileComputer
}

// breansTool reports a tool that an executor takes only with [CapabilityBreans].
func breansTool(name string) bool {
	return slices.Contains([]string{ToolBreans, ToolService}, name)
}

// UsesBreans reports whether the catalogue holds a tool that needs [CapabilityBreans]: such a turn goes only to a host that announces it.
func (m Manifest) UsesBreans() bool {
	return slices.ContainsFunc(m.Tools, func(tool ManifestTool) bool { return breansTool(tool.Name) })
}

// Operations of [ToolBreans].
const (
	// BreansHelp describes ways to reach a goal in this turn, without starting anything.
	BreansHelp = "help"
	// BreansFind looks for a chat, a discussion or an assistant by a part of its name and changes nothing.
	BreansFind = "find"
	// BreansTheme sets the theme of the device the owner wrote from.
	BreansTheme = "theme"
	// BreansTextSize sets the text size of that device.
	BreansTextSize = "text_size"
	// BreansLanguage sets the interface language of that device.
	BreansLanguage = "language"
	// BreansMute turns the notifications of a chat or a discussion off and on for the owner.
	BreansMute = "mute"
	// BreansPin keeps a chat at the top of the owner's list.
	BreansPin = "pin"
	// BreansRename renames a group or a discussion.
	BreansRename = "rename"
	// BreansAddAssistant adds an assistant to a group.
	BreansAddAssistant = "add_assistant"
	// BreansCreateAssistant drafts a new assistant.
	BreansCreateAssistant = "create_assistant"
	// BreansDelete deletes a discussion, a chat or a group.
	BreansDelete = "delete"
	// BreansOpen offers a button that opens a sheet.
	BreansOpen = "open"
	// BreansGuideFix asks for a teaching proposal from the administrator’s own words.
	BreansGuideFix = "guide_fix"
	// BreansUndo takes back a change made here.
	BreansUndo = "undo"
)

// Kinds of the subject of an operation ([BreansArgs].What).
const (
	BreansChat       = "chat"
	BreansGroup      = "group"
	BreansDiscussion = "discussion"
	BreansAssistant  = "assistant"
)

// Values of a switch ([BreansMute] and [BreansPin]): on mutes or pins.
const (
	BreansOn  = "on"
	BreansOff = "off"
)

// Relative values of [BreansTextSize]; the absolute ones are the steps 0 to 6 of the size control.
const (
	BreansLarger  = "larger"
	BreansSmaller = "smaller"
)

// Places [BreansOpen] can open. The clients keep the same closed list.
const (
	BreansPlaceMail       = "mail"
	BreansPlaceCalendar   = "calendar"
	BreansPlaceTelegram   = "telegram"
	BreansPlaceComputer   = "computer"
	BreansPlacePayment    = "payment"
	BreansPlaceInvite     = "invite"
	BreansPlaceAppearance = "appearance"
	BreansPlaceHours      = "hours"
	BreansPlaceChanges    = "changes"
	BreansPlacePersonCard = "person_card"
	BreansPlaceDevices    = "devices"
	BreansPlaceArchive    = "archive"
	BreansPlaceConnectors = "connectors"
	BreansPlaceModels     = "models"
)

// Bounds of the words an assistant writes in [BreansArgs], in characters. The owner of a scenario may be stricter.
const (
	BreansQueryMaxRunes        = 200
	BreansTitleMaxRunes        = 120
	BreansNameMaxRunes         = 60
	BreansRoleMaxRunes         = 120
	BreansInstructionsMaxRunes = 4000
	BreansAddressMaxRunes      = 254
)

// BreansOps lists the operations of [ToolBreans].
func BreansOps() []string {
	return []string{
		BreansHelp, BreansFind, BreansTheme, BreansTextSize, BreansLanguage, BreansMute, BreansPin, BreansRename,
		BreansAddAssistant, BreansCreateAssistant, BreansDelete, BreansOpen, BreansUndo, BreansGuideFix,
	}
}

// BreansHelpTopics lists the topics of [BreansHelp]. Use query instead for a specific action, or omit both for an overview.
func BreansHelpTopics() []string {
	return []string{"work", "computer", "memory", "skills", "services", "everyday", "group", "external", "results", "settings"}
}

// BreansPlaces lists the places [BreansOpen] can open.
func BreansPlaces() []string {
	return []string{
		BreansPlaceMail, BreansPlaceCalendar, BreansPlaceTelegram, BreansPlaceComputer, BreansPlacePayment,
		BreansPlaceInvite, BreansPlaceAppearance, BreansPlaceHours, BreansPlaceChanges,
		BreansPlacePersonCard, BreansPlaceDevices, BreansPlaceArchive, BreansPlaceConnectors, BreansPlaceModels,
	}
}

// BreansValues lists the accepted values of an operation that sets one, or nil.
func BreansValues(op string) []string {
	switch op {
	case BreansTheme:
		return []string{"light", "dark", "auto", "colored"}
	case BreansTextSize:
		return []string{BreansLarger, BreansSmaller, "0", "1", "2", "3", "4", "5", "6"}
	case BreansLanguage:
		return []string{"ru", "en"}
	case BreansMute, BreansPin:
		return []string{BreansOn, BreansOff}
	default:
		return nil
	}
}

// BreansProviders lists the providers a place can open for, or nil.
func BreansProviders(place string) []string {
	switch place {
	case BreansPlaceMail:
		return []string{"yandex", "mailru", "icloud", "other"}
	case BreansPlaceCalendar:
		return []string{"yandex", "icloud", "other"}
	default:
		return nil
	}
}

// breansSubjects lists what an operation can act on, or nil for one without a subject.
func breansSubjects(op string) []string {
	switch op {
	case BreansFind:
		return []string{BreansChat, BreansDiscussion, BreansAssistant}
	case BreansMute, BreansRename:
		return []string{BreansChat, BreansDiscussion}
	case BreansPin:
		return []string{BreansChat}
	case BreansDelete:
		return []string{BreansDiscussion, BreansChat, BreansGroup}
	default:
		return nil
	}
}

// BreansArgs are the arguments of [ToolBreans]: one operation with only its own fields.
type BreansArgs struct {
	Op string `json:"op"`
	// What names the kind of the subject: [BreansChat], [BreansGroup], [BreansDiscussion] or [BreansAssistant].
	What string `json:"what,omitempty"`
	// ID is the subject [BreansFind] returned. Without it mute and pin act on this chat, and undo takes back its last change.
	ID    string `json:"id,omitempty"`
	Query string `json:"query,omitempty"`
	Value string `json:"value,omitempty"`
	Title string `json:"title,omitempty"`
	// Chat is the group an assistant joins, or the chat a sheet is about; without it payment is about this chat.
	Chat      string `json:"chat,omitempty"`
	Assistant string `json:"assistant,omitempty"`
	// Name, Role and Instructions are the draft of a new assistant.
	Name         string `json:"name,omitempty"`
	Role         string `json:"role,omitempty"`
	Instructions string `json:"instructions,omitempty"`
	Place        string `json:"place,omitempty"`
	// Provider and Address fill in the sheet of mail or a calendar. There is no field for a password: the owner types it on the screen.
	Provider string `json:"provider,omitempty"`
	Address  string `json:"address,omitempty"`
}

// Validate reports ErrInvalid unless the arguments carry one operation with only its own fields, and every closed value is a known one.
func (a BreansArgs) Validate() error {
	if a.valid() {
		return nil
	}
	return ErrInvalid
}

func (a BreansArgs) valid() bool {
	own := BreansArgs{Op: a.Op}
	switch a.Op {
	case BreansHelp:
		if a.Query != "" {
			own.Query = a.Query
			return a == own && breansText(a.Query, BreansQueryMaxRunes, false)
		}
		own.What = a.What
		return a == own && (a.What == "" || slices.Contains(BreansHelpTopics(), a.What))
	case BreansFind:
		own.What, own.Query = a.What, a.Query
		return a == own && slices.Contains(breansSubjects(a.Op), a.What) && breansText(a.Query, BreansQueryMaxRunes, false)
	case BreansTheme, BreansTextSize, BreansLanguage:
		own.Value = a.Value
		return a == own && slices.Contains(BreansValues(a.Op), a.Value)
	case BreansMute, BreansPin:
		own.What, own.ID, own.Value = a.What, a.ID, a.Value
		return a == own && slices.Contains(breansSubjects(a.Op), a.What) && slices.Contains(BreansValues(a.Op), a.Value) &&
			(assignmentID(a.ID, 128) || a.ID == "" && a.What == BreansChat)
	case BreansRename:
		own.What, own.ID, own.Title = a.What, a.ID, a.Title
		return a == own && slices.Contains(breansSubjects(a.Op), a.What) && assignmentID(a.ID, 128) && breansText(a.Title, BreansTitleMaxRunes, false)
	case BreansAddAssistant:
		own.Chat, own.Assistant = a.Chat, a.Assistant
		return a == own && assignmentID(a.Chat, 128) && assignmentID(a.Assistant, 128)
	case BreansCreateAssistant:
		own.Name, own.Role, own.Instructions = a.Name, a.Role, a.Instructions
		return a == own && breansText(a.Name, BreansNameMaxRunes, false) && breansText(a.Role, BreansRoleMaxRunes, false) &&
			breansText(a.Instructions, BreansInstructionsMaxRunes, true)
	case BreansDelete:
		own.What, own.ID = a.What, a.ID
		return a == own && slices.Contains(breansSubjects(a.Op), a.What) && assignmentID(a.ID, 128)
	case BreansOpen:
		return a.validPlace()
	case BreansGuideFix:
		own.What = a.What
		return a == own && breansText(a.What, 16384, true)
	case BreansUndo:
		own.ID = a.ID
		return a == own && (a.ID == "" || assignmentID(a.ID, 128))
	default:
		return false
	}
}

func (a BreansArgs) validPlace() bool {
	own := BreansArgs{Op: a.Op, Place: a.Place}
	switch a.Place {
	case BreansPlaceMail:
		own.Provider, own.Address = a.Provider, a.Address
	case BreansPlaceCalendar:
		own.Provider = a.Provider
	case BreansPlacePayment, BreansPlaceInvite:
		own.Chat = a.Chat
	}
	return a == own && slices.Contains(BreansPlaces(), a.Place) &&
		(a.Provider == "" || slices.Contains(BreansProviders(a.Place), a.Provider)) &&
		(a.Address == "" || breansText(a.Address, BreansAddressMaxRunes, false)) &&
		(assignmentID(a.Chat, 128) || a.Chat == "" && a.Place != BreansPlaceInvite)
}

// breansText reports readable words within a bound; only instructions may take several lines.
func breansText(text string, maxRunes int, lines bool) bool {
	return assignmentPresent(text) && utf8.ValidString(text) && utf8.RuneCountInString(text) <= maxRunes && (lines || !strings.ContainsAny(text, "\r\n"))
}

// BreansInputSchema returns the argument schema of [ToolBreans] for a frozen catalogue. The closed lists are the ones Validate checks; what
// belongs to which operation stays with Validate, because the schemas of the providers have no conditions.
func BreansInputSchema() json.RawMessage {
	id := func(description string) map[string]any {
		return map[string]any{"type": "string", "maxLength": 128, "description": description}
	}
	words := func(limit int, description string) map[string]any {
		return map[string]any{"type": "string", "maxLength": limit, "description": description}
	}
	var values []string
	for _, op := range BreansOps() {
		for _, value := range BreansValues(op) {
			if !slices.Contains(values, value) {
				values = append(values, value)
			}
		}
	}
	raw, err := json.Marshal(map[string]any{
		"type": "object", "additionalProperties": false, "required": []string{"op"},
		"properties": map[string]any{
			"op":           map[string]any{"type": "string", "enum": BreansOps()},
			"what":         map[string]any{"type": "string", "maxLength": 16384, "description": "help: omit for overview or choose " + strings.Join(BreansHelpTopics(), ", ") + ". guide_fix: repeat the administrator’s request for a teaching text, including what to improve on a reply to a card. find: chat (a group too), discussion or assistant. mute, rename: chat or discussion. pin: chat. delete: chat, group or discussion."},
			"id":           id("The id find returned. mute and pin of a chat without it act on this chat. undo: the id of the card, or nothing for the last change here."),
			"query":        words(BreansQueryMaxRunes, "help: instead of what, search a feature by short RU or EN keywords, e.g. скачать данные, leave group. No personal data. find: a part of the name."),
			"value":        map[string]any{"type": "string", "enum": values, "description": "theme: light, dark, auto, colored. text_size: larger, smaller, or a step 0-6, 3 is regular. language: ru, en. mute, pin: on, off."},
			"title":        words(BreansTitleMaxRunes, "rename: the new name."),
			"chat":         id("add_assistant: the group. open invite: the group. open payment: the chat, this one without it."),
			"assistant":    id("add_assistant: the assistant."),
			"name":         words(BreansNameMaxRunes, "create_assistant: its name."),
			"role":         words(BreansRoleMaxRunes, "create_assistant: what it does, in one line."),
			"instructions": words(BreansInstructionsMaxRunes, "create_assistant: how it works. The owner reads this before it is created."),
			"place":        map[string]any{"type": "string", "enum": BreansPlaces(), "description": "open: the sheet."},
			"provider":     map[string]any{"type": "string", "enum": BreansProviders(BreansPlaceMail), "description": "open mail or calendar, when the owner named it; mailru is for mail only."},
			"address":      words(BreansAddressMaxRunes, "open mail: the address the owner named. Never a password."),
		},
	})
	if err != nil {
		return nil
	}
	return raw
}
