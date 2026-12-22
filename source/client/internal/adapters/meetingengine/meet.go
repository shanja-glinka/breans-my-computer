package meetingengine

// Google Meet, opened with its English interface. Selectors follow vexa (Apache-2.0, join/src/googlemeet/selectors.ts and
// gmeet-capture); its imitation of a person's hands is deliberately not taken. Who speaks comes from the tile indicators:
// Meet carries a few shared audio tracks, not one per person.
func meetSpec() spec {
	return spec{
		url:     func(link, _ string) string { return link + "?hl=en" },
		lang:    "en-US",
		prelude: []rule{button("^(Got it|Dismiss|Continue without microphone and camera)$")},
		nameInput: []rule{
			css(`input[aria-label="Your name"], input[placeholder="Your name"]`),
			css(`input[jsname][type="text"]:not([aria-hidden="true"])`),
		},
		devicesOff: []rule{css(`[aria-label*="Turn off microphone"]`), css(`[aria-label*="Turn off camera"]`)},
		join:       []rule{button("^(Ask to join|Join now)$")},
		inside:     []rule{css(`button[aria-label*="Leave call"]`)},
		// The waiting room has a leave button too.
		insideAlso: []rule{css(`[data-participant-id], button[aria-label*="Chat with everyone"], button[aria-label*="Show everyone"], button[aria-label^="People"]`)},
		waiting: []rule{text("asking to (be let in|join)|you'll join the call when someone lets you|waiting for the host to let you in|" +
			"please wait until a meeting host|you're in the waiting room")},
		refusals: []refusalRule{
			{ReasonBadLink, []rule{text("check your meeting code|invalid video call name|meeting not found")}},
			{ReasonNotAdmitted, []rule{text("denied your request|weren't allowed to join|no one responded to your request|request to join was denied")}},
			{ReasonEnded, []rule{text("this meeting has ended|meeting link expired")}},
			{ReasonNeedsSignIn, []rule{text("you can't join this video call|sign in to join")}},
			{ReasonBlocked, []rule{text("your browser isn't supported|unsupported browser|browser is not supported")}},
		},
		details: map[Reason]string{
			ReasonNeedsSignIn: "Meet does not let this guest in and does not say why: the meeting may admit only accounts, or its code is wrong",
		},
		ended: []rule{text("you left the meeting|meeting ended|call ended|you've been removed|you were removed")},
		leave: []rule{css(`button[aria-label*="Leave call"]`)},
		chat: chatSpec{
			open:    []rule{css(`button[aria-label*="Chat with everyone"], button[data-panel-id="2"]`)},
			input:   []rule{css(`textarea[aria-label*="message" i], textarea[placeholder*="message" i]`)},
			send:    []rule{css(`button[aria-label*="Send a message" i], button[aria-label="Send message"]`)},
			message: `[data-message-id]`,
			sender:  `[data-sender-name], .poVWob, .YTbUzc`,
			text:    `[jsname="dTKtvb"], [data-message-text]`,
		},
		exclude:   `[jsname="xySENc"], [data-message-id]`,
		listsSelf: true,
		participantsJS: "(() => { const people = new Map(); for (const el of document.querySelectorAll('[data-participant-id]')) " +
			"people.set(el.getAttribute('data-participant-id'), (el.querySelector('span.notranslate') || {}).textContent || ''); " +
			"return people.size ? [...people.values()] : null; })()",
		speakers: map[string]string{
			"tile": `[data-participant-id]`, "name": "span.notranslate",
			"speaking": `.Oaajhc, .HX2H7, .wEsLMd, .OgVli`,
		},
	}
}
