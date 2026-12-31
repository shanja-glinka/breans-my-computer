package main

// This file is the one place the meeting engine (adapters/meetingengine) is connected to the jobs of
// app/meetings (IMPL-117): the reading of a link, the engine of the job processes and the programs it needs.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/meetingengine"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/speechengine"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/videoengine"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/webpage"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/meetings"
)

// meetingToolsRoot is where the programs of the meetings of this computer live; installed reports the installed program.
func meetingToolsRoot() (string, bool) {
	return meetingengine.ToolsRoot(programHomeOf(os.Executable), homeDir())
}

// Only the installed program can bind a private notes link to its own release host.
func meetingOrigin() string {
	home := programHomeOf(os.Executable)
	if home == "" {
		return ""
	}
	origin, err := (personalupdate.Layout{Home: home}).State().Origin()
	if err != nil {
		return ""
	}
	u, err := personalupdate.ParseOrigin(origin)
	if err != nil {
		return ""
	}
	return u.String()
}

// parseMeetingLink is the [meetings.LinkParser] of the engine.
func parseMeetingLink(raw string) (meetings.Meeting, error) {
	link, err := meetingengine.ParseAtOrigin(raw, meetingOrigin())
	if err != nil {
		return meetings.Meeting{}, err
	}
	return meetings.Meeting{Platform: string(link.Platform), Room: meetingRoom(link), Link: link.URL}, nil
}

// meetingRoom names the meeting of a link whatever its form: the platform and the id of the room as the platform reads it. A
// Jitsi server has rooms of its own, and it does not tell their names apart by case.
func meetingRoom(link meetingengine.Link) string {
	id := link.ID
	if plain, err := url.PathUnescape(id); err == nil {
		id = plain
	}
	if link.Platform == meetingengine.Jitsi {
		if u, err := url.Parse(link.URL); err == nil {
			id = strings.ToLower(u.Host + "/" + id)
		}
	}
	return string(link.Platform) + ":" + id
}

// meetingEngine attends meetings and transcribes recordings with the installed programs.
type meetingEngine struct {
	tools string
	// store knows the browser profiles the owner signed in to.
	store *meetings.Store
}

var _ meetings.Engine = meetingEngine{}

func newMeetingEngine(store *meetings.Store) meetingEngine {
	tools, _ := meetingToolsRoot()
	return meetingEngine{tools: tools, store: store}
}

// engineError turns the errors of the engine that the jobs tell apart.
func engineError(err error) error {
	if errors.Is(err, meetingengine.ErrNotInstalled) || errors.Is(err, meetingengine.ErrTampered) ||
		errors.Is(err, videoengine.ErrNotInstalled) || errors.Is(err, videoengine.ErrTampered) {
		return fmt.Errorf("%w: %w", meetings.ErrToolsMissing, err)
	}
	return err
}

func (e meetingEngine) toolset() (meetingengine.Toolset, error) {
	if e.tools == "" {
		return meetingengine.Toolset{}, meetings.ErrToolsMissing
	}
	t, err := meetingengine.Locate(e.tools)
	return t, engineError(err)
}

// Meeting implements [meetings.Engine].
func (e meetingEngine) Meeting(ctx context.Context, r meetings.MeetingRequest, controls <-chan meetings.Control, sink meetings.Sink) error {
	origin := meetingOrigin()
	link, err := meetingengine.ParseAtOrigin(r.Link, origin)
	if err != nil {
		return sink.Phase(meetings.PhaseRefused, meetings.ReasonBadLink)
	}
	tools, err := e.toolset()
	if err != nil {
		return err
	}
	speech, closeSpeech, err := meetingSpeech(ctx)
	if err != nil {
		return err
	}
	defer closeSpeech()
	commands := make(chan meetingengine.Command, 1)
	over := make(chan struct{})
	defer close(over)
	go func() {
		for {
			select {
			case <-over:
				return
			case c := <-controls:
				if c == meetings.ControlLeave {
					select {
					case commands <- meetingengine.Command{Leave: true}:
					case <-over:
						return
					}
				}
			}
		}
	}()
	request := meetingengine.Request{Link: link, BreansOrigin: origin, Name: r.BotName, Tools: tools, Speech: speech, WorkDir: r.AudioDir, Origin: r.Origin, Control: commands}
	// The profile of a platform is used only for its own meetings, and only after the owner went through its sign-in.
	if profile, signedIn := e.store.ProfileDir(string(link.Platform)); signedIn {
		browser, err := meetingengine.LocateSignIn(e.tools)
		if err != nil {
			return engineError(err)
		}
		request.ProfileDir, request.SignInTools = profile, browser
	}
	return engineError(meetingengine.Run(ctx, request, meetingSink{sink}))
}

func meetingSpeech(ctx context.Context) (speechengine.Recognizer, func(), error) {
	c, err := speechengine.Attach(ctx, os.Getenv(speechengine.WorkerSocket))
	if err != nil {
		return speechengine.Recognizer{}, nil, err
	}
	return speechengine.Recognizer{Client: c, ProgramHome: programHomeOf(os.Executable)}, c.Close, nil
}

// Transcribe implements [meetings.Engine].
func (e meetingEngine) Transcribe(ctx context.Context, r meetings.FileRequest, sink meetings.Sink) error {
	speech, closeSpeech, err := meetingSpeech(ctx)
	if err != nil {
		return err
	}
	defer closeSpeech()
	segments, problem := speech.TranscribeFile(ctx, r.Path)
	for _, s := range segments {
		if err := sink.Utterance(meetings.Utterance{Start: s.Start, End: s.End, Text: s.Text}); err != nil {
			return err
		}
	}
	return problem
}

// meetingSink gives what the engine observes to the job.
type meetingSink struct{ to meetings.Sink }

// State implements [meetingengine.Sink].
func (s meetingSink) State(st meetingengine.Status) error {
	switch st.Detail {
	case meetings.TroubleRecognition, meetings.TroubleNoSound, meetings.TroubleChat:
		code := st.Detail
		if st.SpeechFailure != "" {
			code += ":" + string(st.SpeechFailure)
		}
		if err := s.to.Trouble(code); err != nil {
			return err
		}
	}
	reason := string(st.Reason)
	switch st.Reason {
	case meetingengine.ReasonNeedsSignIn:
		reason = meetings.ReasonNeedSignIn
	case meetingengine.ReasonStopPhrase:
		reason = meetings.ReasonStopped
	case meetingengine.ReasonStopped:
		// The engine was stopped from outside: the error of the run and the job tell why, and an interrupted meeting goes on.
		return nil
	}
	if err := s.to.Phase(meetings.Phase(st.Phase), reason); err != nil {
		return err
	}
	// A report of the meeting without a trouble carries the participants, an empty list when the last one has gone.
	if st.Phase == meetingengine.PhaseInMeeting && st.Detail == "" {
		return s.to.Participants(st.Participants)
	}
	return nil
}

// Utterance implements [meetingengine.Sink].
func (s meetingSink) Utterance(g meetingengine.Segment) error {
	return s.to.Utterance(meetings.Utterance{Start: g.Start, End: g.End, Speaker: g.Speaker, Text: g.Text, Gap: g.Gap})
}

// Chat implements [meetingengine.Sink].
func (s meetingSink) Chat(m meetingengine.ChatMessage) error {
	return s.to.Utterance(meetings.Utterance{Speaker: m.Sender, Text: m.Text, Chat: true})
}

// meetingTools answers whether this computer can run a job now. The installed program downloads the pinned programs when its core
// starts, and again when a job finds them missing.
type meetingTools struct {
	ctx    context.Context
	logger *slog.Logger

	mu         sync.Mutex
	installing bool
}

func (t *meetingTools) unready(kind meetings.Kind) string {
	if kind == meetings.KindFile {
		return ""
	}
	root, installed := meetingToolsRoot()
	if _, ok := webpage.Pins(webpage.Target()); !ok || root == "" {
		return meetings.ReasonEngineUnavailable
	}
	_, err := meetingengine.Locate(root)
	ready := err == nil
	if ready {
		return ""
	}
	if installed {
		t.install(root)
	}
	return meetings.ReasonToolsMissing
}

// prepare has the programs on the computer before the first job asks for them: an invitation to a call does not wait as long as
// their download takes. A computer that was off the network when the core started tries again until they are there.
func (t *meetingTools) prepare() {
	root, installed := meetingToolsRoot()
	if _, ok := webpage.Pins(webpage.Target()); !ok || !installed || root == "" {
		return
	}
	go func() {
		for attempt := 1; ; attempt++ {
			if _, err := meetingengine.Locate(root); err == nil {
				return
			}
			t.install(root)
			select {
			case <-t.ctx.Done():
				return
			case <-time.After(min(time.Duration(attempt)*10*time.Minute, 6*time.Hour)):
			}
		}
	}()
}

func (t *meetingTools) install(root string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.installing {
		return
	}
	t.installing = true
	go func() {
		ctx, cancel := context.WithTimeout(t.ctx, time.Hour)
		defer cancel()
		_, err := meetingengine.Ensure(ctx, root, webpage.Client(), func(line string) {
			t.logger.InfoContext(ctx, "meeting tools", slog.String("progress", line))
		})
		if err != nil && t.ctx.Err() == nil {
			t.logger.WarnContext(ctx, "meeting tools were not installed", slog.Any("error", err))
		}
		t.mu.Lock()
		t.installing = false
		t.mu.Unlock()
	}()
}

// meetingSetup installs the programs of the meetings and of the transcription of recordings and tries them.
func meetingSetup(ctx context.Context, out func(format string, args ...any)) error {
	root, _ := meetingToolsRoot()
	if _, ok := webpage.Pins(webpage.Target()); !ok || root == "" {
		return refused("для этой платформы инструментов встреч нет: пришли запись на компьютер с поддерживаемой системой")
	}
	progress := func(line string) { out("%s", line) }
	tools, err := meetingengine.Ensure(ctx, root, webpage.Client(), progress)
	if err != nil {
		return broken("установка не удалась: %s — проверь сеть и повтори", errText(err))
	}
	video, _ := toolsRoot()
	if _, ok := videoengine.Pins(videoengine.Target()); ok && video != "" {
		if _, err := videoengine.Ensure(ctx, video, videoengine.Client(), progress); err != nil {
			return broken("ffmpeg для расшифровки записей не установлен: %s — проверь сеть и повтори", errText(err))
		}
	}
	if err := tools.Check(ctx); err != nil {
		reportHost(err, out)
		return refused("инструменты скачаны, но не запускаются на этом компьютере: исправь названное выше и повтори")
	}
	out("Браузер готов. При первой расшифровке «Мой компьютер» подготовит распознавание речи.")
	return nil
}

// reportHost says why this computer does not run the programs of the meetings and what installs what is missing.
func reportHost(err error, out func(format string, args ...any)) {
	var host *meetingengine.HostError
	if !errors.As(err, &host) {
		out("Проверка запуска не прошла: %s", errText(err))
		return
	}
	if len(host.MissingLibraries) > 0 {
		out("Не хватает библиотек системы: %s", strings.Join(host.MissingLibraries, ", "))
	}
	if host.Sandbox {
		out("Система не даёт браузеру создать песочницу.")
	}
	if host.Detail != "" {
		out("%s", host.Detail)
	}
	if command := host.Install(); command != "" {
		out("Команда установки: %s", command)
	}
}

// meetingDoctor tells the state of the programs of the meetings.
func meetingDoctor(ctx context.Context, out func(format string, args ...any)) error {
	root, installed := meetingToolsRoot()
	out("Платформа: %s; программа: %s", webpage.Target(), map[bool]string{true: "установленная «Мой компьютер»", false: "сборка разработчика"}[installed])
	if _, ok := webpage.Pins(webpage.Target()); !ok {
		out("Инструментов встреч для этой платформы нет.")
		return nil
	}
	out("Распознавание речи выполняет «Мой компьютер» через breans-speech %s. Если служба недоступна, обнови и перезапусти программу.", speechengine.Version())
	tools, err := meetingengine.Locate(root)
	switch {
	case err == nil:
		out("Браузер %s установлен.", webpage.ChromeVersion)
		if err := tools.Check(ctx); err != nil {
			reportHost(err, out)
		}
	case meetingengine.Installing(root):
		out("Браузер устанавливается.")
	default:
		out("Браузер не установлен (workcore meeting setup).")
	}
	if browser, err := meetingengine.LocateSignIn(root); err == nil {
		out("Браузер для входа в аккаунты: установлен.")
		if err := browser.Check(ctx); err != nil {
			reportHost(err, out)
		}
	} else {
		out("Браузер для входа в аккаунты: не установлен, скачивается командой workcore meeting signin <площадка> (около 200 МБ).")
	}
	video, _ := toolsRoot()
	if _, err := videoengine.Locate(video); err != nil {
		out("ffmpeg для расшифровки записей: не установлен (workcore meeting setup).")
	} else {
		out("ffmpeg для расшифровки записей: установлен.")
	}
	return nil
}

// meetingSignIn opens a visible window of the browser for the owner to sign in to a platform; the meetings of that platform
// are attended under the account after it.
func meetingSignIn(ctx context.Context, store *meetings.Store, platform string, out func(format string, args ...any)) error {
	root, _ := meetingToolsRoot()
	name, known := platformNames[platform]
	if !known {
		return refused("площадка задаётся так: telemost, meet, zoom или teams")
	}
	if platform == string(meetingengine.Jitsi) {
		return refused("у Jitsi нет входа в аккаунт: бот входит гостем")
	}
	if _, ok := webpage.Pins(webpage.Target()); !ok || root == "" {
		return refused("для этой платформы инструментов встреч нет: пришли запись на компьютер с поддерживаемой системой")
	}
	browser, err := meetingengine.EnsureSignIn(ctx, root, webpage.Client(), func(line string) { out("%s", line) })
	if err != nil {
		return broken("браузер для входа не установлен: %s — проверь сеть и повтори", errText(err))
	}
	browser.Session = config.GraphicalSessionEnvironment()
	dir, _ := store.ProfileDir(platform)
	out("Открываю окно входа %s. Войди в аккаунт и закрой окно.", name)
	switch err := meetingengine.SignIn(ctx, browser, meetingengine.Platform(platform), dir); {
	case errors.Is(err, meetingengine.ErrNoDisplay):
		return refused("нет графического сеанса: запусти команду в терминале на рабочем столе этого компьютера")
	case errors.Is(err, meetingengine.ErrProfileBusy):
		return refused("этот вход сейчас занят встречей или другим окном: дождись конца и повтори")
	case err != nil:
		reportHost(err, out)
		return broken("окно входа не открылось: %s — проверь командой «workcore meeting doctor» и повтори", errText(err))
	}
	info, err := os.Stdin.Stat()
	return confirmSignIn(ctx, store, platform, os.Stdin, err == nil && info.Mode()&os.ModeCharDevice != 0, out)
}

// confirmSignIn marks the profile of a platform as signed in only on the owner's word: a closed window proves nothing.
func confirmSignIn(ctx context.Context, store *meetings.Store, platform string, in io.Reader, terminal bool, out func(format string, args ...any)) error {
	dir, before := store.ProfileDir(platform)
	name := platformNames[platform]
	answer := ""
	if terminal {
		out("Вы вошли в аккаунт? [y/N]")
		read := make(chan string, 1)
		go func() {
			var word string
			_, _ = fmt.Fscanln(in, &word) // no answer is "no"
			read <- word
		}()
		select {
		case answer = <-read:
		case <-ctx.Done(): // Ctrl+C at the question; the read ends with the program
		}
	}
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes", "д", "да":
	default:
		why := "вход не подтверждён"
		if !terminal {
			why = "это не терминал, подтвердить вход некому"
		}
		after := "встречи " + name + " идут гостем"
		if before {
			after = "прежняя отметка входа остаётся, встречи " + name + " идут под аккаунтом"
		}
		return refused("%s: новая отметка входа не поставлена, %s. Чтобы войти, повтори workcore meeting signin %s в терминале и ответь «y»", why, after, platform)
	}
	if err := store.MarkSignedIn(platform); err != nil {
		return broken("вход не запомнен: %s — проверь командой «workcore meeting doctor» и повтори", errText(err))
	}
	out("Готово: встречи %s теперь идут под этим аккаунтом, участники видят его имя. Чтобы вернуться к гостю, удали %s и файл рядом с тем же именем и окончанием .signed-in.", name, dir)
	return nil
}
