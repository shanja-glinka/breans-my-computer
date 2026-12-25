package meetingengine

// Zoom through its web client. Selectors follow vexa (Apache-2.0, join/src/zoom and zoom-capture). Who speaks comes from
// the active-speaker frame.
func zoomSpec() spec {
	const active = `.speaker-active-container__video-frame, .speaker-bar-container__video-frame--active`
	return spec{
		url:  func(link, _ string) string { return link },
		lang: "en-US",
		prelude: []rule{
			css(`#onetrust-reject-all-handler, #onetrust-accept-btn-handler`),
			css(`#wc_agree1`),
			button("^(I Agree|Continue without microphone and camera)$"),
		},
		nameInput: []rule{css(`#input-for-name, #inputname, input[placeholder="Your Name" i]`)},
		devicesOff: []rule{
			css(`#preview-audio-control-button[aria-label="Mute"]`),
			css(`#preview-video-control-button[aria-label="Stop Video"]`),
		},
		join: []rule{css(`button.preview-join-button, #joinBtn`)},
		// Without this Zoom sends no sound to the page.
		afterJoin: []rule{
			button("^(Join Audio by Computer|Join with Computer Audio)$"),
			css(`button.join-audio-container__btn[aria-label*="join audio" i]`),
		},
		inside: []rule{
			css(`.meeting-app button[aria-label="Leave"], button.footer__leave-btn`),
			css(`.meeting-app .footer button[aria-label*="Leave" i]`),
		},
		waiting: []rule{text("meeting host will let you in|waiting for the host to start|host has joined\\. we've let them know|" +
			"please wait for the host|you are in a waiting room|you are in the waiting room")},
		refusals: []refusalRule{
			{ReasonBadLink, []rule{text("this meeting link is invalid|invalid meeting id|this meeting id is not valid|meeting does not exist|\\(3,?001\\)")}},
			{ReasonBadLink, []rule{css(`#input-for-pwd`)}},
			{ReasonEnded, []rule{text("this meeting has been ended|this meeting has ended")}},
			// Before the sign-in rule: the page that turns programs away also offers a person to sign in.
			{ReasonBlocked, []rule{text("bots aren't allowed|must use zoom rtms|detected you may be a bot|browser is not supported")}},
			{ReasonNeedsSignIn, []rule{text("sign in to join|authentication is required|only authenticated users|requires authentication")}},
			{ReasonNotAdmitted, []rule{text("the host has declined|you have been removed")}},
		},
		ended: []rule{text("meeting has been ended|removed from the meeting|meeting has ended|meeting has been ended|ended by the host|" +
			"host ended the meeting|you have been removed|you have left the meeting")},
		leave: []rule{
			css(`button.leave-meeting-options__btn`),
			css(`.meeting-app button[aria-label="Leave"], button.footer__leave-btn`),
		},
		chat: chatSpec{
			open:    []rule{css(`button[aria-label*="open the chat" i], button[aria-label^="Chat" i]`), button("^Chat$")},
			input:   []rule{css(`.tiptap.ProseMirror, textarea.chat-box__chat-textarea, .chat-rtf-box__editor-outer [contenteditable="true"]`)},
			message: `.new-chat-message__container, .chat-message__container`,
			sender:  `.chat-item__sender, .chat-message__sender`,
			text:    `.new-chat-message__text-content, .chat-message__text-content, .chat-rtf-box__display`,
		},
		exclude:  `.chat-container, .new-chat-message__container, .chat-message__container`,
		count:    `.footer-button__number-counter`,
		tiles:    map[string]string{"tile": `.video-avatar__avatar-footer`},
		speakers: map[string]string{"tile": active, "name": `.video-avatar__avatar-footer`},
	}
}
