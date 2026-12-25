package worksession_test

import (
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport/clisupporttest"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/worksession"
)

// The fixtures are journals of the pinned Codex 0.159.2 and Claude Code
// 2.1.285 recorded in tmux against a local synthetic endpoint (no paid call,
// 5 Oct 2026): messages typed by paste, a long multi-line paste, an Esc
// interrupt, a resume of the same native session in a fresh home and (Claude)
// a turn with a tool. Only paths and bulky instruction blocks were replaced.

func readAll(t *testing.T, executor, file string) []ports.SessionTurn {
	t.Helper()
	tr, err := worksession.NewTracker(executor, filepath.Join("testdata", file), 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Read(); err != nil {
		t.Fatal(err)
	}
	return tr.Turns()
}

func TestCodexJournalTurnsAnswersAndInterrupts(t *testing.T) {
	turns := readAll(t, worksession.FormatCodex, "codex-0.159.2-rollout.jsonl")
	if len(turns) != 4 {
		t.Fatalf("turns: %d %+v", len(turns), turns)
	}
	first, long, slow, resumed := turns[0], turns[1], turns[2], turns[3]
	if first.User != "First question from chat" || !first.Done || first.Aborted || first.Reply != "Synthetic answer to: First question from chat" {
		t.Fatalf("first turn: %+v", first)
	}
	if first.Usage == nil || first.Usage.OutputTokens != 7 || first.Usage.InputTokens != 11 {
		t.Fatalf("usage of the last request: %+v", first.Usage)
	}
	if !strings.HasPrefix(long.User, "Line one of a long pasted message\n") || !strings.HasSuffix(long.User, "\nlast line") || len(long.User) < 1500 {
		t.Fatalf("a long paste is recorded whole, not as its placeholder: %.80q", long.User)
	}
	if !slow.Done || !slow.Aborted || slow.Reply != "" {
		t.Fatalf("Esc ends the turn without an answer: %+v", slow)
	}
	if resumed.User != "Second question after resume" || resumed.Reply != "Synthetic answer to: Second question after resume" {
		t.Fatalf("resumed session appends to the same rollout: %+v", resumed)
	}
}

func TestClaudeJournalTurnsAnswerAfterTheLastToolResult(t *testing.T) {
	turns := readAll(t, worksession.FormatClaude, "claude-2.1.285-session.jsonl")
	if len(turns) != 6 {
		t.Fatalf("turns: %d %+v", len(turns), turns)
	}
	if turns[0].User != "First question from chat" || !turns[0].Done || turns[0].Reply != "Synthetic answer to: First question from chat" {
		t.Fatalf("first turn: %+v", turns[0])
	}
	if !turns[2].Done || !turns[2].Aborted {
		t.Fatalf("Esc before the first answer records no end; the next message ends that turn: %+v", turns[2])
	}
	if turns[3].Reply != "Synthetic answer to: SLOW question" || turns[3].Aborted {
		t.Fatalf("the repeated message is answered: %+v", turns[3])
	}
	tool := turns[5]
	if tool.User != "TOOL read the note" || !tool.Done || tool.Reply != "The note says hello. Final answer." {
		t.Fatalf("the answer is the text after the last tool result: %+v", tool)
	}
	if tool.Usage == nil || tool.Usage.OutputTokens != 18 {
		t.Fatalf("one usage per API message, not per journal entry: %+v", tool.Usage)
	}
}

func TestTrackerReadsOnlyCompleteLinesFromItsOffset(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "codex-0.159.2-rollout.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(string(raw), "\n")
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	// The journal up to the first message, plus half of the next line.
	head := strings.Join(lines[:4], "")
	if err := os.WriteFile(path, []byte(head+lines[4][:20]), 0o600); err != nil {
		t.Fatal(err)
	}
	tr, err := worksession.NewTracker(worksession.FormatCodex, path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Read(); err != nil || tr.Offset() != int64(len(head)) {
		t.Fatalf("a partial line is not consumed: offset %d of %d, %v", tr.Offset(), len(head), err)
	}
	if !tr.Open() {
		t.Fatal("a started turn without its end is open")
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Read(); err != nil || tr.Open() || len(tr.Turns()) != 4 {
		t.Fatalf("the rest completes the turns: open=%v turns=%d %v", tr.Open(), len(tr.Turns()), err)
	}
	// From an offset after the first turn only later turns are seen.
	later, err := worksession.NewTracker(worksession.FormatCodex, path, int64(len(strings.Join(lines[:14], ""))))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := later.Read(); err != nil || len(later.Turns()) == 0 || later.Turns()[0].User == "First question from chat" {
		t.Fatalf("turns after the offset: %+v %v", later.Turns(), err)
	}
}

func TestFindJournalAndDiscoverCodex(t *testing.T) {
	root := t.TempDir()
	codexDir := filepath.Join(root, "sessions", "2026", "10", "05")
	if err := os.MkdirAll(codexDir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join("testdata", "codex-0.159.2-rollout.jsonl"))
	id := "01a10bb7-9fe4-7831-9250-9d78d484ed97"
	file := filepath.Join(codexDir, "rollout-2026-10-05T13-59-05-"+id+".jsonl")
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := worksession.FindJournal(worksession.FormatCodex, filepath.Join(root, "sessions"), id); err != nil || got != file {
		t.Fatalf("find codex: %q %v", got, err)
	}
	if found, path := worksession.DiscoverCodex(filepath.Join(root, "sessions"), "/srv/work", time.Time{}, nil); found != id || path != file {
		t.Fatalf("discover: %q %q", found, path)
	}
	if found, _ := worksession.DiscoverCodex(filepath.Join(root, "sessions"), "/srv/work", time.Time{}, map[string]bool{id: true}); found != "" {
		t.Fatal("a session already taken by another key is not discovered again")
	}
	if found, _ := worksession.DiscoverCodex(filepath.Join(root, "sessions"), "/srv/other", time.Time{}, nil); found != "" {
		t.Fatal("a session of another folder is not this one")
	}
	if found, _ := worksession.DiscoverCodex(filepath.Join(root, "sessions"), "/srv/work", time.Date(2026, 10, 5, 11, 0, 0, 0, time.UTC), nil); found != "" {
		t.Fatal("a session that started before the new one is not the new one, however recently it was written")
	}
	claudeDir := filepath.Join(root, "projects", "-srv-work")
	if err := os.MkdirAll(claudeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cid := "6f0c2a52-6a1e-4b8e-9a43-0b7e3f2d9c11"
	if err := os.Symlink("/etc/hosts", filepath.Join(claudeDir, cid+".jsonl")); err != nil {
		t.Fatal(err)
	}
	if _, err := worksession.FindJournal(worksession.FormatClaude, filepath.Join(root, "projects"), cid); err == nil {
		t.Fatal("a link is never a journal")
	}
	if _, err := worksession.FindJournal(worksession.FormatClaude, filepath.Join(root, "projects"), "../../etc"); err == nil {
		t.Fatal("an id that is not a UUID is refused")
	}
}

func TestJournalSupportFollowsTheRecordedVersion(t *testing.T) {
	for _, c := range []struct {
		executor, version string
		ok                bool
	}{
		{"codex", "0.159.2", true},
		{"codex", "0.160.0", true},
		{"codex", "0.160.3", true},
		{"codex", "0.161.0", true},
		{"codex", "0.161.1", false},
		{"codex", "0.159.1", false},
		{"claude", "2.1.285", true},
		{"claude", "2.1.289", true},
		{"claude", "2.1.293", true},
		{"claude", "2.1.325", true},
		{"claude", "2.1.326", true},
		// D-172 item 3: a version inside the supported range is read by the same parser; another major version is refused.
		{"claude", clisupport.ClaudeChecked, true},
		{"claude", clisupporttest.NextPatch(clisupport.ClaudeChecked), true},
		{"claude", clisupporttest.NextMajor(clisupport.ClaudeChecked), false},
		{"codex", clisupporttest.NextMajor(clisupport.CodexChecked), false},
		{"codex", "0.168.0", true},
		{"codex", "0.169.0", true},
		{"codex", clisupport.CodexChecked, true},
		{"codex", clisupporttest.NextPatch(clisupport.CodexChecked), true},
		{"codex", clisupporttest.NextMinor(clisupport.CodexChecked), true},
		{"claude", "2.1.290", false},
		{"codex", "fake", true},
		{"other", "fake", false},
	} {
		if got := worksession.JournalSupported(c.executor, c.version); got != c.ok {
			t.Errorf("%s %s: %v", c.executor, c.version, got)
		}
	}
}

// journalName reads the name of a recorded journal: the CLI, the version that started the session and, for a resume by
// another version, that one.
var journalName = regexp.MustCompile(`^(codex|claude)-(\d+\.\d+\.\d+)(?:-resumed-by-(\d+\.\d+\.\d+))?(?:-session|-rollout)?\.jsonl$`)

// personalData is what a recorded journal must not carry: a home or temporary directory of the machine that recorded it,
// a key or an e-mail address other than the one in the instructions of Claude Code itself.
var personalData = regexp.MustCompile(`/Users/|/var/folders/|sk-ant-|[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+\.[A-Za-z]{2,}`)

// journalFiles lists every recorded journal of testdata, so that a new recording is checked without naming it here.
func journalFiles(t *testing.T) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("testdata", "*.jsonl"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("journals: %v %v", paths, err)
	}
	for i, path := range paths {
		paths[i] = filepath.Base(path)
	}
	return paths
}

// TestEveryRecordedJournalGivesItsVersion also holds that the newest checked version of each CLI has its recording and
// that no recording carries personal data.
func TestEveryRecordedJournalGivesItsVersion(t *testing.T) {
	files := journalFiles(t)
	for _, checked := range []string{"claude-" + clisupport.ClaudeChecked, "codex-" + clisupport.CodexChecked} {
		if !slices.Contains(files, checked+"-session.jsonl") {
			t.Errorf("no recorded journal of %s", checked)
		}
	}
	for _, file := range files {
		name := journalName.FindStringSubmatch(file)
		if name == nil {
			t.Errorf("%s: not the name of a journal", file)
			continue
		}
		executor, want := name[1], name[2]
		// Claude writes its version on every entry, so the last one counts; a resume by Codex writes no version.
		if executor == worksession.FormatClaude && name[3] != "" {
			want = name[3]
		}
		if got := worksession.JournalVersion(executor, filepath.Join("testdata", file)); got != want {
			t.Errorf("%s: version %q, want %q", file, got, want)
		}
		tr, err := worksession.NewTracker(executor, filepath.Join("testdata", file), 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tr.Read(); err != nil || tr.Version() != want {
			t.Errorf("%s: tracker version %q %v", file, tr.Version(), err)
		}
		raw, err := os.ReadFile(filepath.Join("testdata", file))
		if err != nil {
			t.Fatal(err)
		}
		for _, found := range personalData.FindAllString(string(raw), -1) {
			if found != "noreply@anthropic.com" {
				t.Errorf("%s: personal data %q", file, found)
			}
		}
	}
}

// TestUpdatedCLIJournalsKeepStartAndResume checks recordings from the actual
// new binaries, rather than stamping a new version onto an older fixture.
func TestUpdatedCLIJournalsKeepStartAndResume(t *testing.T) {
	for _, executor := range []string{worksession.FormatCodex, worksession.FormatClaude} {
		version := "0.161.0"
		if executor == worksession.FormatClaude {
			version = "2.1.293"
		}
		turns := readAll(t, executor, executor+"-"+version+"-session.jsonl")
		if len(turns) != 2 {
			t.Fatalf("%s: %d turns", executor, len(turns))
		}
		for i, turn := range turns {
			want := "First upgrade journal question"
			if i == 1 {
				want = "Second upgrade journal question"
			}
			if turn.User != want || turn.Reply != "Synthetic journal answer." || !turn.Done || turn.Aborted || turn.Usage == nil {
				t.Fatalf("%s turn %d: %+v", executor, i, turn)
			}
		}
	}
}

// TestRecordedCLIJournalsKeepStartAndResume reads every journal that the recording tools of the server repository made against
// a local synthetic endpoint (from 17 Nov 2026): the interactive TUI of Claude Code and Codex exec with its resume. Each
// file is a start and a resume of one native session, so it gives two turns; the api-request* entries of Claude are not
// turns. A runtime is proven only where the journal records the settings before the turn, so Codex gives the resumed turn
// its runtime and the first turn none (as in 0.161.0). The recorders ask for the Haiku and Luna of their day.
func TestRecordedCLIJournalsKeepStartAndResume(t *testing.T) {
	recorded := recordedSessions()
	read := map[string]int{}
	for _, file := range journalFiles(t) {
		name := journalName.FindStringSubmatch(file)
		if len(name) == 0 || name[3] != "" || !strings.HasSuffix(file, "-session.jsonl") {
			continue
		}
		executor, version := name[1], name[2]
		c := recorded[executor]
		if !(clisupport.Range{From: c.first, To: "999.0.0"}).Contains(version) {
			continue
		}
		read[executor]++
		c.check(t, file, version, readAll(t, executor, file))
	}
	for executor := range recorded {
		if read[executor] == 0 {
			t.Errorf("%s: no recorded journal was read", executor)
		}
	}
}

// recordedSession is what the recording tools ask of one CLI and what its journal must give back.
type recordedSession struct {
	first        string // the first version these tools recorded
	model        string
	users        [2]string
	reply        string
	runtimeTurns [2]bool
}

func recordedSessions() map[string]recordedSession {
	return map[string]recordedSession{
		worksession.FormatClaude: {"2.1.325", models.TestHaiku, [2]string{"Say done.", "Say done again."}, "done", [2]bool{true, true}},
		worksession.FormatCodex: {
			"0.168.0", models.TestLuna,
			[2]string{"First upgrade journal question", "Second upgrade journal question"},
			"Synthetic journal answer.",
			[2]bool{false, true},
		},
	}
}

func (c recordedSession) check(t *testing.T, file, version string, turns []ports.SessionTurn) {
	t.Helper()
	if len(turns) != 2 {
		t.Fatalf("%s: %d turns: %+v", file, len(turns), turns)
	}
	for i, turn := range turns {
		if turn.User != c.users[i] || turn.Reply != c.reply || !turn.Done || turn.Aborted || turn.Usage == nil {
			t.Fatalf("%s turn %d: %+v", file, i, turn)
		}
		if !c.runtimeTurns[i] {
			if turn.Runtime != nil {
				t.Fatalf("%s turn %d has runtime without evidence before it: %+v", file, i, turn.Runtime)
			}
			continue
		}
		if turn.Runtime == nil || models.Resolve(turn.Runtime.Model) != c.model || turn.Runtime.Effort != "low" || turn.Runtime.JournalVersion != version {
			t.Fatalf("%s turn %d runtime: %+v", file, i, turn.Runtime)
		}
	}
}

// journals is the folder of recordings that scripts/versions.py has just made of a version it checks.
var journals = flag.String("journals", "", "folder of fresh recordings: <cli>-<version>.jsonl and <cli>-<version>-<refused status>.jsonl")

// TestFreshCLIJournals reads the recordings of a version before it becomes supported: the start and the resume, and the meaning of
// every refusal of the provider.
func TestFreshCLIJournals(t *testing.T) {
	if *journals == "" {
		t.Skip("scripts/versions.py names the folder")
	}
	paths, err := filepath.Glob(filepath.Join(*journals, "*.jsonl"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("recordings: %v %v", paths, err)
	}
	refusals := map[string]clisupport.RefusalKind{
		"401": clisupport.RefusalNeedsLogin, "403": clisupport.RefusalNeedsLogin,
		"402": clisupport.RefusalNeedsBilling, "429": clisupport.RefusalLimited,
	}
	for _, path := range paths {
		file := filepath.Base(path)
		parts := strings.Split(strings.TrimSuffix(file, ".jsonl"), "-")
		tr, err := worksession.NewTracker(parts[0], path, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tr.Read(); err != nil {
			t.Fatal(err)
		}
		if tr.Version() != parts[1] {
			t.Errorf("%s: version %q", file, tr.Version())
		}
		turns := tr.Turns()
		if len(parts) == 2 {
			recordedSessions()[parts[0]].check(t, file, parts[1], turns)
			continue
		}
		if len(turns) == 0 {
			t.Errorf("%s: no turn", file)
			continue
		}
		if last := turns[len(turns)-1]; !last.Done || last.Reply != "" || last.Failure != refusals[parts[2]] || last.Failure == "" {
			t.Errorf("%s: the refusal is read as %+v", file, last)
		}
	}
}

// TestNewerCLIJournalsParseTheSame: the journals of Codex 0.160.0 and Claude
// Code 2.1.289, and sessions resumed by them, give the same turns.
func TestNewerCLIJournalsParseTheSame(t *testing.T) {
	codex := readAll(t, worksession.FormatCodex, "codex-0.160.0-rollout.jsonl")
	if len(codex) != 4 || codex[0].Reply != "Synthetic answer to: First question from chat" || !strings.HasSuffix(codex[1].User, "\nlast line") ||
		!codex[2].Aborted || codex[3].Reply != "Synthetic answer to: Second question" {
		t.Fatalf("codex 0.160.0: %+v", codex)
	}
	resumed := readAll(t, worksession.FormatCodex, "codex-0.159.2-resumed-by-0.160.0.jsonl")
	if len(resumed) != 2 || resumed[1].User != "After the upgrade" || resumed[1].Reply != "Synthetic answer to: After the upgrade" {
		t.Fatalf("codex resumed by 0.160.0: %+v", resumed)
	}
	claude := readAll(t, worksession.FormatClaude, "claude-2.1.289-session.jsonl")
	if len(claude) != 4 || claude[0].Reply != "Synthetic answer to: First question from chat" || !claude[1].Aborted ||
		claude[3].User != "TOOL read the note" || claude[3].Reply != "The note says hello. Final answer." {
		t.Fatalf("claude 2.1.289: %+v", claude)
	}
	up := readAll(t, worksession.FormatClaude, "claude-2.1.285-resumed-by-2.1.289.jsonl")
	if len(up) != 2 || up[1].Reply != "Synthetic answer to: After the upgrade" {
		t.Fatalf("claude resumed by 2.1.289: %+v", up)
	}
}
