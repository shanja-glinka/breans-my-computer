package ownerdesk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"html"
	"os/exec"
	"runtime"
	"strings"
)

// The bounds of the notes.
const (
	// MaxNoteBytes is the longest text of a new note.
	MaxNoteBytes = 40 << 10
	// NotesFound is how many notes a search gives.
	NotesFound = 20
	// maxNotesAnswer bounds what is taken from the application.
	maxNotesAnswer = 4 << 20
)

var (
	// ErrNoNotes reports a computer without the Notes application.
	ErrNoNotes = errors.New("ownerdesk: this computer has no notes")
	// ErrNotesDenied reports that the owner did not let this program use Notes.
	ErrNotesDenied = errors.New("ownerdesk: the system does not allow the notes")
	// ErrNotesSilent reports that Notes did not answer in time; the system may be asking the owner for the permission.
	ErrNotesSilent = errors.New("ownerdesk: the notes do not answer")
	// ErrNotesFailed reports any other failure of the application.
	ErrNotesFailed = errors.New("ownerdesk: the notes failed")
	// ErrNoNote reports a note that is not there or is locked.
	ErrNoNote = errors.New("ownerdesk: no such note")
	// ErrNoNotesFolder reports a folder that is not in Notes.
	ErrNoNotesFolder = errors.New("ownerdesk: no such folder of notes")
)

// Note is a note of the owner. Text is there after a reading alone.
type Note struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Folder string `json:"folder"`
	// Changed is the day of the last change.
	Changed string `json:"changed"`
	Text    string `json:"text,omitempty"`
}

// notesScript is the whole program. What the owner or the assistant wrote reaches it as arguments and is never read as a script. It has no
// way to change or delete a note that is there.
const notesScript = `function run(argv) {
  const app = Application("Notes");
  const about = n => ({ id: n.id(), title: n.name(), folder: n.container().name(), changed: n.modificationDate().toISOString().slice(0, 10) });
  if (argv[0] === "create") {
    let place = app.defaultAccount().defaultFolder();
    if (argv[2] !== "") {
      const named = app.folders.whose({ name: argv[2] })();
      if (named.length === 0) return JSON.stringify({ missing: "folder", folders: app.folders.name() });
      place = named[0];
    }
    const note = app.Note({ body: argv[1] });
    place.notes.push(note);
    return JSON.stringify({ notes: [about(note)] });
  }
  if (argv[0] === "find") {
    const words = { _contains: argv[1] };
    const found = app.notes.whose({ _or: [{ name: words }, { plaintext: words }] })();
    const open = found.slice(0, 60).filter(n => { try { return !n.passwordProtected() && n.container() !== null; } catch (e) { return false; } });
    return JSON.stringify({ notes: open.slice(0, Number(argv[2])).map(about), more: found.length > 60 || open.length > Number(argv[2]) });
  }
  const note = app.notes.byId(argv[1]);
  if (!note.exists() || note.passwordProtected()) return JSON.stringify({ missing: "note" });
  return JSON.stringify({ notes: [Object.assign(about(note), { text: note.plaintext() })] });
}`

// Notes is the Notes application of a Mac. Its zero value uses the one of this computer.
type Notes struct {
	// Run replaces the call of osascript in the tests.
	Run func(ctx context.Context, args []string) (stdout, stderr []byte, err error)
}

type notesAnswer struct {
	Notes   []Note   `json:"notes"`
	More    bool     `json:"more"`
	Missing string   `json:"missing"`
	Folders []string `json:"folders"`
}

// Create adds a note and returns it. An unknown folder is [ErrNoNotesFolder] with the names of those that are there.
func (n Notes) Create(ctx context.Context, title, text, folder string) (Note, []string, error) {
	var body strings.Builder
	body.WriteString("<div><h1>" + html.EscapeString(title) + "</h1></div>")
	for line := range strings.SplitSeq(text, "\n") {
		if line = html.EscapeString(line); line == "" {
			line = "<br>"
		}
		body.WriteString("<div>" + line + "</div>")
	}
	out, err := n.ask(ctx, "create", body.String(), folder)
	switch {
	case err != nil:
		return Note{}, nil, err
	case out.Missing != "":
		return Note{}, out.Folders, ErrNoNotesFolder
	case len(out.Notes) == 0:
		return Note{}, nil, ErrNotesFailed
	}
	return out.Notes[0], nil, nil
}

// Find returns the notes with the words in the title or the text; more says that there are others.
func (n Notes) Find(ctx context.Context, words string) (found []Note, more bool, err error) {
	out, err := n.ask(ctx, "find", words, "20")
	return out.Notes, out.More, err
}

// Read returns one note by the id a search gave.
func (n Notes) Read(ctx context.Context, id string) (Note, error) {
	out, err := n.ask(ctx, "read", id, "")
	if err != nil {
		return Note{}, err
	}
	if out.Missing != "" || len(out.Notes) == 0 {
		return Note{}, ErrNoNote
	}
	return out.Notes[0], nil
}

func (n Notes) ask(ctx context.Context, words ...string) (notesAnswer, error) {
	run := n.Run
	if run == nil {
		if runtime.GOOS != "darwin" {
			return notesAnswer{}, ErrNoNotes
		}
		run = osascript
	}
	stdout, stderr, err := run(ctx, append([]string{"-l", "JavaScript", "-e", notesScript, "--"}, words...))
	if err != nil {
		text := string(stderr)
		switch {
		case ctx.Err() != nil, strings.Contains(text, "(-1712)"):
			return notesAnswer{}, ErrNotesSilent
		case strings.Contains(text, "(-1743)"), strings.Contains(text, "(-1744)"):
			return notesAnswer{}, ErrNotesDenied
		case strings.Contains(text, "(-1728)"), strings.Contains(text, "(-1719)"):
			return notesAnswer{}, ErrNoNote
		}
		return notesAnswer{}, ErrNotesFailed // the text may hold words of a note
	}
	var out notesAnswer
	if json.Unmarshal(bytes.TrimSpace(stdout), &out) != nil {
		return notesAnswer{}, ErrNotesFailed
	}
	return out, nil
}

func osascript(ctx context.Context, args []string) (stdout, stderr []byte, err error) {
	cmd := exec.CommandContext(ctx, "/usr/bin/osascript", args...) //nolint:gosec // a fixed program and script; the texts are its arguments
	var out, no bytes.Buffer
	cmd.Stdout, cmd.Stderr = &limited{to: &out, left: maxNotesAnswer}, &limited{to: &no, left: 4 << 10}
	err = cmd.Run()
	return out.Bytes(), no.Bytes(), err
}

// limited keeps the first bytes and drops the rest.
type limited struct {
	to   *bytes.Buffer
	left int
}

func (l *limited) Write(p []byte) (int, error) {
	n := min(len(p), l.left)
	l.left -= n
	l.to.Write(p[:n])
	return len(p), nil
}
