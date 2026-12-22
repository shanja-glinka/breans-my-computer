package meetingengine

import (
	"encoding/json"
	"net/url"
)

// Jitsi Meet (meet.jit.si, meet.ffmuc.net, 8x8.vc). Selectors and the address options follow vexa (Apache-2.0,
// join/src/jitsi). The page keeps one audio track per person and its own list of them, so names are exact.
func jitsiSpec() spec {
	const room = "window.APP && APP.conference && APP.conference._room"
	return spec{
		url:  jitsiURL,
		lang: "en-US",
		prelude: []rule{
			button("^(Continue as guest|Join as guest|Continue without an account|Join in browser|Launch in web)$"),
			button("^Continue without microphone( and camera)?$"),
		},
		nameInput: []rule{css(`#premeeting-name-input, .prejoin-input-area input`)},
		join:      []rule{css(`[data-testid="prejoin.joinMeeting"], .prejoin-preview-join-btn, [aria-label="Join meeting"]`)},
		inside:    []rule{css(`.hangup-button, [data-testid="toolbox.hangup"], [aria-label="Leave the meeting"], [aria-label*="hang up" i], #largeVideoContainer`)},
		insideJS:  "!!(" + room + " && APP.conference._room.isJoined())",
		waiting: []rule{
			css(`[data-testid="lobby.joiningMessage"], .lobby-screen`),
			text("asking to join|waiting for (a |the )?moderator|waiting for the host|conference has not yet started|waiting for an authenticated user"),
		},
		refusals: []refusalRule{
			{ReasonNotAdmitted, []rule{text("request to join has been (declined|rejected)|declined by a moderator")}},
			{ReasonBadLink, []rule{css(`input[name="lockKey"]`)}},
			{ReasonBlocked, []rule{text("you have been (banned|kicked)|browser is not supported|not allowed to join")}},
		},
		ended:          []rule{text("you have been kicked|kicked out of the meeting|meeting has been terminated|conference has ended|thank you for using|rejoin")},
		leave:          []rule{css(`.hangup-button, [data-testid="toolbox.hangup"], [aria-label="Leave the meeting"]`)},
		leaveJS:        "APP.conference.hangup(false)",
		participantsJS: room + " ? APP.conference._room.getParticipants().map((p) => p.getDisplayName() || '') : null",
		tracksJS: "(() => { const out = {}; if (" + room + ") for (const p of APP.conference._room.getParticipants()) " +
			"for (const t of p.getTracks()) if (t.getType() === 'audio' && t.getTrack() && p.getDisplayName()) out[t.getTrack().id] = p.getDisplayName(); return out; })()",
		chat: chatSpec{
			sendJS: "(message) => { APP.conference._room.sendTextMessage(message); return true; }",
			shownJS: "(message) => (window.APP && APP.store ? APP.store.getState()['features/chat'].messages : [])" +
				".filter((m) => m.messageType === 'local' && String(m.message).includes(message)).length",
			readJS: "(window.APP && APP.store ? APP.store.getState()['features/chat'].messages : [])" +
				".filter((m) => m.messageType !== 'local').slice(-100)" +
				".map((m) => ({ id: m.messageId || m.timestamp, sender: m.displayName || '', text: String(m.message || '') }))",
		},
		exclude: `#chatconversation, #sideToolbarContainer`,
	}
}

// jitsiURL sets through the address what the bot wants: its name, microphone and camera off, the join screen.
func jitsiURL(link, name string) string {
	quoted, _ := json.Marshal(name)
	return link + "#config.prejoinConfig.enabled=true&config.startWithAudioMuted=true&config.startWithVideoMuted=true" +
		"&config.disableDeepLinking=true&userInfo.displayName=" + url.PathEscape(string(quoted))
}
