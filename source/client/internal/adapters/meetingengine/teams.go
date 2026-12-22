package meetingengine

// Microsoft Teams through its web client. Selectors follow vexa (Apache-2.0, join/src/msteams and teams-capture).
func teamsSpec() spec {
	return spec{
		url:  func(link, _ string) string { return link },
		lang: "en-US",
		prelude: []rule{
			button("^(Continue on this browser|Join on the web instead)$"),
			button("^Continue without audio or video$"),
		},
		nameInput: []rule{css(`input[data-tid="prejoin-display-name-input"], input[placeholder*="name" i]:not([placeholder*="earch" i])`)},
		devicesOff: []rule{
			css(`[role="radio"][aria-label*="Computer audio"]`),
			css(`button[aria-label*="Turn off camera"], button[aria-label*="Turn camera off"], [data-tid="toggle-video"][aria-checked="true"]`),
			css(`button[aria-label*="Mute mic"], button[aria-label*="Turn off mic"], [data-tid="toggle-mute"][aria-checked="true"]`),
		},
		join:   []rule{css(`button[data-tid="prejoin-join-button"]`), button("^Join now$")},
		inside: []rule{css(`#hangup-button, button[data-tid="hangup-main-btn"]`)},
		waiting: []rule{text("someone (in the meeting )?(will|should) let you in|waiting for someone to let you in|please wait until someone admits you|" +
			"wait for someone to admit you|waiting to be admitted|you're in the lobby|request to join has been sent|we've let people in the meeting know")},
		refusals: []refusalRule{
			{ReasonNotAdmitted, []rule{text("you were denied|sorry, but you were denied|request to join was declined|no one let you in")}},
			{ReasonBadLink, []rule{text("meeting not found|we couldn't find (that|this|the) meeting|(link|meeting) (is )?(invalid|expired)|check the (link|meeting id)")}},
			{ReasonNeedsSignIn, []rule{text("sign in to join|you need to sign in|sign in to your account to join")}},
			{ReasonEnded, []rule{text("this meeting has ended")}},
			{ReasonBlocked, []rule{text("unsupported browser|browser isn't supported|you can't join this meeting|join failed")}},
		},
		ended: []rule{text("you've been removed|you have been removed|removed from (the )?meeting|meeting (has )?ended|call ended|you left the meeting")},
		leave: []rule{css(`#hangup-button, button[data-tid="hangup-main-btn"]`), button("^Leave$")},
		chat: chatSpec{
			open:    []rule{css(`button#chat-button, button[aria-label^="Chat" i]`)},
			input:   []rule{css(`[data-tid="ckeditor"][contenteditable="true"], [data-tid="ckeditor"] [contenteditable="true"]`)},
			send:    []rule{css(`button[data-tid="newMessageCommands-send"], button[name="send"]`)},
			message: `[data-tid="chat-pane-message"]`,
			sender:  `[data-tid="message-author-name"]`,
			text:    `[data-tid="messageBodyContent"], [id^="content-"]`,
		},
		exclude: `[data-tid="chat-pane-list"], [data-tid="message-pane-list-runway"], [data-tid="chat-pane-message"]`,
		tiles:   map[string]string{"tile": `[data-stream-type][data-tid]`},
		// The page has no counter: alone is when no sound track comes in and no tile of another one shows.
		aloneByTracks: true,
		speakers: map[string]string{
			"tile":     `[data-stream-type][data-tid]`,
			"speaking": `.vdi-frame-occlusion`,
		},
	}
}
