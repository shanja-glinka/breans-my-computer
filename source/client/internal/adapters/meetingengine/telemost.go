package meetingengine

import "strings"

// Yandex Telemost. Selectors follow vexa-audio-run (Apache-2.0, join/src/telemost) and telemost-rec-bot (MIT, telemost.py).
// The sound is one mixed track; who speaks comes from the signalling the page script reads.
func telemostSpec() spec {
	return spec{
		url:  func(link, _ string) string { return link },
		lang: "ru-RU",
		prelude: []rule{
			button("^(Продолжить в браузере|Открыть в браузере|Продолжить как гость|Войти как гость|Continue in browser|Continue in the browser)$"),
			button("^(Разрешить необходимые|Allow essential cookies|Allow all|Принять)$"),
			button("^(Звучит отлично|Понятно|Отлично|Закрыть ознакомление)$"),
		},
		nameInput: []rule{
			css(`input[data-testid="orb-textinput-input"]`),
			css(`input[placeholder*="имя" i]:not([placeholder*="оиск" i])`),
			css(`input[placeholder*="name" i]:not([placeholder*="earch" i])`),
		},
		devicesOff: []rule{
			css(`button[data-testid="turn-off-mic-button"], button[title*="Выключить микрофон" i], button[aria-label*="Выключить микрофон" i], button[aria-label*="Turn off microphone" i]`),
			css(`button[data-testid="turn-off-camera-button"], button[title*="Выключить камеру" i], button[aria-label*="Выключить камеру" i], button[aria-label*="Turn off camera" i]`),
		},
		join: []rule{
			css(`button[data-testid="enter-conference-button"]`),
			button("^(Подключиться|Присоединиться|Join|Join meeting)$"),
		},
		inside: []rule{
			css(`button[data-testid="leave-conference-button"], button[data-testid="disconnect-button"], button[data-testid*="hangup" i]`),
			css(`button[title*="Выйти из встречи" i], button[aria-label*="Выйти из встречи" i], button[title*="Покинуть" i], button[aria-label*="Покинуть" i], button[aria-label*="Завершить звонок" i]`),
			css(`button[title*="Leave" i], button[aria-label*="Leave" i], button[title*="Hang up" i], button[aria-label*="Hang up" i]`),
		},
		waiting: []rule{
			text(strings.Join([]string{
				"ожидайте.{0,60}(организатор|подтверд|разреш)", "подождите.{0,60}(организатор|подключ|впуст)",
				"запрос.{0,40}(подключ|участ).{0,40}отправлен", "организатор скоро", "waiting.{0,40}(host|organizer|admit)",
				"request.{0,20}join.{0,20}sent",
			}, "|")),
		},
		refusals: []refusalRule{
			{ReasonBadLink, []rule{text("такого звонка нет|встречи не существует|такой встречи нет|ссылка.{0,30}(недействительн|неверн)|meeting (does not|doesn't) exist")}},
			{ReasonEnded, []rule{text("встреча завершена|звонок завершен|meeting has ended")}},
			{ReasonNotAdmitted, []rule{text("запрос.{0,30}(отклон|отказ)|вам отказано|join request.{0,20}(denied|rejected)")}},
			{ReasonNeedsSignIn, []rule{text("войдите.{0,60}чтобы.{0,20}(подключиться|присоединиться)|sign in to join")}},
			{ReasonBlocked, []rule{text("доступ запрещ|доступ к (встрече|звонку) запрещ|access denied|браузер не поддерживается|browser is not supported")}},
		},
		ended: []rule{
			text("вас удалили|встреча.{0,20}завершена|звонок.{0,20}завершен|you.{0,20}removed.{0,20}meeting|meeting.{0,10}ended|call.{0,10}ended"),
			button("^(Подключиться снова|Rejoin)$"),
		},
		leave: []rule{
			css(`button[data-testid="leave-conference-button"], button[data-testid="disconnect-button"], button[title*="Выйти из встречи" i], button[aria-label*="Выйти из встречи" i]`),
			button("^(Выйти из встречи|Выйти из звонка|Покинуть|Выйти|Leave)$"),
		},
		participantsJS: "window.__meetingHook && window.__meetingHook.participants ? window.__meetingHook.participants() : null",
		// The chat of Telemost has not been checked in a live meeting.
		chat: chatSpec{
			open:    []rule{button("^(Чат|Chat)$")},
			input:   []rule{css(`textarea[placeholder*="ообщени" i], [contenteditable="true"][aria-label*="ообщени" i], textarea[placeholder*="message" i]`)},
			message: `[class*="ChatMessage"], [data-testid*="message-item"]`,
			sender:  `[class*="author" i], [data-testid*="author"]`,
			text:    `[class*="text" i], [data-testid*="message-text"]`,
		},
		exclude: `[class*="ChatMessage"], [class*="chat" i] [class*="message" i]`,
	}
}
