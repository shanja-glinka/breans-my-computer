package meetingengine

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode"
)

//go:embed hook.js
var hookScript string

//go:embed probe.js
var probeScript string

// Phase is where the bot stands. A phase is reported only on a positive sign of the page.
type Phase string

// The phases.
const (
	PhaseJoining     Phase = "joining"
	PhaseWaitingRoom Phase = "waiting_room"
	PhaseInMeeting   Phase = "in_meeting"
	PhaseEnded       Phase = "ended"
	PhaseRefused     Phase = "refused"
)

// Reason says why the bot was refused or why a meeting ended.
type Reason string

// The reasons.
const (
	ReasonNeedsSignIn   Reason = "needs_sign_in"
	ReasonNotAdmitted   Reason = "not_admitted"
	ReasonCaptcha       Reason = "captcha"
	ReasonBadLink       Reason = "bad_link"
	ReasonEnded         Reason = "ended"
	ReasonBlocked       Reason = "blocked"
	ReasonTimeout       Reason = "timeout"
	ReasonLayoutChanged Reason = "layout_changed"
	// Reasons the bot left by itself.
	ReasonLeft       Reason = "left"
	ReasonStopPhrase Reason = "stop_phrase"
	ReasonAlone      Reason = "alone"
	ReasonTooLong    Reason = "time_limit"
	ReasonStopped    Reason = "stopped"
	// ReasonAnnouncementFailed ends a meeting under an account whose participants could not be told about the notes.
	ReasonAnnouncementFailed Reason = "announcement_failed"
	// ReasonBusy refuses a meeting whose profile another meeting or a sign-in window holds.
	ReasonBusy Reason = "busy"
)

// Refusal reports that the bot did not get into the meeting. Detail is a fixed description without page content or the link.
type Refusal struct {
	Reason Reason
	Detail string
}

func (r *Refusal) Error() string { return "meetingengine: " + string(r.Reason) + ": " + r.Detail }

// Is makes a refusal of a busy profile match [ErrProfileBusy].
func (r *Refusal) Is(target error) bool { return r.Reason == ReasonBusy && target == ErrProfileBusy }

// refusalDetail is the description of each refusal.
func refusalDetail(r Reason) string {
	switch r {
	case ReasonNeedsSignIn:
		return "the meeting asks for an account"
	case ReasonNotAdmitted:
		return "the bot was not let in"
	case ReasonCaptcha:
		return "the service asks to prove that the guest is a person; the bot does not do that"
	case ReasonBadLink:
		return "the link does not open a meeting (wrong, expired or without its password)"
	case ReasonEnded:
		return "the meeting is over"
	case ReasonBlocked:
		return "the service does not admit this browser or this guest"
	case ReasonTimeout:
		return "the service did not finish letting the bot in"
	case ReasonLayoutChanged:
		return "the page of the service is not recognised: it may have changed"
	case ReasonBusy:
		return "the sign-in profile is in use by another meeting or an open sign-in window"
	case ReasonLeft, ReasonStopPhrase, ReasonAlone, ReasonTooLong, ReasonStopped, ReasonAnnouncementFailed:
	}
	return string(r)
}

func refused(r Reason) *Refusal { return &Refusal{Reason: r, Detail: refusalDetail(r)} }

// rule is one sign on a page: see probe.js.
type rule struct {
	S string `json:"s,omitempty"`
	T string `json:"t,omitempty"`
}

func css(selector string) rule { return rule{S: selector} }

func button(pattern string) rule {
	return rule{S: "button, [role=button], [role=menuitem], a", T: pattern}
}

func text(pattern string) rule { return rule{T: pattern} }

type refusalRule struct {
	reason Reason
	rules  []rule
}

// spec is what the engine knows about the pages of one platform.
type spec struct {
	// url turns the canonical link into the address to open for name.
	url   func(link, name string) string
	lang  string
	chat  chatSpec
	leave []rule
	// prelude is clicked whenever shown before the bot is in: banners, "continue in the browser".
	prelude []rule
	// nameInput must hold the bot's name before join is clicked.
	nameInput  []rule
	devicesOff []rule
	join       []rule
	// afterJoin is clicked a few times once in: for Zoom, to connect the sound.
	afterJoin []rule
	// inside is the positive sign of being in the meeting; insideAlso, when set, must show too.
	inside     []rule
	insideAlso []rule
	// insideJS, when set, is an expression that must be true as well.
	insideJS string
	captcha  []rule
	waiting  []rule
	refusals []refusalRule
	// listsSelf says that the bot is among those participantsJS returns.
	listsSelf bool
	// aloneByTracks tells that the bot is alone by the absence of incoming tracks and of tiles of others.
	aloneByTracks bool
	// details replaces the description of a refusal where the platform says less than the common one does.
	details map[Reason]string
	ended   []rule
	// exclude selects the containers of the chat, left out of the page text.
	exclude string

	// Who is there and who speaks. participantsJS returns the names of the others; speakers selects tiles of those who
	// speak; tracksJS returns a {track id: name} object; count selects a participant counter.
	participantsJS string
	tiles          map[string]string
	speakers       map[string]string
	tracksJS       string
	count          string

	leaveJS string
}

type chatSpec struct {
	open    []rule
	input   []rule
	send    []rule
	message string
	sender  string
	text    string
	sendJS  string // a function of the text
	readJS  string // an expression returning [{id, sender, text}]
	shownJS string // with sendJS: a function of a text returning how many of the bot's own messages carry it
}

// captchaRules are the challenges of the common services. A CAPTCHA is reported, never solved.
func captchaRules() []rule {
	return []rule{
		css(`iframe[src*="recaptcha/api2/bframe"], iframe[src*="recaptcha/enterprise/bframe"]`),
		css(`iframe[title*="recaptcha challenge" i], iframe[title*="hcaptcha challenge" i]`),
		css(`iframe[src*="challenges.cloudflare.com"], .CheckboxCaptcha, .AdvancedCaptcha`),
		css(`form[action*="showcaptcha"]`),
		text("confirm (that )?you('re| are) not a robot|подтвердите,? что (запросы отправляли вы|вы не робот)"),
	}
}

func specFor(p Platform) (spec, bool) {
	var s spec
	switch p {
	case Telemost:
		s = telemostSpec()
	case Meet:
		s = meetSpec()
	case Zoom:
		s = zoomSpec()
	case Teams:
		s = teamsSpec()
	case Jitsi:
		s = jitsiSpec()
	default:
		return spec{}, false
	}
	s.captcha = captchaRules()
	return s, true
}

// look is what one query of the page saw.
type look struct {
	hits    map[string]bool
	signIn  bool
	blocked bool
}

// barrier is what stands between the bot and any meeting: a challenge, a sign-in, a page that was not let load.
func barrier(l look) Reason {
	switch {
	case l.hits["captcha"]:
		return ReasonCaptcha
	case l.signIn:
		return ReasonNeedsSignIn
	case l.blocked:
		return ReasonBlocked
	}
	return ""
}

// refusal is what the page says explicitly against the bot, or "".
func refusal(s spec, l look) Reason {
	if r := barrier(l); r != "" {
		return r
	}
	for i, r := range s.refusals {
		if l.hits[fmt.Sprintf("refusal%d", i)] {
			return r.reason
		}
	}
	return ""
}

// decide turns what the page shows into a phase. The order matters: a challenge, a waiting room and an explicit refusal win
// over controls that look like a meeting, and nothing but the positive sign makes the bot a participant.
func decide(s spec, l look) (Phase, Reason) {
	if r := barrier(l); r != "" {
		return PhaseRefused, r
	}
	if l.hits["waiting"] {
		return PhaseWaitingRoom, ""
	}
	if r := refusal(s, l); r != "" {
		return PhaseRefused, r
	}
	if l.hits["inside"] && (len(s.insideAlso) == 0 || l.hits["insideAlso"]) && (s.insideJS == "" || l.hits["insideJS"]) {
		return PhaseInMeeting, ""
	}
	return PhaseJoining, ""
}

// errNoChat reports that the chat of the meeting cannot be used.
var errNoChat = errors.New("meetingengine: the meeting chat is not available")

// ChatMessage is one message of the meeting chat. It is untrusted data.
type ChatMessage struct {
	Sender string
	Text   string
}

// adapter is the common face of the platforms.
type adapter interface {
	// Join enters the meeting under name, reporting the phases before being in; a refusal is a *Refusal.
	Join(ctx context.Context, name string, report func(Phase)) error
	// Participants are the others; known is false when the page does not tell.
	Participants(ctx context.Context) (names []string, count int, known bool)
	// Speaking are the names the page marks as speaking now.
	Speaking(ctx context.Context) []string
	// TrackNames maps audio track ids to names where the platform keeps one track per person.
	TrackNames(ctx context.Context) map[string]string
	SendChat(ctx context.Context, text string) error
	// Announce is SendChat that succeeds only when the chat shows the message.
	Announce(ctx context.Context, text string) error
	// ReadChat returns the messages not returned before.
	ReadChat(ctx context.Context) ([]ChatMessage, error)
	// Ended reports that the bot is no longer in the meeting.
	Ended(ctx context.Context) (Reason, bool, error)
	Leave(ctx context.Context) error
}

// pageMeeting is an adapter driven by a spec.
type pageMeeting struct {
	b    *browser
	link Link
	spec spec
	name string
	// waitingLimit and joinLimit bound the two waits of Join.
	waitingLimit time.Duration
	joinLimit    time.Duration
	poll         time.Duration

	// account is a meeting under the owner's sign-in: the service shows the name of the account, not of the bot.
	account bool
	misses  int
	// The chat: how often each message was seen, the order of those keys, whether the history is known, and the first
	// message of the bot, above which everything is history.
	seen   map[string]int
	keys   []string
	primed bool
	anchor string
}

func newPageMeeting(b *browser, link Link, s spec) *pageMeeting {
	return &pageMeeting{
		b: b, link: link, spec: s, waitingLimit: 10 * time.Minute, joinLimit: 90 * time.Second,
		poll: 500 * time.Millisecond, seen: map[string]int{},
	}
}

// probe runs one operation of probe.js in the page.
func (m *pageMeeting) probe(ctx context.Context, session, op string, arg, out any) error {
	a, err := json.Marshal(arg)
	if err != nil {
		return err
	}
	o, _ := json.Marshal(op)
	return m.b.eval(ctx, session, "("+strings.TrimSpace(stripComments(probeScript))+")("+string(o)+","+string(a)+")", out)
}

// stripComments drops the leading comment lines of an embedded script.
func stripComments(src string) string {
	for strings.HasPrefix(src, "//") {
		_, src, _ = strings.Cut(src, "\n")
	}
	return src
}

// act runs an operation in the page and its frames until one of them does it.
func (m *pageMeeting) act(ctx context.Context, op string, arg any) (session string, done bool) {
	for _, s := range m.b.sessions() {
		var ok bool
		if m.probe(ctx, s, op, arg, &ok) == nil && ok {
			return s, true
		}
	}
	return "", false
}

func (m *pageMeeting) click(ctx context.Context, rules []rule) bool {
	if len(rules) == 0 {
		return false
	}
	_, ok := m.act(ctx, "click", map[string]any{"rules": rules})
	return ok
}

func (m *pageMeeting) has(ctx context.Context, rules []rule) bool {
	for _, s := range m.b.sessions() {
		var v struct{ Found bool }
		if m.probe(ctx, s, "value", map[string]any{"rules": rules}, &v) == nil && v.Found {
			return true
		}
	}
	return false
}

func (m *pageMeeting) observe(ctx context.Context) (look, error) {
	sets := map[string][]rule{
		"captcha": m.spec.captcha, "waiting": m.spec.waiting, "inside": m.spec.inside, "insideAlso": m.spec.insideAlso,
		"ended": m.spec.ended, "join": m.spec.join, "nameInput": m.spec.nameInput,
	}
	for i, r := range m.spec.refusals {
		sets[fmt.Sprintf("refusal%d", i)] = r.rules
	}
	l := look{hits: map[string]bool{}}
	var first error
	ok := false
	for _, session := range m.b.sessions() {
		var res struct {
			Hits map[string]bool `json:"hits"`
			Host string          `json:"host"`
		}
		if err := m.probe(ctx, session, "state", map[string]any{"sets": sets, "exclude": m.spec.exclude}, &res); err != nil {
			if first == nil {
				first = err
			}
			continue
		}
		ok = true
		for k, v := range res.Hits {
			l.hits[k] = l.hits[k] || v
		}
		if session == m.b.pageSession() && signInHost(m.link.Platform, res.Host) {
			l.signIn = true
		}
	}
	if m.spec.insideJS != "" {
		var in bool
		_ = m.b.eval(ctx, m.b.pageSession(), m.spec.insideJS, &in)
		l.hits["insideJS"] = in
	}
	l.blocked = m.b.blockedHost() != ""
	if !ok {
		return l, first
	}
	return l, nil
}

// Join enters the meeting. The join button is pressed only while the name field holds the bot's name, so that the others
// always see who came.
func (m *pageMeeting) Join(ctx context.Context, name string, report func(Phase)) error {
	m.name = name
	if err := m.b.navigate(ctx, m.spec.url(m.link.URL, name)); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if m.b.blockedHost() != "" {
			return refused(ReasonBlocked)
		}
		return &Refusal{Reason: ReasonBadLink, Detail: "the page of the meeting did not load"}
	}
	report(PhaseJoining)
	phase := PhaseJoining
	deadline := time.Now().Add(m.joinLimit)
	var waitingSince, clicked, signInSince, joinShown time.Time
	sawForm := false
	failures := 0
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(m.poll):
		}
		l, err := m.observe(ctx)
		if err != nil {
			// A page being replaced refuses the query for a moment.
			failures++
			if failures > 40 {
				return fmt.Errorf("meetingengine: the page cannot be read: %w", err)
			}
			continue
		}
		failures = 0
		next, reason := decide(m.spec, l)
		// A sign-in that is still good passes through the sign-in pages of the service on its way.
		if !l.signIn {
			signInSince = time.Time{}
		} else if m.account && next == PhaseRefused && reason == ReasonNeedsSignIn {
			if signInSince.IsZero() {
				signInSince = time.Now()
			}
			if time.Since(signInSince) < 15*time.Second {
				continue
			}
		}
		switch next {
		case PhaseInMeeting:
			m.connectSound(ctx)
			return nil
		case PhaseRefused:
			r := refused(reason)
			if detail := m.spec.details[reason]; detail != "" {
				r.Detail = detail
			}
			if m.account && reason == ReasonNeedsSignIn {
				r.Detail = "the profile is not signed in or its sign-in has expired: sign in again"
			}
			return r
		case PhaseWaitingRoom:
			if phase != PhaseWaitingRoom {
				phase = next
				report(next)
			}
			if waitingSince.IsZero() {
				waitingSince = time.Now()
			}
			if time.Since(waitingSince) > m.waitingLimit {
				return refused(ReasonNotAdmitted)
			}
			continue
		case PhaseJoining, PhaseEnded:
		}
		if phase == PhaseWaitingRoom {
			phase = PhaseJoining
			report(phase)
			deadline = time.Now().Add(m.joinLimit)
		}
		sawForm = sawForm || l.hits["nameInput"] || l.hits["join"]
		if time.Now().After(deadline) {
			if sawForm && (l.hits["nameInput"] || m.account && l.hits["join"]) {
				return refused(ReasonTimeout)
			}
			return refused(ReasonLayoutChanged)
		}
		m.click(ctx, m.spec.prelude)
		ready := l.hits["nameInput"] && m.fillName(ctx, name)
		// Under an account there is no name to fill: the button is pressed after it has stood for a few seconds.
		if !l.hits["join"] {
			joinShown = time.Time{}
		} else if m.account && !ready {
			if joinShown.IsZero() {
				joinShown = time.Now()
			}
			ready = time.Since(joinShown) > 5*time.Second
		}
		if ready && l.hits["join"] && time.Since(clicked) > 5*time.Second {
			for _, s := range m.b.sessions() {
				_ = m.probe(ctx, s, "clickAll", map[string]any{"rules": m.spec.devicesOff}, nil)
			}
			if m.click(ctx, m.spec.join) {
				clicked = time.Now()
			}
		}
	}
}

// fillName puts the name into the name field and reports that it stands there.
func (m *pageMeeting) fillName(ctx context.Context, name string) bool {
	for _, s := range m.b.sessions() {
		var v struct {
			Found bool
			Value string
		}
		arg := map[string]any{"rules": m.spec.nameInput}
		if m.probe(ctx, s, "value", arg, &v) != nil || !v.Found {
			continue
		}
		if strings.TrimSpace(v.Value) == name {
			return true
		}
		var focused bool
		if m.probe(ctx, s, "focus", arg, &focused) == nil && focused {
			_ = m.b.cdp.call(ctx, s, "Input.insertText", map[string]any{"text": name}, nil)
		}
		return false
	}
	return false
}

// connectSound presses the buttons that connect the incoming sound, for a few seconds.
func (m *pageMeeting) connectSound(ctx context.Context) {
	if len(m.spec.afterJoin) == 0 {
		return
	}
	for range 10 {
		m.click(ctx, m.spec.afterJoin)
		select {
		case <-ctx.Done():
			return
		case <-time.After(m.poll):
		}
	}
}

// Ended reports that the bot is out of the meeting: the page refuses it or says so, or the positive sign is gone too long.
func (m *pageMeeting) Ended(ctx context.Context) (Reason, bool, error) {
	select {
	case <-m.b.exited:
		return ReasonBlocked, true, errBrowserGone
	default:
	}
	l, err := m.observe(ctx)
	var why Reason
	if err == nil {
		why = refusal(m.spec, l)
	}
	// An explicit refusal wins over controls of a meeting that are still on the page.
	if err == nil && why == "" && l.hits["inside"] && (m.spec.insideJS == "" || l.hits["insideJS"]) {
		m.misses = 0
		return "", false, nil
	}
	m.misses++
	switch {
	case m.misses >= 2 && why != "":
		return why, true, nil
	case m.misses >= 2 && l.hits["ended"]:
		return ReasonEnded, true, nil
	case m.misses >= 30:
		return ReasonLayoutChanged, true, nil
	}
	return "", false, nil
}

// Participants are the names of the others and their number, when the page tells.
func (m *pageMeeting) Participants(ctx context.Context) (names []string, count int, known bool) {
	var seen []string
	switch {
	case m.spec.participantsJS != "":
		for _, s := range m.b.sessions() {
			var got *[]string
			if m.b.eval(ctx, s, m.spec.participantsJS, &got) == nil && got != nil {
				// The bot is taken off once: by number where the list carries it, else by its name.
				if m.spec.listsSelf {
					count = max(0, len(*got)-1)
				} else {
					for _, n := range *got {
						if cleanText(n, maxNameRunes) != m.name {
							count++
						}
					}
				}
				return m.others(*got), count, true
			}
		}
	case m.spec.tiles != nil:
		seen = m.names(ctx, m.spec.tiles)
	}
	if m.spec.count != "" {
		var n int
		if m.probe(ctx, m.b.pageSession(), "count", map[string]any{"selector": m.spec.count}, &n) == nil && n > 0 {
			return m.others(seen), n - 1, true
		}
	}
	others := m.others(seen)
	if m.spec.aloneByTracks && len(others) == 0 && m.liveTracks(ctx) == 0 {
		return nil, 0, true
	}
	// Tiles show a part of the people at best: their number is not known from them.
	return others, 0, false
}

// liveTracks counts the incoming audio tracks of the page and its frames, -1 when one of them does not tell.
func (m *pageMeeting) liveTracks(ctx context.Context) int {
	total := 0
	for _, s := range m.b.sessions() {
		n := -1
		if m.b.eval(ctx, s, "window.__meetingHook ? window.__meetingHook.live() : -1", &n) != nil || n < 0 {
			return -1
		}
		total += n
	}
	return total
}

func (m *pageMeeting) names(ctx context.Context, arg map[string]string) []string {
	var out []string
	for _, s := range m.b.sessions() {
		var got []string
		if m.probe(ctx, s, "names", arg, &got) == nil {
			out = append(out, got...)
		}
	}
	return out
}

// others cleans names and drops the bot's own and repeats.
func (m *pageMeeting) others(names []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, n := range names {
		n = cleanText(n, maxNameRunes)
		if n == "" || seen[n] || n == m.name {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	return out
}

// Speaking are the names of those the page marks as speaking.
func (m *pageMeeting) Speaking(ctx context.Context) []string {
	if m.spec.speakers == nil {
		return nil
	}
	return m.others(m.names(ctx, m.spec.speakers))
}

// TrackNames maps audio tracks to names where the platform says so.
func (m *pageMeeting) TrackNames(ctx context.Context) map[string]string {
	if m.spec.tracksJS == "" {
		return nil
	}
	var raw map[string]string
	if m.b.eval(ctx, m.b.pageSession(), m.spec.tracksJS, &raw) != nil {
		return nil
	}
	for id, n := range raw {
		raw[id] = cleanText(n, maxNameRunes)
	}
	return raw
}

// Announce writes message and returns only when the chat of the page shows it: that is the sign that the others got it.
func (m *pageMeeting) Announce(ctx context.Context, message string) error {
	message = cleanText(message, maxChatRunes)
	if m.spec.chat.sendJS == "" && !m.openChat(ctx) {
		return errNoChat
	}
	before := m.shown(ctx, message)
	// A send that failed outright is tried again; one that only is not seen is not, so that nobody reads it twice.
	for attempt := 1; ; attempt++ {
		err := m.SendChat(ctx, message)
		if err == nil {
			break
		}
		if attempt == 3 {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(4 * m.poll):
		}
	}
	for range 20 {
		if m.shown(ctx, message) > before {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(m.poll):
		}
	}
	return errNoChat
}

// shown counts the messages of the chat that carry message.
func (m *pageMeeting) shown(ctx context.Context, message string) int {
	c := m.spec.chat
	if c.shownJS != "" {
		a, _ := json.Marshal(message)
		var n int
		_ = m.b.eval(ctx, m.b.pageSession(), "("+c.shownJS+")("+string(a)+")", &n)
		return n
	}
	n := 0
	for _, s := range m.b.sessions() {
		var got []struct {
			Text string `json:"text"`
		}
		if m.probe(ctx, s, "chat", map[string]string{"message": c.message, "sender": c.sender, "text": c.text}, &got) != nil {
			continue
		}
		for _, g := range got {
			if strings.Contains(cleanText(g.Text, 4*maxChatRunes), message) {
				n++
			}
		}
	}
	return n
}

// SendChat writes one message into the meeting chat.
func (m *pageMeeting) SendChat(ctx context.Context, message string) error {
	message = cleanText(message, maxChatRunes)
	if message == "" {
		return errNoChat
	}
	c := m.spec.chat
	if c.sendJS != "" {
		a, _ := json.Marshal(message)
		var ok bool
		if err := m.b.eval(ctx, m.b.pageSession(), "("+c.sendJS+")("+string(a)+")", &ok); err != nil || !ok {
			return errNoChat
		}
		m.wrote(message)
		return nil
	}
	if !m.openChat(ctx) {
		return errNoChat
	}
	session, ok := m.act(ctx, "focus", map[string]any{"rules": c.input})
	if !ok {
		return errNoChat
	}
	if err := m.b.cdp.call(ctx, session, "Input.insertText", map[string]any{"text": message}, nil); err != nil {
		return err
	}
	time.Sleep(200 * time.Millisecond)
	if m.click(ctx, c.send) {
		m.wrote(message)
		return nil
	}
	for _, kind := range []string{"keyDown", "keyUp"} {
		key := map[string]any{"type": kind, "key": "Enter", "code": "Enter", "windowsVirtualKeyCode": 13, "text": "\r"}
		if err := m.b.cdp.call(ctx, session, "Input.dispatchKeyEvent", key, nil); err != nil {
			return err
		}
	}
	m.wrote(message)
	return nil
}

// wrote keeps the first message of the bot in the chat.
func (m *pageMeeting) wrote(message string) {
	if m.anchor == "" {
		m.anchor = message
	}
}

func (m *pageMeeting) openChat(ctx context.Context) bool {
	c := m.spec.chat
	if len(c.input) == 0 {
		return false
	}
	// The toggle also closes the panel: it is pressed only while the field is not shown.
	if m.has(ctx, c.input) {
		return true
	}
	if !m.click(ctx, c.open) {
		return false
	}
	for range 10 {
		time.Sleep(200 * time.Millisecond)
		if m.has(ctx, c.input) {
			return true
		}
	}
	return false
}

// chatEntry is one message as the page lists it.
type chatEntry struct {
	ID     any    `json:"id"`
	Sender string `json:"sender"`
	Text   string `json:"text"`
}

// ReadChat returns new messages. Those written before the bot came are not reported.
func (m *pageMeeting) ReadChat(ctx context.Context) ([]ChatMessage, error) {
	c := m.spec.chat
	var raw []chatEntry
	switch {
	case c.readJS != "":
		if err := m.b.eval(ctx, m.b.pageSession(), c.readJS, &raw); err != nil {
			return nil, err
		}
	case c.message != "":
		for _, s := range m.b.sessions() {
			var got []chatEntry
			if m.probe(ctx, s, "chat", map[string]string{"message": c.message, "sender": c.sender, "text": c.text}, &got) == nil {
				raw = append(raw, got...)
			}
		}
	default:
		return nil, nil
	}
	// An empty list of a panel that is not open says nothing about the history.
	return m.fresh(raw, m.primed || c.readJS != "" || len(raw) > 0 || m.has(ctx, c.input)), nil
}

// maxChatKeys bounds the memory of messages already seen; far more than a page lists at once.
const maxChatKeys = 5000

// fresh picks the messages of one look that were not seen before. open says that the look could see the chat. History is
// what stands above the bot's own first message, whenever it loads; while that message is not shown, what the first look
// of an open chat saw.
func (m *pageMeeting) fresh(raw []chatEntry, open bool) []ChatMessage {
	own := -1
	for i, r := range raw {
		if m.anchor != "" && cleanText(r.Text, maxChatRunes) == m.anchor {
			own = i
		}
	}
	count := map[string]int{}
	var out []ChatMessage
	for i, r := range raw {
		msg := ChatMessage{Sender: cleanText(r.Sender, maxNameRunes), Text: cleanText(r.Text, maxChatRunes)}
		key := msg.Sender + "\x00" + msg.Text
		if r.ID != nil {
			key += "\x00" + fmt.Sprint(r.ID)
		}
		count[key]++
		if count[key] <= m.seen[key] {
			continue
		}
		if m.seen[key] == 0 {
			m.keys = append(m.keys, key)
		}
		m.seen[key] = count[key]
		news := m.primed
		if own >= 0 {
			news = i >= own
		}
		if news && msg.Text != "" {
			out = append(out, msg)
		}
	}
	for len(m.keys) > maxChatKeys {
		delete(m.seen, m.keys[0])
		m.keys = m.keys[1:]
	}
	m.primed = m.primed || open
	return out
}

// Leave presses the leave button.
func (m *pageMeeting) Leave(ctx context.Context) error {
	if m.spec.leaveJS != "" {
		if m.b.eval(ctx, m.b.pageSession(), m.spec.leaveJS, nil) == nil {
			time.Sleep(time.Second)
			return nil
		}
	}
	if m.click(ctx, m.spec.leave) {
		// Some platforms ask to confirm.
		time.Sleep(500 * time.Millisecond)
		m.click(ctx, []rule{button("^(Leave meeting|Leave|Покинуть|Выйти|Выйти из встречи)$")})
		time.Sleep(time.Second)
	}
	return nil
}

const (
	maxNameRunes = 80
	maxChatRunes = 1000
)

// cleanText bounds untrusted text of a page to one line without control characters.
func cleanText(s string, limit int) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	}), " ")
	if runes := []rune(s); len(runes) > limit {
		return string(runes[:limit])
	}
	return s
}

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return "?"
	}
	return u.Hostname()
}
