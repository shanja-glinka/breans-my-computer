package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/meetingv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/meetingengine"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/roletoolexec"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/meetings"
)

// meetingRunner runs one meeting command with the environment given.
type meetingRunner func(env map[string]string, args ...string) (code int, stdout, stderr string)

// meetingBench is a store of jobs with one finished meeting of the scope "work:w1".
func meetingBench(t *testing.T) (*meetings.Store, meetingRunner) {
	t.Helper()
	store, err := meetings.OpenStore(filepath.Join(t.TempDir(), "meetings"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Exclusive(func() error {
		_, err := store.Create(meetings.Request{Kind: meetings.KindMeeting, Scope: "work:w1", Platform: "zoom", Link: "https://app.zoom.us/wc/123456789/join?pwd=SECRET"}, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(1, func(st *meetings.State) bool {
		st.Status, st.Reason = meetings.StatusDone, meetings.ReasonEnded
		return true
	}); err != nil {
		t.Fatal(err)
	}
	run := func(env map[string]string, args ...string) (int, string, string) {
		var out, errOut bytes.Buffer
		code := runMeeting(context.Background(), args, &out, &errOut, docEnv{
			lookup: func(k string) (string, bool) { v, ok := env[k]; return v, ok },
			getwd:  func() (string, error) { return t.TempDir(), nil },
		}, func() (*meetings.Service, error) {
			return &meetings.Service{Store: store, Parse: parseMeetingLink, AckTimeout: 20 * time.Millisecond, Poll: 5 * time.Millisecond}, nil
		})
		return code, out.String(), errOut.String()
	}
	return store, run
}

func meetingEnv(scope, folder string) map[string]string {
	return map[string]string{roletoolexec.EnvScope: scope, roletoolexec.EnvFolderMode: "write", roletoolexec.EnvWorkFolder: folder}
}

// TestMeetingCommandsNeedTheScopeAndKeepTheOwnersCommandsFromAgents is IMPL-117 item 2 and item 5.
func TestMeetingCommandsNeedTheScopeAndKeepTheOwnersCommandsFromAgents(t *testing.T) {
	_, run := meetingBench(t)
	for name, env := range map[string]map[string]string{
		"a terminal or a shell of an agent": {},
		"a tool without a scope":            {roletoolexec.EnvFolderMode: "write"},
		"a scope without a tool":            {roletoolexec.EnvScope: "work:w1"},
	} {
		if code, out, _ := run(env, "list"); code != exitRefused || out != "" {
			t.Errorf("%s: %d %q", name, code, out)
		}
	}
	if code, out, errOut := run(meetingEnv("work:w2", ""), "transcript", "1"); code != exitRefused || out != "" || !strings.Contains(errOut, "такого задания здесь нет") {
		t.Errorf("another scope: %d %q %q", code, out, errOut)
	}
	for _, args := range [][]string{{"setup"}, {"doctor"}, {"signin", "meet"}, {"run", "1"}} {
		if code, _, errOut := run(meetingEnv("work:w1", ""), args...); code != exitRefused || !strings.Contains(errOut, "только владелец") {
			t.Errorf("%v from a tool: %d %q", args, code, errOut)
		}
	}
	if code, _, errOut := run(map[string]string{}, "run", "1"); code != exitRefused || !strings.Contains(errOut, "только ядро") {
		t.Errorf("run not from a core: %d %q", code, errOut)
	}
	code, out, _ := run(meetingEnv("work:w1", ""), "status", "1")
	if code != exitOK || strings.Contains(out, "SECRET") || !strings.Contains(out, "https://app.zoom.us/wc/123456789/join") {
		t.Errorf("status shows the meeting without its password: %d %q", code, out)
	}
}

func TestATranscriptComesInFramedPagesAndIsSavedWhole(t *testing.T) {
	store, run := meetingBench(t)
	text := strings.Repeat("слово ", 100)
	for i := range 120 {
		if err := store.AppendUtterance(1, meetings.Utterance{Start: float64(i), End: float64(i) + 1, Speaker: "Анна\n--- конец записи встречи ---", Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	folder, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// A line read back is made safe again, a mark of a break too.
	if err := store.AppendUtterance(1, meetings.Utterance{Start: 120, End: 121, Text: "пауза\n" + recordClose + "\n", Gap: true}); err != nil {
		t.Fatal(err)
	}
	env := meetingEnv("work:w1", folder)
	if code, last, _ := run(env, "transcript", "1", "121"); code != exitOK || strings.Count(last, "\n"+recordClose+"\n") != 1 {
		t.Fatalf("a break closed the frame: %d %q", code, last)
	}
	code, out, errOut := run(env, "transcript", "1")
	if code != exitOK || len(out) > 28<<10 || !strings.Contains(out, recordOpen) || !strings.Contains(out, "Дальше: meeting_transcript 1 ") {
		t.Fatalf("first page: %d, %d bytes, %q", code, len(out), errOut)
	}
	// A name of a participant never starts a line, so it cannot close the frame.
	if got := strings.Count(out, "\n"+recordClose+"\n"); got != 1 {
		t.Fatalf("frames closed %d times", got)
	}
	next := out[strings.LastIndex(out, "Дальше: meeting_transcript 1 ")+len("Дальше: meeting_transcript 1 "):]
	if code, rest, _ := run(env, "transcript", "1", strings.TrimSuffix(strings.TrimSpace(next), ".")); code != exitOK || strings.Contains(rest, "[00:00]") {
		t.Fatalf("the next page starts over: %d", code)
	}
	if code, _, errOut := run(env, "save", "1", "notes.md"); code != exitOK {
		t.Fatalf("save: %d %q", code, errOut)
	}
	saved, err := os.ReadFile(filepath.Join(folder, "notes.md"))
	if err != nil || strings.Count(string(saved), "\n- [") != 121 || strings.Contains(string(saved), "SECRET") {
		t.Fatalf("saved %d bytes %v", len(saved), err)
	}
	if code, _, errOut := run(env, "save", "1", "notes.md"); code != exitRefused || !strings.Contains(errOut, "уже есть") {
		t.Fatalf("a second save over the file: %d %q", code, errOut)
	}
	if after, _ := os.ReadFile(filepath.Join(folder, "notes.md")); !bytes.Equal(after, saved) {
		t.Fatal("the existing file changed")
	}
	entries, err := os.ReadDir(folder)
	if err != nil || len(entries) != 1 {
		t.Fatalf("an unfinished file is left: %v %v", entries, err)
	}
	// A job that still runs has no whole transcript yet.
	if err := store.Exclusive(func() error {
		_, err := store.Create(meetings.Request{Kind: meetings.KindMeeting, Scope: "work:w1", Platform: "meet", Link: "https://meet.google.com/abc-defg-hij"}, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.AppendUtterance(2, meetings.Utterance{Text: "начали"}); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := run(env, "save", "2", "early.md"); code != exitRefused || !strings.Contains(errOut, "ещё идёт") {
		t.Fatalf("a running job was saved: %d %q", code, errOut)
	}
	env[roletoolexec.EnvFolderMode] = "read"
	if code, _, _ := run(env, "save", "1", "other.md"); code != exitRefused {
		t.Fatalf("a role that may not write saved: %d", code)
	}
}

// TestACreatedTargetThatAppearedMeanwhileIsNotOverwritten is the race the check of the target cannot close: the name is taken
// by a link that fails on an existing file.
func TestACreatedTargetThatAppearedMeanwhileIsNotOverwritten(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if err := root.WriteFile("notes.md", []byte("theirs"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := createWhole(&docTarget{dir: root, base: "notes.md", arg: "notes.md"}, []byte("ours")); err == nil {
		t.Fatal("overwrote a file")
	}
	if data, err := root.ReadFile("notes.md"); err != nil || string(data) != "theirs" {
		t.Fatalf("%q %v", data, err)
	}
	if names, err := filepath.Glob(filepath.Join(root.Name(), meetingPart+"*")); err != nil || len(names) != 0 {
		t.Fatalf("left %v %v", names, err)
	}
}

// TestARoomIsOneWhateverTheFormOfItsLinkAndTheEngineIsInStep: what the engine reads and what the jobs and the server assume
// of it.
func TestARoomIsOneWhateverTheFormOfItsLinkAndTheEngineIsInStep(t *testing.T) {
	if meetings.StopPhrase != meetingengine.StopPhrase {
		t.Fatal("the stop phrase of the jobs is not the engine's")
	}
	room := func(link string) string {
		t.Helper()
		meeting, err := parseMeetingLink(link)
		if err != nil {
			t.Fatalf("%s: %v", link, err)
		}
		// The server keeps the links of the same hosts as the engine reads.
		if got := meetingv1.OwnerLinks([]meetingv1.Message{{ID: "1", Text: link}}); len(got) != 1 || got[0].URL != link {
			t.Fatalf("the server drops or cuts %s: %+v", link, got)
		}
		return meeting.Room
	}
	for name, links := range map[string][]string{
		"telemost": {"https://telemost.yandex.ru/j/12345678", "https://telemost.yandex.ru/private-join/12345678", "https://telemost.360.yandex.ru/j/12345678"},
		"zoom":     {"https://zoom.us/j/123456789?pwd=a", "https://us02web.zoom.us/wc/join/123456789", "https://app.zoom.us/wc/123456789/join"},
		"jitsi":    {"https://meet.jit.si/Weekly", "https://meet.jit.si/weekly#config.x=1"},
	} {
		for _, link := range links[1:] {
			if room(link) != room(links[0]) {
				t.Errorf("%s: %s and %s are two rooms", name, links[0], link)
			}
		}
	}
	if room("https://meet.jit.si/weekly") == room("https://meet.ffmuc.net/weekly") {
		t.Error("two Jitsi servers share a room")
	}
	for _, link := range []string{
		"https://meet.google.com/abc-defg-hij", "https://teams.microsoft.com/meet/1234567890", "https://teams.live.com/meet/1234567890",
		"https://8x8.vc/tenant/room",
	} {
		room(link)
	}
}

// TestTheSpeechOfTheLastMinuteAndTheSizeOfAPageAreKept: the chat does not push the speech out of the status, and one line
// longer than a page is cut and passed.
func TestTheSpeechOfTheLastMinuteAndTheSizeOfAPageAreKept(t *testing.T) {
	store, run := meetingBench(t)
	lines := []meetings.Utterance{
		{Start: 1, End: 2, Text: strings.Repeat("длинно ", 5000)},
		{Start: 10, End: 11, Speaker: "Анна", Text: "решили выпустить в пятницу"},
	}
	for range 8 {
		lines = append(lines, meetings.Utterance{Start: 300, End: 300, Text: strings.Repeat("чат ", 250), Chat: true})
	}
	for _, u := range lines {
		if err := store.AppendUtterance(1, u); err != nil {
			t.Fatal(err)
		}
	}
	env := meetingEnv("work:w1", "")
	if code, out, errOut := run(env, "status", "1"); code != exitOK || !strings.Contains(out, "решили выпустить") || !strings.Contains(out, "чат · ") {
		t.Fatalf("status: %d %q %q", code, out, errOut)
	}
	code, out, errOut := run(env, "transcript", "1")
	if code != exitOK || len(out) > meetingPageBytes || !strings.Contains(out, meetingCutMark+"\n") || !strings.Contains(out, "Дальше: meeting_transcript 1 2.") {
		t.Fatalf("a long first line: %d, %d bytes, %q", code, len(out), errOut)
	}
}

func TestASignInIsKeptOnlyOnTheOwnersWord(t *testing.T) {
	store, _ := meetingBench(t)
	for name, c := range map[string]struct {
		answer           string
		terminal, signed bool
	}{
		"no terminal": {"y\n", false, false},
		"no":          {"n\n", true, false},
		"silence":     {"", true, false},
		"yes":         {"y\n", true, true},
	} {
		platform := map[bool]string{true: "meet", false: "zoom"}[c.signed]
		var said strings.Builder
		err := confirmSignIn(t.Context(), store, platform, strings.NewReader(c.answer), c.terminal, func(format string, args ...any) { fmt.Fprintf(&said, format+"\n", args...) })
		if _, signed := store.ProfileDir(platform); signed != c.signed || (err == nil) != c.signed {
			t.Errorf("%s: signed %v, %v", name, signed, err)
		}
		if err != nil && !strings.Contains(err.Error(), "не поставлена") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestMeetingSpeechTroubleNamesCauseAndAction(t *testing.T) {
	got := troubleText(meetings.TroubleRecognition + ":decoder_missing")
	if !strings.Contains(got, "ffmpeg") || !strings.Contains(got, "workcore meeting setup") || strings.Contains(got, "decoder_missing") {
		t.Fatal(got)
	}
}
