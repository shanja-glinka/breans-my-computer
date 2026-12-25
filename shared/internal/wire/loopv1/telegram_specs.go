package loopv1

// This file holds the strict input schemas of the Telegram tools: the one source of what the frozen catalogue offers the model. The host's own
// Telegram service serves the same specs through an alias in ports/orchestration, so there is no second copy that could drift.

// telegramMaxBatch is the largest number of messages one forward, delete or history call names.
const telegramMaxBatch = 100

// telegramMaxText is the longest text of a Telegram message, in characters.
const telegramMaxText = 4096

// TelegramToolSpec is one Telegram tool as the model and the MCP server see it.
type TelegramToolSpec struct {
	// Name is the tool name, one of the Telegram tool constants.
	Name string
	// Write is true for a tool that needs a grant from Messenger.
	Write bool
	// Description tells the model what the tool does.
	Description string
	// Schema is the JSON input schema of the tool; every schema sets additionalProperties to false.
	Schema map[string]any
}

// TelegramToolSpecs returns the specs of every Telegram tool in the order of [TelegramToolNames]. Each call builds fresh schemas.
func TelegramToolSpecs() []TelegramToolSpec {
	peer := telegramStringProp("A chat: @username, user:<id>, chat:<id>, channel:<id>, or me for Saved Messages.")
	messageID := telegramIDProp("The id of a message in the chat.")
	replyTo := telegramIDProp("The id of the message this one answers, when it is a reply.")
	text := telegramTextProp("The text of the message.")
	sign := telegramBoolProp("Add the signature line of the agent as the last line. Only when the owner asked to sign the messages; by default a message goes as the owner's own, without a signature. Nothing else adds a signature: a signed message earlier in the chat was signed by an older version and says nothing about the next one.")
	return []TelegramToolSpec{
		{
			Name: ToolTelegramStatus, Description: "Report whether Telegram is configured in this build, whether this computer is logged in, and the logged-in account.",
			Schema: telegramSchema(nil, nil),
		},
		{
			Name: ToolTelegramLogin, Description: "Start a Telegram login with a QR code, or read the state of a login started before (pass login_id). The QR code is shown to the owner in the chat window; never quote a link. Never ask the owner for a password in the chat: the window asks for it.",
			Schema: telegramSchema(map[string]any{"login_id": telegramStringProp("The id of a login started before. Empty starts a new login.")}, nil),
		},
		{
			Name: ToolTelegramDialogs, Description: "List the chats of the logged-in account, newest first, one page at a time; the first page also shows the newest archived chats (archived true), where a new person's chat often lands. Continue with next_offset_token, or page the archive with archived.",
			Schema: telegramSchema(map[string]any{
				"limit":        telegramLimitProp("The page size, 1 to 100. Default 20."),
				"kinds":        map[string]any{"type": "array", "items": map[string]any{"type": "string", "enum": []string{"user", "group", "channel"}}, "uniqueItems": true, "description": "Keep only these kinds of chats. Empty keeps personal chats (user) only: name group or channel to list them."},
				"offset_token": telegramStringProp("The next_offset_token of the previous page."),
				"archived":     telegramBoolProp("List the archive instead of the main list."),
			}, nil),
		},
		{
			Name: ToolTelegramResolve, Description: "Turn a peer reference into the canonical chat, with its kind and title.",
			Schema: telegramSchema(map[string]any{"peer": peer}, []string{"peer"}),
		},
		{
			Name: ToolTelegramHistory, Description: "Read messages of one chat, newest first. Page with before_id (older) or after_id (newer), never both.",
			Schema: telegramSchema(map[string]any{
				"peer": peer, "limit": telegramLimitProp("The number of messages, 1 to 100. Default 20."),
				"before_id": telegramIDProp("Return messages older than this id."), "after_id": telegramIDProp("Return messages newer than this id."),
			}, []string{"peer"}),
		},
		{
			Name: ToolTelegramSearch, Description: "Find messages that contain a query, in one chat, or in the personal chats when peer is empty. To search a group or a channel, name it as peer.",
			Schema: telegramSchema(map[string]any{
				"peer": telegramStringProp("A chat, as in peer. Empty searches the personal chats only."), "query": telegramTextProp("The words to find."),
				"limit": telegramLimitProp("The number of messages, 1 to 100. Default 20."),
			}, []string{"query"}),
		},
		{
			Name: ToolTelegramDownloadMedia, Description: "Save the media of one message to this computer and return the local path.",
			Schema: telegramSchema(map[string]any{"peer": peer, "message_id": messageID}, []string{"peer", "message_id"}),
		},
		{
			Name: ToolTelegramSend, Write: true, Description: "Send a text message to a chat as the logged-in account. It goes as the owner's own message, exactly as written, without a signature; set sign only when the owner asked to sign it. The answer says whether it was signed." + telegramWriteRule,
			Schema: telegramSchema(map[string]any{"peer": peer, "text": text, "reply_to_id": replyTo, "silent": telegramBoolProp("Send without a notification sound."), "sign": sign}, []string{"peer", "text"}),
		},
		{
			Name: ToolTelegramSendMedia, Write: true, Description: "Send a local file to a chat, with an optional caption. Set sign only when the owner asked to sign it." + telegramWriteRule,
			Schema: telegramSchema(map[string]any{"peer": peer, "path": telegramStringProp("The local file to send."), "caption": telegramStringProp("The text attached to the file."), "reply_to_id": replyTo, "sign": sign}, []string{"peer", "path"}),
		},
		{
			Name: ToolTelegramReply, Write: true, Description: "Send a text message as a reply to a message of a chat. It goes as the owner's own message, exactly as written, without a signature; set sign only when the owner asked to sign it. The answer says whether it was signed." + telegramWriteRule,
			Schema: telegramSchema(map[string]any{"peer": peer, "reply_to_id": telegramIDProp("The id of the message to answer."), "text": text, "sign": sign}, []string{"peer", "reply_to_id", "text"}),
		},
		{
			Name: ToolTelegramForward, Write: true, Description: "Copy messages from one chat to another. With sign, a signed line follows them." + telegramWriteRule,
			Schema: telegramSchema(map[string]any{"from_peer": telegramStringProp("The chat the messages come from."), "message_ids": telegramIDsProp("The ids of the messages to copy."), "to_peer": telegramStringProp("The chat the copies go to."), "sign": sign}, []string{"from_peer", "message_ids", "to_peer"}),
		},
		{
			Name: ToolTelegramReact, Write: true, Description: "Set an emoji reaction on a message. An empty emoji removes the reaction." + telegramWriteRule,
			Schema: telegramSchema(map[string]any{"peer": peer, "message_id": messageID, "emoji": telegramStringProp("One emoji, or empty to remove the reaction.")}, []string{"peer", "message_id"}),
		},
		{
			Name: ToolTelegramMarkRead, Write: true, Description: "Mark a chat read up to a message id. This changes what the owner sees in Telegram, so it is a write." + telegramWriteRule,
			Schema: telegramSchema(map[string]any{"peer": peer, "max_id": telegramIDProp("The newest message id to mark read.")}, []string{"peer", "max_id"}),
		},
		{
			Name: ToolTelegramEdit, Write: true, Description: "Change the text of a message the account sent. Set sign only when the owner asked to sign this message; a signature line at the start of the text, as older versions wrote it, is dropped." + telegramWriteRule,
			Schema: telegramSchema(map[string]any{"peer": peer, "message_id": messageID, "text": text, "sign": sign}, []string{"peer", "message_id", "text"}),
		},
		{
			Name: ToolTelegramDelete, Write: true, Description: "Delete messages the account sent. With revoke, they are also removed for the other side where Telegram allows it." + telegramWriteRule,
			Schema: telegramSchema(map[string]any{"peer": peer, "message_ids": telegramIDsProp("The ids of the messages to delete."), "revoke": telegramBoolProp("Remove the messages for the other side too.")}, []string{"peer", "message_ids"}),
		},
	}
}

// telegramSchema is a strict object schema over props; required lists the properties a call must carry.
func telegramSchema(props map[string]any, required []string) map[string]any {
	if props == nil {
		props = map[string]any{}
	}
	schema := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

// telegramWriteRule is the rule every Telegram write tool gives the model: the owner's request decides, and an unknown result is asked about, never sent again.
const telegramWriteRule = " Only for what the owner asked for. If the result is unknown, never send it again: ask the owner."

// telegramStringProp is a string property with its description.
func telegramStringProp(description string) map[string]any {
	return map[string]any{"type": "string", "description": description}
}

// telegramTextProp is a non-empty text property of at most telegramMaxText characters.
func telegramTextProp(description string) map[string]any {
	return map[string]any{"type": "string", "minLength": 1, "maxLength": telegramMaxText, "description": description}
}

// telegramIDProp is a positive message id property.
func telegramIDProp(description string) map[string]any {
	return map[string]any{"type": "integer", "minimum": 1, "description": description}
}

// telegramIDsProp is a non-empty list of at most telegramMaxBatch positive message ids.
func telegramIDsProp(description string) map[string]any {
	return map[string]any{"type": "array", "minItems": 1, "maxItems": telegramMaxBatch, "items": map[string]any{"type": "integer", "minimum": 1}, "description": description}
}

// telegramLimitProp is a page size from 1 to telegramMaxBatch.
func telegramLimitProp(description string) map[string]any {
	return map[string]any{"type": "integer", "minimum": 1, "maximum": telegramMaxBatch, "description": description}
}

// telegramBoolProp is a boolean property with its description.
func telegramBoolProp(description string) map[string]any {
	return map[string]any{"type": "boolean", "description": description}
}
