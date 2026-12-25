package meetingengine

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/speechengine"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/webpage"
)

// StopPhrase is what a participant writes into the chat to end the notes.
const StopPhrase = "стоп конспект"

// Request is one meeting to attend.
type Request struct {
	Link Link
	// Name is what the others see; it says whose bot this is and what it does.
	Name string
	// Announcement is written into the chat after entering; empty says that notes are taken and how to stop them.
	Announcement string
	// Tools is the installed toolset.
	Tools Toolset
	// WorkDir is a private directory of this meeting: sound waits there for recognition, and a picture of a refusal.
	WorkDir string
	// ProfileDir is a browser profile the owner signed in by hand (see [SignIn]); empty makes an empty one for this meeting.
	// With a profile the meeting is attended by SignInTools, the others see the name of the account, and the bot stays
	// only when its announcement is shown in the chat.
	ProfileDir string
	// SignInTools is the full browser, needed with ProfileDir.
	SignInTools SignInTools
	// Language is "", [speechengine.LanguageAuto], "ru" or another language code.
	Language string
	// Origin is what segment times count from; zero is the moment of entering.
	Origin time.Time
	// The limits; zero takes 10 minutes of waiting room, 4 hours of meeting and 3 minutes alone.
	WaitingRoomLimit time.Duration
	MaxDuration      time.Duration
	AloneLimit       time.Duration
	// Control carries the wishes of the owner while the meeting runs.
	Control <-chan Command
}

// Command is one wish of the owner. One field is set.
type Command struct {
	// Say is written into the chat.
	Say string
	// Leave ends the meeting for the bot.
	Leave bool
	// Language changes the recognition language.
	Language string
}

// Status is the state of the bot.
type Status struct {
	At    time.Time
	Phase Phase
	// Reason is set with PhaseRefused and PhaseEnded.
	Reason Reason
	// Detail describes a refusal or names a trouble: "chat_unavailable", "recognition_failed", "no_sound_capture".
	Detail string
	// Participants are the others, when the page tells.
	Participants []string
	// Screenshot is the path of a picture of the page at a refusal.
	Screenshot string
}

// Sink receives what happens. Calls do not overlap; an error ends the meeting.
type Sink interface {
	State(Status) error
	Utterance(Segment) error
	Chat(ChatMessage) error
}

// bindingName is the function the page script calls to hand data to the engine.
const bindingName = "__breansMeeting"

// Run attends one meeting until it ends, the owner or a participant stops it, or ctx ends. A meeting the bot did not get
// into returns a *[Refusal] after reporting it. Coming back after a break is the caller's: sound left in WorkDir by an
// earlier run is recognised first.
func Run(ctx context.Context, req Request, sink Sink) error {
	s, ok := specFor(req.Link.Platform)
	if !ok {
		return ErrLink
	}
	// The link is parsed again: a Link built by hand does not pass around the list of hosts.
	link, err := ParseLink(req.Link.URL)
	if err != nil || link.Platform != req.Link.Platform {
		return ErrLink
	}
	req.Name = cleanText(req.Name, 60)
	if req.Name == "" || req.WorkDir == "" {
		return errors.New("meetingengine: a meeting needs a name of the bot and a directory")
	}
	var program string
	var args []string
	if req.ProfileDir == "" {
		program, err = req.Tools.Browser()
	} else {
		program, err = req.SignInTools.Browser()
		args = []string{"--headless=new"}
	}
	if err != nil {
		return err
	}
	// The program and the models are checked against their pins once for the meeting.
	asr, err := req.Tools.Recognizer()
	if err != nil {
		return err
	}
	if req.ProfileDir != "" {
		release, err := lockProfile(req.ProfileDir)
		if errors.Is(err, ErrProfileBusy) {
			return reportRefusal(sink, refused(ReasonBusy))
		}
		if err != nil {
			return err
		}
		defer release() // after the browser has closed
	}
	a, err := newAttendance(req, sink)
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(a.scratch) }()
	a.transcribe = speechengine.Recognizer{Tools: req.Tools.Toolset, Program: asr, Scratch: a.scratch}.Batch
	config, _ := json.Marshal(map[string]bool{"telemost": link.Platform == Telemost})
	b, err := webpage.Launch(ctx, webpage.Options{
		Executable: program, ProfileDir: req.ProfileDir, Lang: s.lang, Args: args,
		Binding: bindingName, Script: pageScript(string(config)), OnBinding: a.receive,
		Allow: func(u string) bool { return allowedPage(link, u) },
	})
	if errors.Is(err, webpage.ErrUnguarded) {
		return reportRefusal(sink, &Refusal{Reason: ReasonBlocked, Detail: "the browser could not be forbidden to use the microphone and camera"})
	}
	if err != nil {
		return err
	}
	defer b.Close()
	m := newPageMeeting(b, link, s)
	m.account = req.ProfileDir != ""
	if req.WaitingRoomLimit > 0 {
		m.waitingLimit = req.WaitingRoomLimit
	}
	return a.attend(ctx, m, b.Screenshot)
}

// reportRefusal tells the sink why the meeting is not attended and returns the refusal.
func reportRefusal(sink Sink, r *Refusal) error {
	if err := sink.State(Status{At: time.Now(), Phase: PhaseRefused, Reason: r.Reason, Detail: r.Detail}); err != nil {
		return err
	}
	return r
}

// pageScript is the hook with its configuration.
func pageScript(config string) string {
	return strings.TrimSpace(stripComments(hookScript)) + "(" + config + ");"
}

// attendance is the state of one Run.
type attendance struct {
	req     Request
	sink    Sink
	scratch string
	audio   string
	// transcribe turns stored utterances into text.
	transcribe func(context.Context, *speechengine.Language, [][]int16) ([][]speechengine.Line, error)
	tick       time.Duration

	sinkMu  sync.Mutex
	sinkErr error

	mu       sync.Mutex
	seg      *segmenter
	queue    []piece
	wake     chan struct{}
	seq      int
	labels   map[string]int
	tracks   map[string]string
	current  []string // who the page marks as speaking
	timeline []speech
	origin   time.Time
	captured bool // the page could not capture sound
	// listening opens when the meeting's sound may be kept: once the others were told (a guest: were tried to be told).
	// Sound that began before since is not kept.
	listening bool
	since     time.Time
	heard     time.Time // when sound last arrived
	lead      string    // who was last marked as speaking alone
	backlog   int       // the samples that may wait for recognition

	lang speechengine.Language
	// wanted is a language change waiting for the recognition goroutine.
	wanted *string

	sent []string
}

// maxBacklog bounds the sound that waits for a recognition falling behind.
const maxBacklog = 30 * 60 * sampleRate

// gapText is written where speech is missing from the transcript.
const gapText = "перерыв: часть речи не распознана"

// piece is a stored utterance waiting for recognition, or (gap) a mark of samples of speech that will never be.
type piece struct {
	path    string
	track   string
	speaker string
	start   time.Time
	samples int
	tries   int
	gap     bool
}

// appendPiece appends p to queue, joining neighbouring gaps.
func appendPiece(queue []piece, p piece) []piece {
	if n := len(queue); p.gap && n > 0 && queue[n-1].gap {
		queue[n-1].samples += p.samples
		return queue
	}
	return append(queue, p)
}

// lose removes the sound of p and leaves the mark of it.
func (p piece) lose() piece {
	_ = os.Remove(p.path)
	return piece{gap: true, start: p.start, samples: p.samples}
}

// speech is who was marked as speaking at a moment.
type speech struct {
	at    time.Time
	names []string
}

func newAttendance(req Request, sink Sink) (*attendance, error) {
	if req.MaxDuration <= 0 || req.MaxDuration > 4*time.Hour {
		req.MaxDuration = 4 * time.Hour
	}
	if req.AloneLimit <= 0 {
		req.AloneLimit = 3 * time.Minute
	}
	a := &attendance{
		req: req, sink: sink, audio: filepath.Join(req.WorkDir, "audio"), tick: 500 * time.Millisecond,
		seg: newSegmenter(), wake: make(chan struct{}, 1), labels: map[string]int{}, origin: req.Origin, backlog: maxBacklog,
	}
	a.lang.Set(req.Language)
	if err := os.MkdirAll(a.audio, 0o700); err != nil {
		return nil, err
	}
	scratch, err := os.MkdirTemp(req.WorkDir, ".asr-")
	if err != nil {
		return nil, err
	}
	a.scratch = scratch
	a.recover()
	return a, nil
}

// recover takes up the sound an earlier run left unrecognised; files are named <unix ms>-<track number>.wav.
func (a *attendance) recover() {
	names, _ := filepath.Glob(filepath.Join(a.audio, "*.wav"))
	sort.Strings(names)
	for _, p := range names {
		at, number, ok := strings.Cut(strings.TrimSuffix(filepath.Base(p), ".wav"), "-")
		ms, err1 := strconv.ParseInt(at, 10, 64)
		n, err2 := strconv.Atoi(number)
		if !ok || err1 != nil || err2 != nil {
			_ = os.Remove(p) // not a file of the engine
			continue
		}
		a.seq = max(a.seq, n)
		samples, whole := storedSamples(p)
		if !whole {
			a.queue = appendPiece(a.queue, piece{path: p, start: time.UnixMilli(ms)}.lose())
			continue
		}
		a.queue = appendPiece(a.queue, piece{path: p, track: "earlier-" + number, speaker: participant(n), start: time.UnixMilli(ms), samples: samples})
	}
	a.trim()
}

// trim gives up the oldest waiting sound beyond the backlog. a.mu is held.
func (a *attendance) trim() {
	total := 0
	for _, p := range a.queue {
		if !p.gap {
			total += p.samples
		}
	}
	if total <= a.backlog {
		return
	}
	var kept []piece
	for _, p := range a.queue {
		if !p.gap && total > a.backlog {
			total -= p.samples
			p = p.lose()
		}
		kept = appendPiece(kept, p)
	}
	a.queue = kept
}

func participant(n int) string { return "Участник " + strconv.Itoa(n) }

// receive takes a message of the page script. The page is untrusted: everything is bounded.
func (a *attendance) receive(payload string) {
	if len(payload) > 2*maxChunkBytes {
		return
	}
	var m struct {
		Type  string   `json:"type"`
		ID    string   `json:"id"`
		T     int64    `json:"t"`
		PCM   string   `json:"pcm"`
		Error string   `json:"error"`
		Names []string `json:"names"`
	}
	if json.Unmarshal([]byte(payload), &m) != nil {
		return
	}
	now := time.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	switch m.Type {
	case "speaking":
		a.current = a.current[:0]
		for _, n := range m.Names[:min(len(m.Names), 16)] {
			// A speaker without a name is still a second speaker.
			a.current = append(a.current, cleanText(n, maxNameRunes))
		}
		a.mark(now, a.current)
	case "error":
		a.captured = true
	case "audio":
		raw, err := base64.StdEncoding.DecodeString(m.PCM)
		if err != nil || len(raw) > maxChunkBytes || m.ID == "" || len(m.ID) > 128 {
			return
		}
		at := time.UnixMilli(m.T)
		if d := now.Sub(at); d < -10*time.Second || d > 30*time.Second {
			at = now.Add(-samplesDuration(len(raw) / 2))
		}
		a.heard = now
		// Sound of the waiting room, and from before the others were told, is not part of the notes.
		if !a.listening || at.Before(a.since) {
			return
		}
		if a.labels[m.ID] == 0 {
			if len(a.labels) >= 4*maxTracks {
				return
			}
			a.labels[m.ID] = a.seq + len(a.labels) + 1
		}
		a.store(a.seg.add(m.ID, at, speechengine.DecodePCM(raw), now))
	}
}

// mark remembers who speaks, for ten minutes. a.mu is held.
func (a *attendance) mark(at time.Time, names []string) {
	if len(names) == 1 && names[0] != "" {
		if a.lead != "" && a.lead != names[0] {
			// A mixed track is cut where another one is heard, so that the words of one do not get the name of the other.
			a.store(a.seg.cut(func(track string) bool { return a.tracks[track] == "" }))
		}
		a.lead = names[0]
	}
	a.timeline = append(a.timeline, speech{at, append([]string(nil), names...)})
	for len(a.timeline) > 0 && (len(a.timeline) > 5000 || at.Sub(a.timeline[0].at) > 10*time.Minute) {
		a.timeline = a.timeline[1:]
	}
}

// speakerOf names an utterance: by the name of its track, else by who alone was marked for most of it, else by number. A
// name is never guessed. a.mu is held.
func (a *attendance) speakerOf(u utterance) string {
	if n := a.tracks[u.track]; n != "" {
		return n
	}
	from, to := u.start.Add(-300*time.Millisecond), u.end().Add(300*time.Millisecond)
	count := map[string]int{}
	marked := 0
	for _, s := range a.timeline {
		if s.at.Before(from) || s.at.After(to) || len(s.names) == 0 {
			continue
		}
		marked++
		if len(s.names) == 1 && s.names[0] != "" {
			count[s.names[0]]++
		}
	}
	for name, n := range count {
		if 5*n >= 3*marked {
			return name
		}
	}
	return participant(a.labels[u.track])
}

// store writes closed utterances to disk and queues them. a.mu is held.
func (a *attendance) store(utterances []utterance) {
	for _, u := range utterances {
		number := a.labels[u.track]
		ms := u.start.UnixMilli()
		p := filepath.Join(a.audio, fmt.Sprintf("%d-%d.wav", ms, number))
		for _, err := os.Lstat(p); err == nil; _, err = os.Lstat(p) {
			ms++
			p = filepath.Join(a.audio, fmt.Sprintf("%d-%d.wav", ms, number))
		}
		if speechengine.WriteWAV(p, u.samples) != nil {
			continue
		}
		a.queue = append(a.queue, piece{path: p, track: u.track, speaker: a.speakerOf(u), start: u.start, samples: len(u.samples)})
		a.trim()
		select {
		case a.wake <- struct{}{}:
		default:
		}
	}
}

// emit calls the sink unless it has failed, and reports that it has not.
func (a *attendance) emit(f func() error) bool {
	a.sinkMu.Lock()
	defer a.sinkMu.Unlock()
	if a.sinkErr == nil {
		a.sinkErr = f()
	}
	return a.sinkErr == nil
}

// listen opens or closes the intake of sound.
func (a *attendance) listen(on bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.listening = on
	if on {
		a.since = time.Now().Truncate(time.Millisecond)
	}
}

func (a *attendance) failed() error {
	a.sinkMu.Lock()
	defer a.sinkMu.Unlock()
	return a.sinkErr
}

func (a *attendance) state(s Status) {
	s.At = time.Now()
	a.emit(func() error { return a.sink.State(s) })
}

// emitGap writes the mark of missing speech.
func (a *attendance) emitGap(p piece, origin time.Time) bool {
	start := max(0, p.start.Sub(origin).Seconds())
	seg := Segment{Start: start, End: start + samplesDuration(p.samples).Seconds(), At: p.start, Text: gapText, Gap: true}
	return a.emit(func() error { return a.sink.Utterance(seg) })
}

func (a *attendance) pending() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.queue) > 0
}

// recognizeQueued recognises what waits, several utterances at a run when recognition falls behind. Sound is removed only
// after the sink took its words; a sink that failed leaves it on disk.
func (a *attendance) recognizeQueued(ctx context.Context) {
	for ctx.Err() == nil && a.failed() == nil {
		a.mu.Lock()
		n, total := 0, 0
		for n < len(a.queue) && !a.queue[n].gap && (n == 0 || total+a.queue[n].samples <= 120*sampleRate) {
			total += a.queue[n].samples
			n++
		}
		if n == 0 && len(a.queue) > 0 {
			n = 1 // a gap goes alone
		}
		batch := append([]piece(nil), a.queue[:n]...)
		a.queue = a.queue[n:]
		if a.wanted != nil {
			a.lang.Set(*a.wanted)
			a.wanted = nil
		}
		origin := a.origin
		a.mu.Unlock()
		if n == 0 {
			return
		}
		if batch[0].gap {
			a.emitGap(batch[0], origin)
			continue
		}
		var sound [][]int16
		var pieces []piece
		for _, p := range batch {
			s, err := speechengine.ReadWAV(p.path)
			if err != nil {
				a.emitGap(p.lose(), origin)
				continue
			}
			sound, pieces = append(sound, s), append(pieces, p)
		}
		if len(pieces) == 0 {
			continue
		}
		heard, err := a.transcribe(ctx, &a.lang, sound)
		if err != nil {
			stopped := ctx.Err() != nil
			if !stopped {
				a.state(Status{Phase: PhaseInMeeting, Detail: "recognition_failed"})
			}
			// The sound is tried again later; after the third failure only the mark of it stays.
			var back []piece
			for _, p := range pieces {
				if !stopped {
					p.tries++
				}
				if p.tries >= 3 {
					p = p.lose()
				}
				back = appendPiece(back, p)
			}
			a.mu.Lock()
			a.queue = append(back, a.queue...)
			a.mu.Unlock()
			if back[0].gap {
				continue
			}
			return
		}
		for i, p := range pieces {
			for _, ln := range heard[i] {
				text := cleanText(ln.Text, 4000)
				if text == "" {
					continue
				}
				start := max(0, p.start.Sub(origin).Seconds()+ln.Start)
				seg := Segment{
					Start: start, End: start + ln.End - ln.Start, At: p.start.Add(time.Duration(ln.Start * float64(time.Second))),
					Track: p.track, Speaker: p.speaker, Text: text,
				}
				if !a.emit(func() error { return a.sink.Utterance(seg) }) {
					return
				}
			}
			_ = os.Remove(p.path)
		}
	}
}

// attend joins and stays.
func (a *attendance) attend(ctx context.Context, m adapter, screenshot func(context.Context) ([]byte, error)) error {
	err := m.Join(ctx, a.req.Name, func(p Phase) { a.state(Status{Phase: p}) })
	if ctx.Err() != nil {
		a.state(Status{Phase: PhaseEnded, Reason: ReasonStopped})
		return ctx.Err()
	}
	if err != nil {
		var r *Refusal
		if !errors.As(err, &r) {
			r = &Refusal{Reason: ReasonBlocked, Detail: "the browser failed before the bot got in"}
		}
		st := Status{Phase: PhaseRefused, Reason: r.Reason, Detail: r.Detail}
		if png, shotErr := screenshot(ctx); shotErr == nil {
			p := filepath.Join(a.req.WorkDir, "refused.png")
			if os.WriteFile(p, png, 0o600) == nil {
				st.Screenshot = p
			}
		}
		a.state(st)
		return err
	}
	entered := time.Now()
	account := a.req.ProfileDir != ""
	a.mu.Lock()
	if a.origin.IsZero() {
		a.origin = entered
	}
	a.mu.Unlock()
	a.state(Status{Phase: PhaseInMeeting})
	if err := a.failed(); err != nil {
		a.leave(ctx, m)
		return err
	}

	announcement := a.req.Announcement
	if cleanText(announcement, maxChatRunes) == "" {
		announcement = a.req.Name + " ведёт конспект этой встречи. Чтобы остановить, напишите в чат «" + StopPhrase + "»."
	}
	// Read first, so that what was written before the bot came is not taken as news.
	_, _ = m.ReadChat(ctx)
	if account {
		// The others see the name of the account: without the announcement they would not know that notes are taken.
		a.sent = append(a.sent, cleanText(announcement, maxChatRunes))
		if err := m.Announce(ctx, announcement); err != nil {
			a.leave(ctx, m)
			if ctx.Err() != nil {
				a.state(Status{Phase: PhaseEnded, Reason: ReasonStopped})
				return ctx.Err()
			}
			a.state(Status{
				Phase: PhaseEnded, Reason: ReasonAnnouncementFailed,
				Detail: "the chat did not show the announcement, so the bot left without taking notes",
			})
			return a.failed()
		}
		a.listen(true)
	}

	work, stopWork := context.WithCancel(context.WithoutCancel(ctx))
	defer stopWork()
	drain := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			a.recognizeQueued(work)
			select {
			case <-a.wake:
			case <-drain:
				for work.Err() == nil && a.failed() == nil && a.pending() {
					a.recognizeQueued(work)
				}
				return
			case <-work.Done():
				return
			}
		}
	}()

	if !account {
		a.say(ctx, m, announcement)
		a.listen(true)
	}

	reason, fatal := a.stay(ctx, m, entered)
	a.listen(false) // before anything else: what is said from now on is not for the notes

	if reason != ReasonEnded && reason != ReasonLayoutChanged {
		a.leave(ctx, m)
	}
	a.mu.Lock()
	a.store(a.seg.flush())
	a.mu.Unlock()
	close(drain)
	// What is left is recognised within this time; the rest stays on disk for a later run.
	select {
	case <-done:
	case <-time.After(5 * time.Minute):
		stopWork()
		<-done
	}
	a.state(Status{Phase: PhaseEnded, Reason: reason})
	if fatal != nil {
		return fatal
	}
	return a.failed()
}

// leave presses the way out, also when the meeting's context has ended.
func (a *attendance) leave(ctx context.Context, m adapter) {
	ctx, done := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer done()
	_ = m.Leave(ctx)
}

// say writes into the chat and reports when it cannot.
func (a *attendance) say(ctx context.Context, m adapter, message string) {
	text := cleanText(message, maxChatRunes)
	if text == "" {
		return // an empty "own message" would make every message the bot's
	}
	a.sent = append(a.sent, text)
	if err := m.SendChat(ctx, message); err != nil {
		a.state(Status{Phase: PhaseInMeeting, Detail: "chat_unavailable"})
	}
}

// stopRequested reports the stop phrase in a short message of somebody else.
func stopRequested(text string) bool {
	words := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	return len(words) <= 6 && strings.Contains(" "+strings.Join(words, " ")+" ", " "+StopPhrase+" ")
}

func (a *attendance) own(msg ChatMessage) bool {
	if msg.Sender == a.req.Name {
		return true
	}
	for _, s := range a.sent {
		// A short text is also a part of what others write; an announcement may be shown with the name and the time beside it.
		if msg.Text == s || len(s) > 40 && strings.Contains(msg.Text, s) {
			return true
		}
	}
	return false
}

// stay is the meeting itself; it returns why the bot goes.
func (a *attendance) stay(ctx context.Context, m adapter, entered time.Time) (Reason, error) {
	ticker := time.NewTicker(a.tick)
	defer ticker.Stop()
	control := a.req.Control
	var aloneSince time.Time
	var people string
	for n := 0; ; n++ {
		select {
		case <-ctx.Done():
			return ReasonStopped, ctx.Err()
		case c, ok := <-control:
			switch {
			case !ok:
				control = nil
			case c.Leave:
				return ReasonLeft, nil
			case c.Say != "":
				a.say(ctx, m, c.Say)
			case c.Language != "":
				a.mu.Lock()
				a.wanted = &c.Language
				a.mu.Unlock()
			}
			continue
		case <-ticker.C:
		}
		if err := a.failed(); err != nil {
			return ReasonStopped, err
		}
		speaking := m.Speaking(ctx)
		a.mu.Lock()
		now := time.Now()
		if speaking != nil {
			a.mark(now, speaking)
		} else if len(a.current) > 0 {
			a.mark(now, a.current)
		}
		a.store(a.seg.idle(now))
		noSound := a.captured
		a.captured = false
		a.mu.Unlock()
		if noSound {
			a.state(Status{Phase: PhaseInMeeting, Detail: "no_sound_capture"})
		}
		if time.Since(entered) >= a.req.MaxDuration {
			return ReasonTooLong, nil
		}
		if n%4 != 0 {
			continue
		}
		if tracks := m.TrackNames(ctx); tracks != nil {
			a.mu.Lock()
			a.tracks = tracks
			a.mu.Unlock()
		}
		if reason, ended, err := m.Ended(ctx); ended {
			// A page that lost its signs while sound still came during the 30 looks (120 ticks) is a meeting that goes on.
			a.mu.Lock()
			quiet := time.Since(a.heard) >= 120*a.tick
			a.mu.Unlock()
			if reason != ReasonLayoutChanged || quiet {
				return reason, err
			}
		}
		messages, _ := m.ReadChat(ctx)
		for _, msg := range messages {
			if a.own(msg) {
				continue
			}
			stop := stopRequested(msg.Text)
			if stop {
				a.listen(false)
			}
			a.emit(func() error { return a.sink.Chat(msg) })
			if stop {
				return ReasonStopPhrase, nil
			}
		}
		names, count, known := m.Participants(ctx)
		if joined := strings.Join(names, "\x00"); joined != people {
			people = joined
			a.state(Status{Phase: PhaseInMeeting, Participants: names})
		}
		switch {
		case !known || count > 0:
			aloneSince = time.Time{}
		case aloneSince.IsZero():
			aloneSince = time.Now()
		case time.Since(aloneSince) >= a.req.AloneLimit:
			return ReasonAlone, nil
		}
	}
}
